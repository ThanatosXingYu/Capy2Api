package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

type RegistrationService struct {
	config *ConfigManager
	store  *Store
	capy   *CapyClient
	mail   *MailClient
}

func NewRegistrationService(config *ConfigManager, store *Store, capy *CapyClient, mail *MailClient) *RegistrationService {
	return &RegistrationService{config: config, store: store, capy: capy, mail: mail}
}

func generateAccountPassword() (string, error) {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buffer)
	replacer := strings.NewReplacer("+", "A", "/", "B", "-", "C", "_", "D")
	return "Capy" + replacer.Replace(token) + "!9aA", nil
}

func (s *RegistrationService) RegisterAccount(ctx context.Context, email, password, name, note string) (AccountView, error) {
	return s.RegisterAccountWithProxies(ctx, email, password, name, note, "", "")
}

func (s *RegistrationService) RegisterAccountWithProxies(ctx context.Context, email, password, name, note, signupProxy, accountProxy string) (AccountView, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return AccountView{}, errors.New("邮箱地址不能为空")
	}
	if strings.TrimSpace(password) == "" {
		generated, err := generateAccountPassword()
		if err != nil {
			return AccountView{}, fmt.Errorf("生成随机密码失败: %w", err)
		}
		password = generated
	}
	if strings.TrimSpace(signupProxy) != "" {
		ctx = withProxyOverride(ctx, signupProxy)
	}
	clientCookie, err := s.registerWithBrowser(ctx, email, password)
	if err != nil {
		return AccountView{}, err
	}
	importCtx := ctx
	if strings.TrimSpace(accountProxy) != "" {
		importCtx = withProxyOverride(importCtx, accountProxy)
	}
	return s.importClientCookie(importCtx, email, password, clientCookie, name, note)
}

func (s *RegistrationService) ImportWithPassword(ctx context.Context, email, password, name, note string) (AccountView, error) {
	email = strings.TrimSpace(email)
	password = strings.TrimSpace(password)
	if email == "" || password == "" {
		return AccountView{}, errors.New("邮箱和密码不能为空")
	}
	clientCookie, err := s.SignInWithPassword(ctx, email, password)
	if err != nil {
		return AccountView{}, err
	}
	return s.importClientCookie(ctx, email, password, clientCookie, name, note)
}

func (s *RegistrationService) importClientCookie(ctx context.Context, email, password, clientCookie, name, note string) (AccountView, error) {
	login, err := s.capy.ValidateLogin(ctx, clientCookie, "")
	if err != nil {
		return AccountView{}, fmt.Errorf("Capy 登录态无效: %w", err)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.TrimSpace(login.User.Name)
	}
	if name == "" {
		name = email
	}
	account := Account{
		Name: name, Note: strings.TrimSpace(note), Enabled: true, User: login.User,
		Credentials: CapyCredentials{CreatedAt: time.Now().UTC()},
	}
	view, err := s.store.ImportAccountCredentials(account, login.ClientCookie, login.SessionID)
	if err != nil {
		return AccountView{}, fmt.Errorf("保存账号失败: %w", err)
	}
	if err := s.store.SetAccountLoginPassword(view.ID, password); err != nil {
		return view, fmt.Errorf("保存登录密码失败: %w", err)
	}
	if proxy := proxyFromContext(ctx); proxy != "" {
		if err := s.store.SetAccountProxy(view.ID, proxy); err != nil {
			return view, fmt.Errorf("保存代理配置失败: %w", err)
		}
	}
	synced, syncErr := s.capy.Sync(ctx, view.ID)
	if syncErr != nil {
		view, _ = s.store.UpdateAccount(view.ID, func(stored *Account) error {
			stored.Status = accountStatusForError(syncErr)
			stored.LastError = syncErr.Error()
			return nil
		})
		return view, fmt.Errorf("账号已保存但同步失败: %w", syncErr)
	}
	return synced, nil
}

func (s *RegistrationService) SignInWithPassword(ctx context.Context, email, password string) (string, error) {
	snapshot := s.config.Snapshot()
	base := strings.TrimRight(strings.TrimSpace(snapshot.ClerkAPIBaseURL), "/")
	if base == "" {
		return "", errors.New("Clerk API 地址未配置")
	}
	query := "?__clerk_api_version=" + url.QueryEscape(capyClerkAPIVersion) + "&_clerk_js_version=" + url.QueryEscape(capyClerkJSVersion)
	jar, err := cookiejar.New(nil)
	if err != nil {
		return "", err
	}
	client := newOutboundHTTPClient(s.config, 60*time.Second)
	client.Jar = jar
	timezone := strings.TrimSpace(snapshot.CapyTimezone)
	if timezone == "" {
		timezone = "Asia/Shanghai"
	}
	signInID, status, _, err := clerkSignInRequest(ctx, client, base+"/v1/client/sign_ins"+query, url.Values{
		"identifier": {strings.TrimSpace(email)},
		"locale":     {"zh-CN"},
		"timezone":   {timezone},
	}, snapshot)
	if err != nil {
		return "", err
	}
	if status != "complete" {
		if signInID == "" {
			return "", errors.New("Clerk 登录未返回 sign-in id")
		}
		endpoint := base + "/v1/client/sign_ins/" + url.PathEscape(signInID) + "/attempt_first_factor" + query
		_, status, _, err = clerkSignInRequest(ctx, client, endpoint, url.Values{
			"strategy": {"password"},
			"password": {password},
		}, snapshot)
		if err != nil {
			return "", err
		}
		if status != "complete" {
			return "", fmt.Errorf("Clerk 登录未完成（状态：%s），该账号可能需要额外验证", status)
		}
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	for _, cookie := range jar.Cookies(baseURL) {
		if cookie.Name == "__client" && strings.TrimSpace(cookie.Value) != "" {
			return cookie.Value, nil
		}
	}
	return "", errors.New("Clerk 登录未返回 __client cookie")
}

type clerkSignInEnvelope struct {
	ID               string `json:"id"`
	Status           string `json:"status"`
	CreatedSessionID string `json:"created_session_id"`
	Response         *struct {
		ID               string `json:"id"`
		Status           string `json:"status"`
		CreatedSessionID string `json:"created_session_id"`
	} `json:"response"`
}

func clerkSignInRequest(ctx context.Context, client *http.Client, endpoint string, form url.Values, snapshot ConfigSnapshot) (string, string, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Origin", capyWebOrigin)
	request.Header.Set("Referer", capyWebReferer)
	request.Header.Set("User-Agent", snapshot.UserAgent)
	response, err := client.Do(request)
	if err != nil {
		return "", "", "", fmt.Errorf("Clerk 登录请求失败: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return "", "", "", err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", "", "", parseClerkAPIError(response.StatusCode, data)
	}
	var envelope clerkSignInEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return "", "", "", fmt.Errorf("解析 Clerk 登录响应失败: %w", err)
	}
	id, status, sessionID := envelope.ID, envelope.Status, envelope.CreatedSessionID
	if envelope.Response != nil {
		if id == "" {
			id = envelope.Response.ID
		}
		if status == "" {
			status = envelope.Response.Status
		}
		if sessionID == "" {
			sessionID = envelope.Response.CreatedSessionID
		}
	}
	return id, status, sessionID, nil
}

func parseClerkAPIError(status int, data []byte) error {
	var envelope struct {
		Errors []struct {
			Message     string `json:"message"`
			LongMessage string `json:"long_message"`
			Code        string `json:"code"`
		} `json:"errors"`
	}
	if json.Unmarshal(data, &envelope) == nil && len(envelope.Errors) > 0 {
		message := strings.TrimSpace(envelope.Errors[0].LongMessage)
		if message == "" {
			message = strings.TrimSpace(envelope.Errors[0].Message)
		}
		if message != "" {
			code := strings.TrimSpace(envelope.Errors[0].Code)
			return &capyAPIError{Status: status, Code: code, Message: message, Body: compactError(data)}
		}
	}
	return fmt.Errorf("Clerk returned %d: %s", status, compactError(data))
}

type captchaBox struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type browserPageState struct {
	URL         string `json:"url"`
	Text        string `json:"text"`
	HasOTPInput bool   `json:"hasOtpInput"`
}

func evaluatePageState(ctx context.Context) (browserPageState, error) {
	var state browserPageState
	expression := `(() => {
		const otp = document.querySelector('input[autocomplete="one-time-code"]');
		return {
			url: location.href,
			text: (document.body && document.body.innerText ? document.body.innerText : '').slice(0, 4000),
			hasOtpInput: !!otp
		};
	})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &state)); err != nil {
		return browserPageState{}, err
	}
	return state, nil
}

func fillInput(ctx context.Context, selector, value string) error {
	selectorJSON, _ := json.Marshal(selector)
	valueJSON, _ := json.Marshal(value)
	expression := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return false;
		el.focus();
		el.value = '';
		return true;
	})()`, selectorJSON)
	var focused bool
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(selector, chromedp.ByQuery),
		chromedp.Evaluate(expression, &focused),
	); err != nil {
		return err
	}
	if !focused {
		return fmt.Errorf("未找到输入框 %s", selector)
	}
	if err := chromedp.Run(ctx, chromedp.SendKeys(selector, value, chromedp.ByQuery)); err != nil {
		return err
	}
	var actual string
	if err := chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(document.querySelector(%s) || {}).value || ''`, selectorJSON), &actual)); err != nil {
		return err
	}
	if actual != value {
		if err := chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return false;
			const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set;
			setter.call(el, %s);
			el.dispatchEvent(new Event('input', { bubbles: true }));
			el.dispatchEvent(new Event('change', { bubbles: true }));
			return el.value === %s;
		})()`, selectorJSON, string(valueJSON), string(valueJSON)), &focused)); err != nil {
			return err
		}
		if !focused {
			return fmt.Errorf("无法填写输入框 %s", selector)
		}
	}
	return nil
}

type clickTarget struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

func clickButtonByText(ctx context.Context, text string, exact bool) error {
	textJSON, _ := json.Marshal(text)
	condition := fmt.Sprintf("t.includes(%s)", textJSON)
	if exact {
		condition = fmt.Sprintf("t.split('\\n')[0].trim() === %s", textJSON)
	}
	expression := fmt.Sprintf(`(() => {
		const buttons = Array.from(document.querySelectorAll('button'));
		const button = buttons.find(b => {
			const t = (b.innerText || '').trim();
			return %s;
		});
		if (!button) return 'missing';
		button.scrollIntoView({ block: 'center', inline: 'center' });
		if (button.disabled || button.getAttribute('aria-disabled') === 'true') return 'disabled';
		button.click();
		return 'clicked';
	})()`, condition)
	deadline := time.Now().Add(5 * time.Second)
	last := "missing"
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		var state string
		if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &state)); err != nil {
			return err
		}
		last = state
		if state == "clicked" {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	if last == "disabled" {
		return fmt.Errorf("包含“%s”的按钮不可用", text)
	}
	return fmt.Errorf("未找到包含“%s”的按钮", text)
}

func waitForOTPSubmission(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := evaluatePageState(ctx)
		if err != nil {
			return err
		}
		lower := strings.ToLower(state.Text)
		if strings.Contains(lower, "incorrect code") || strings.Contains(lower, "invalid code") || strings.Contains(lower, "code is incorrect") {
			return errors.New("邮箱验证码不正确或已过期")
		}
		if strings.Contains(state.URL, "/onboarding") || strings.Contains(state.URL, "/new") || strings.Contains(state.Text, "Who is this workspace for?") || strings.Contains(state.Text, "What should we call you?") {
			return nil
		}
		var status string
		expression := `(() => {
			const button = Array.from(document.querySelectorAll('button')).find(x => (x.innerText || '').trim() === 'Continue');
			if (!button) return 'missing';
			if (button.disabled || button.getAttribute('aria-disabled') === 'true') return 'disabled';
			button.click();
			return 'clicked';
		})()`
		if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &status)); err != nil {
			return err
		}
		if status == "clicked" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return errors.New("等待邮箱验证码提交超时")
}

func clickAt(ctx context.Context, x, y float64) error {
	return chromedp.Run(ctx,
		input.DispatchMouseEvent(input.MouseMoved, x, y).WithButton(input.None).WithButtons(0),
		input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithButtons(1).WithClickCount(1),
		input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(input.Left).WithButtons(0).WithClickCount(1),
	)
}

func getCaptchaBox(ctx context.Context) (captchaBox, error) {
	var box captchaBox
	expression := `(() => {
		const el = document.querySelector('#clerk-captcha');
		if (!el) return { x: 0, y: 0, w: 0, h: 0 };
		const r = el.getBoundingClientRect();
		return { x: r.x, y: r.y, w: r.width, h: r.height };
	})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &box)); err != nil {
		return captchaBox{}, err
	}
	return box, nil
}

func waitForStableCaptcha(ctx context.Context, timeout time.Duration) (captchaBox, bool, error) {
	deadline := time.Now().Add(timeout)
	var last captchaBox
	stableSince := time.Now()
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return captchaBox{}, false, err
		}
		state, err := evaluatePageState(ctx)
		if err != nil {
			return captchaBox{}, false, err
		}
		if strings.Contains(strings.ToLower(state.Text), "captcha failed") {
			return captchaBox{}, false, errors.New("Cloudflare Turnstile 验证组件加载失败")
		}
		if strings.Contains(strings.ToLower(state.Text), "email address is taken") {
			return captchaBox{}, false, errors.New("该邮箱已被注册")
		}
		if state.HasOTPInput || strings.Contains(state.Text, "Check your email") || strings.Contains(state.URL, "/onboarding") || strings.Contains(state.URL, "/new") {
			return captchaBox{}, true, nil
		}
		box, err := getCaptchaBox(ctx)
		if err != nil {
			return captchaBox{}, false, err
		}
		if box.W > 0 && box.H > 0 {
			if box == last {
				if time.Since(stableSince) >= 1500*time.Millisecond {
					return box, false, nil
				}
			} else {
				last = box
				stableSince = time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return captchaBox{}, false, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return captchaBox{}, false, errors.New("等待 Cloudflare Turnstile 验证组件超时")
}

func waitForCheckEmail(ctx context.Context, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		state, err := evaluatePageState(ctx)
		if err != nil {
			return false, err
		}
		if strings.Contains(strings.ToLower(state.Text), "captcha failed") {
			return false, errors.New("Cloudflare Turnstile 验证失败，请重试")
		}
		if strings.Contains(strings.ToLower(state.Text), "email address is taken") {
			return false, errors.New("该邮箱已被注册")
		}
		if state.HasOTPInput || strings.Contains(state.Text, "Check your email") || strings.Contains(state.URL, "/onboarding") || strings.Contains(state.URL, "/new") {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return false, nil
}

func waitForClerkReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	expression := `(() => !!(window.Clerk && window.Clerk.loaded && window.Clerk.status === 'ready' && document.querySelector('#sign-up-email') && document.querySelector('#sign-up-password')))()`
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		var ready bool
		if err := chromedp.Run(ctx, chromedp.Evaluate(expression, &ready)); err == nil && ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return errors.New("等待 Capy 注册页面加载超时")
}

func waitForOnboardingOrApp(ctx context.Context, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		state, err := evaluatePageState(ctx)
		if err != nil {
			return "", err
		}
		if strings.Contains(state.URL, "/onboarding") || strings.Contains(state.Text, "Who is this workspace for?") || strings.Contains(state.Text, "What should we call you?") {
			return state.URL, nil
		}
		if strings.Contains(state.URL, "/new") {
			return state.URL, nil
		}
		lower := strings.ToLower(state.Text)
		if strings.Contains(lower, "invalid") && strings.Contains(lower, "code") {
			return "", errors.New("Capy 邮箱验证码无效或已过期")
		}
		if strings.Contains(lower, "verification") && strings.Contains(lower, "failed") {
			return "", errors.New("Capy 邮箱验证失败")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", errors.New("等待 Capy 邮箱验证完成超时")
}

func onboardingStep(text string) string {
	switch {
	case strings.Contains(text, "Who is this workspace for?"):
		return "workspace"
	case strings.Contains(text, "What should we call you?"):
		return "profile"
	case strings.Contains(text, "Bring a model subscription"):
		return "subscription"
	case strings.Contains(text, "A few things worth turning on"):
		return "extras"
	case strings.Contains(text, "Connect GitHub"):
		return "github"
	case strings.Contains(text, "Pick a plan"):
		return "plan"
	}
	return ""
}

func performOnboardingStep(ctx context.Context, step, name string) {
	switch step {
	case "workspace":
		_ = clickButtonByText(ctx, "Just me", false)
		time.Sleep(800 * time.Millisecond)
		if state, err := evaluatePageState(ctx); err == nil && strings.Contains(state.Text, "Who is this workspace for?") {
			_ = clickButtonByText(ctx, "Continue", true)
		}
	case "profile":
		_ = fillInput(ctx, "#onboarding-profile-name", name)
		time.Sleep(250 * time.Millisecond)
		if state, err := evaluatePageState(ctx); err == nil && strings.Contains(state.Text, "What should we call you?") {
			_ = clickButtonByText(ctx, "Continue", true)
		}
	case "subscription":
		_ = clickButtonByText(ctx, "Continue", true)
	case "github":
		_ = clickButtonByText(ctx, "Skip", true)
	case "extras":
		_ = clickButtonByText(ctx, "Continue", true)
	case "plan":
		_ = clickButtonByText(ctx, "Skip for now", true)
	}
}

func completeOnboarding(ctx context.Context, name string) error {
	deadline := time.Now().Add(3 * time.Minute)
	lastStep := ""
	lastAction := time.Time{}
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := evaluatePageState(ctx)
		if err != nil {
			return err
		}
		if !strings.Contains(state.URL, "/onboarding") {
			if strings.Contains(state.URL, "/new") || (strings.Contains(state.URL, "capy.ai") && !strings.Contains(state.URL, "sign-up") && !strings.Contains(state.URL, "sign-in")) {
				return nil
			}
		}
		step := onboardingStep(state.Text)
		if step == "" {
			if state.URL != "" && !strings.Contains(state.URL, "/onboarding") && !strings.Contains(state.URL, "sign-up") && !strings.Contains(state.URL, "sign-in") {
				return nil
			}
		} else if step != lastStep || time.Since(lastAction) > 3*time.Second {
			lastStep = step
			lastAction = time.Now()
			performOnboardingStep(ctx, step, name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return errors.New("完成 Capy 初始化流程超时")
}

func getClientCookie(ctx context.Context) (string, error) {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var cookieValue string
		err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			cookies, err := network.GetCookies().WithUrls([]string{"https://capy.ai", "https://clerk.capy.ai"}).Do(ctx)
			if err != nil {
				return err
			}
			for _, cookie := range cookies {
				if cookie.Name == "__client" && strings.TrimSpace(cookie.Value) != "" {
					cookieValue = cookie.Value
					return nil
				}
			}
			return nil
		}))
		if err != nil {
			return "", err
		}
		if cookieValue != "" {
			return cookieValue, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return "", errors.New("未能从浏览器获取 Capy __client cookie")
}

func findBrowserExecutable() string {
	if value := strings.TrimSpace(os.Getenv("CAPY2API_BROWSER_PATH")); value != "" {
		return value
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		candidates = []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe"),
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		}
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	default:
		candidates = []string{
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/microsoft-edge",
		}
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func resolveBrowserRemoteURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", errors.New("浏览器远程调试地址格式无效，应类似 http://host.docker.internal:9337")
	}
	host := parsed.Hostname()
	if host == "localhost" || net.ParseIP(host) != nil {
		return parsed.String(), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(addresses) == 0 {
		return "", fmt.Errorf("无法解析浏览器远程调试地址 %s: %w", host, err)
	}
	port := parsed.Port()
	if port != "" {
		parsed.Host = net.JoinHostPort(addresses[0].String(), port)
	} else {
		parsed.Host = addresses[0].String()
	}
	return parsed.String(), nil
}

func browserHeadlessEnabled() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv("CAPY2API_BROWSER_HEADLESS")))
	return value != "0" && value != "false" && value != "no"
}

func browserLocalEnabled() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv("CAPY2API_BROWSER_LOCAL")))
	return value == "1" || value == "true" || value == "yes"
}

func findRemotePageTarget(baseURL string) (string, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Get(strings.TrimRight(baseURL, "/") + "/json/list")
	if err != nil {
		return "", fmt.Errorf("读取浏览器目标列表失败: %w", err)
	}
	defer response.Body.Close()
	var targets []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
	}
	if err := json.NewDecoder(response.Body).Decode(&targets); err != nil {
		return "", fmt.Errorf("解析浏览器目标列表失败: %w", err)
	}
	fallback := ""
	for _, item := range targets {
		if item.Type != "page" || item.ID == "" {
			continue
		}
		if item.URL == "about:blank" {
			return item.ID, nil
		}
		if fallback == "" {
			fallback = item.ID
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", errors.New("未找到可复用的浏览器页面目标")
}

func newBrowserContext(parent context.Context, snapshot ConfigSnapshot, proxyOverride string) (context.Context, func(), error) {
	proxy := strings.TrimSpace(proxyOverride)
	if proxy == "" {
		proxy = strings.TrimSpace(snapshot.ProxyURL)
	}
	headless := browserHeadlessEnabled()
	if remote := strings.TrimSpace(snapshot.BrowserRemoteURL); remote != "" && !browserLocalEnabled() {
		resolved, err := resolveBrowserRemoteURL(remote)
		if err != nil {
			return nil, nil, err
		}
		allocCtx, allocCancel := chromedp.NewRemoteAllocator(parent, resolved)
		if strings.TrimSpace(os.Getenv("CAPY2API_BROWSER_REUSE_TARGET")) != "" {
			targetID, err := findRemotePageTarget(resolved)
			if err != nil {
				allocCancel()
				return nil, nil, err
			}
			browserCtx, browserCancel := chromedp.NewContext(allocCtx, chromedp.WithTargetID(target.ID(targetID)))
			cleanup := func() {
				browserCancel()
				allocCancel()
			}
			return browserCtx, cleanup, nil
		}
		contextOptions := []chromedp.ContextOption{chromedp.WithNewBrowserContext()}
		if proxy != "" {
			contextOptions = []chromedp.ContextOption{chromedp.WithNewBrowserContext(func(params *target.CreateBrowserContextParams) *target.CreateBrowserContextParams {
				return params.WithProxyServer(proxy)
			})}
		}
		browserCtx, browserCancel := chromedp.NewContext(allocCtx, contextOptions...)
		cleanup := func() {
			browserCancel()
			allocCancel()
		}
		return browserCtx, cleanup, nil
	}
	browserPath := strings.TrimSpace(snapshot.BrowserPath)
	if browserPath == "" {
		browserPath = findBrowserExecutable()
	}
	if browserPath == "" {
		return nil, nil, errors.New("未找到可用的 Chrome/Chromium，请安装浏览器或在系统设置中配置浏览器路径/远程调试地址")
	}
	userDataDir, err := os.MkdirTemp("", "capy2api-browser-*")
	if err != nil {
		return nil, nil, err
	}
	options := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	if headless {
		options = append(options, chromedp.Flag("headless", "new"))
	} else {
		options = append(options, chromedp.Flag("headless", false))
	}
	options = append(options,
		chromedp.ExecPath(browserPath),
		chromedp.Flag("enable-automation", false),
		chromedp.Flag("lang", "en-US"),
		chromedp.Flag("disable-features", "Translate,TranslateUI"),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("window-size", "1280,1000"),
		chromedp.Flag("disable-blink-features", "AutomationControlled"),
		chromedp.UserDataDir(userDataDir),
	)
	if ua := strings.TrimSpace(snapshot.UserAgent); ua != "" {
		options = append(options, chromedp.Flag("user-agent", ua))
	}
	if runtime.GOOS == "linux" {
		options = append(options, chromedp.Flag("disable-gpu", true))
	}
	if proxy != "" {
		options = append(options, chromedp.Flag("proxy-server", proxy))
	} else {
		options = append(options, chromedp.Flag("no-proxy-server", true))
	}
	allocCtx, allocCancel := chromedp.NewExecAllocator(parent, options...)
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	if err := chromedp.Run(browserCtx); err != nil {
		browserCancel()
		allocCancel()
		_ = os.RemoveAll(userDataDir)
		return nil, nil, fmt.Errorf("启动浏览器失败: %w", err)
	}
	_ = chromedp.Run(browserCtx, emulation.SetFocusEmulationEnabled(true))
	cleanup := func() {
		browserCancel()
		allocCancel()
		_ = os.RemoveAll(userDataDir)
	}
	return browserCtx, cleanup, nil
}

func (s *RegistrationService) registerWithBrowser(ctx context.Context, email, password string) (string, error) {
	if s.mail.APIKey() == "" {
		return "", errors.New("未配置 JesusMail API Key，请先在系统设置中填写")
	}
	latestID, latestTime, err := s.mail.LatestMessage(ctx, email)
	if err != nil {
		return "", fmt.Errorf("无法读取 JesusMail 邮箱：%w", err)
	}
	started := time.Now()
	since := started.Add(-5 * time.Second)
	if !latestTime.IsZero() && latestTime.After(since) {
		since = latestTime.Add(time.Second)
	}
	snapshot := s.config.Snapshot()
	browserCtx, cleanup, err := newBrowserContext(ctx, snapshot, proxyFromContext(ctx))
	if err != nil {
		return "", err
	}
	defer cleanup()
	if err := chromedp.Run(browserCtx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			return network.ClearBrowserCookies().Do(ctx)
		}),
		chromedp.Navigate("https://capy.ai/sign-up"),
		chromedp.WaitVisible("#sign-up-email", chromedp.ByQuery),
		chromedp.WaitVisible("#sign-up-password", chromedp.ByQuery),
	); err != nil {
		return "", fmt.Errorf("打开 Capy 注册页失败: %w", err)
	}
	if err := waitForClerkReady(browserCtx, 120*time.Second); err != nil {
		return "", err
	}
	_ = chromedp.Run(browserCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		return page.BringToFront().Do(ctx)
	}))
	if !browserHeadlessEnabled() {
		_ = chromedp.Run(browserCtx, chromedp.Evaluate(`window.focus()`, nil))
	}
	if err := fillInput(browserCtx, "#sign-up-email", email); err != nil {
		return "", fmt.Errorf("填写邮箱失败: %w", err)
	}
	if err := fillInput(browserCtx, "#sign-up-password", password); err != nil {
		return "", fmt.Errorf("填写密码失败: %w", err)
	}
	if err := clickButtonByText(browserCtx, "Continue", true); err != nil {
		return "", fmt.Errorf("提交注册表单失败: %w", err)
	}
	box, solved, err := waitForStableCaptcha(browserCtx, 120*time.Second)
	if err != nil {
		return "", err
	}
	if !solved {
		for _, offset := range []float64{32, 24, 18, 40} {
			x := box.X + offset
			y := box.Y + box.H/2
			if err := clickAt(browserCtx, x, y); err != nil {
				return "", fmt.Errorf("点击 Cloudflare 验证失败: %w", err)
			}
			ok, err := waitForCheckEmail(browserCtx, 12*time.Second)
			if err != nil {
				return "", err
			}
			if ok {
				solved = true
				break
			}
			if updated, err := getCaptchaBox(browserCtx); err == nil && updated.W > 0 && updated.H > 0 {
				box = updated
			}
		}
	}
	if !solved {
		return "", errors.New("Cloudflare Turnstile 验证未通过，请稍后重试")
	}
	state, err := evaluatePageState(browserCtx)
	if err != nil {
		return "", err
	}
	if !strings.Contains(state.URL, "/onboarding") && !strings.Contains(state.URL, "/new") {
		code, err := s.mail.WaitForCode(ctx, email, latestID, since, 2*time.Minute)
		if err != nil {
			return "", err
		}
		if err := fillInput(browserCtx, `input[autocomplete="one-time-code"]`, code); err != nil {
			time.Sleep(time.Second)
			if err := fillInput(browserCtx, `input[autocomplete="one-time-code"]`, code); err != nil {
				return "", fmt.Errorf("填写邮箱验证码失败: %w", err)
			}
		}
		if err := waitForOTPSubmission(browserCtx, 20*time.Second); err != nil {
			return "", fmt.Errorf("提交邮箱验证码失败: %w", err)
		}
	}
	if _, err := waitForOnboardingOrApp(browserCtx, 45*time.Second); err != nil {
		return "", err
	}
	if err := completeOnboarding(browserCtx, "Capy User"); err != nil {
		return "", err
	}
	return getClientCookie(browserCtx)
}
