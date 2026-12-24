package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	capyWebOrigin         = "https://capy.ai"
	capyWebReferer        = "https://capy.ai/"
	capyClerkAPIVersion   = "2026-11-18"
	capyClerkJSVersion    = "6.50.6"
	capyTokenSafetyMargin = 10 * time.Second
)

type capyCredentialsUnavailableError struct {
	err error
}

func (e *capyCredentialsUnavailableError) Error() string { return e.err.Error() }
func (e *capyCredentialsUnavailableError) Unwrap() error { return e.err }

func capyCredentialsUnavailable(err error) bool {
	var target *capyCredentialsUnavailableError
	return errors.As(err, &target)
}

type capyAPIError struct {
	Status  int
	Code    string
	Message string
	Body    string
}

func (e *capyAPIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("Capy API returned %d: %s", e.Status, e.Message)
	}
	if e.Code != "" {
		return fmt.Sprintf("Capy API returned %d: %s", e.Status, e.Code)
	}
	return fmt.Sprintf("Capy API returned %d", e.Status)
}

type cachedCapyToken struct {
	JWT       string
	ExpiresAt time.Time
}

var capyClerkTokenTimeout = 15 * time.Second

type CapyClient struct {
	config *ConfigManager
	store  *Store
	client *http.Client

	mu     sync.Mutex
	tokens map[string]cachedCapyToken
}

func NewCapyClient(config *ConfigManager, store *Store) *CapyClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 20
	transport.DialContext = (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 30 * time.Second
	transport.ResponseHeaderTimeout = 60 * time.Second
	transport.Proxy = func(request *http.Request) (*url.URL, error) {
		return proxyURLForRequest(request, config.Snapshot().ProxyURL)
	}
	return &CapyClient{
		config: config,
		store:  store,
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("upstream redirects are disabled")
			},
		},
		tokens: map[string]cachedCapyToken{},
	}
}

type capyProfile struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	FirstName   string `json:"firstName"`
	LastName    string `json:"lastName"`
	ImageURL    string `json:"imageUrl"`
	Preferences struct {
		PreferredOrgID string `json:"preferredOrgId"`
		TimeZone       string `json:"timeZone"`
		Model          *struct {
			ModelID       string `json:"modelId"`
			ReasoningMode string `json:"reasoningMode"`
		} `json:"model"`
	} `json:"preferences"`
}

type capyDeviceWire struct {
	ID                string     `json:"id"`
	MachineID         string     `json:"machineId"`
	Name              string     `json:"name"`
	Hostname          string     `json:"hostname"`
	OS                string     `json:"os"`
	Arch              string     `json:"arch"`
	Connected         bool       `json:"connected"`
	Access            string     `json:"access"`
	AgentAccess       string     `json:"agentAccess"`
	ComputerUseAccess string     `json:"computerUseAccess"`
	LastConnectedAt   *time.Time `json:"lastConnectedAt"`
	CreatedAt         *time.Time `json:"createdAt"`
}

type capyBillingWire struct {
	Customer           bool    `json:"customer"`
	PaidAllowed        bool    `json:"paidAllowed"`
	PaymentMethod      bool    `json:"paymentMethod"`
	PendingInvoiceURL  *string `json:"pendingInvoiceUrl"`
	DefaultMachineSize string  `json:"defaultMachineSize"`
	Plans              []struct {
		PlanID           string     `json:"planId"`
		Name             string     `json:"name"`
		Status           string     `json:"status"`
		CanceledAt       *time.Time `json:"canceledAt"`
		ExpiresAt        *time.Time `json:"expiresAt"`
		CurrentPeriodEnd *time.Time `json:"currentPeriodEnd"`
	} `json:"plans"`
	Balance *struct {
		GrantedCredits            float64           `json:"grantedCredits"`
		UsedCredits               float64           `json:"usedCredits"`
		RemainingCredits          float64           `json:"remainingCredits"`
		PlanRemainingCredits      *float64          `json:"planRemainingCredits"`
		PurchasedRemainingCredits *float64          `json:"purchasedRemainingCredits"`
		Unlimited                 bool              `json:"unlimited"`
		Sources                   []json.RawMessage `json:"sources"`
	} `json:"balance"`
	Included []struct {
		Feature   string     `json:"feature"`
		Granted   float64    `json:"granted"`
		Used      float64    `json:"used"`
		Remaining float64    `json:"remaining"`
		ResetsAt  *time.Time `json:"resetsAt"`
	} `json:"included"`
	Period              json.RawMessage   `json:"period"`
	MachineMemory       json.RawMessage   `json:"machineMemory"`
	AutoReload          json.RawMessage   `json:"autoReload"`
	SponsoredAllowance  json.RawMessage   `json:"sponsoredAllowance"`
	SponsoredAllowances []json.RawMessage `json:"sponsoredAllowances"`
	Comp                json.RawMessage   `json:"comp"`
	PastDue             json.RawMessage   `json:"pastDue"`
}

type capyUsageWire struct {
	From    *time.Time `json:"from"`
	To      *time.Time `json:"to"`
	ByRoute []struct {
		Route   string  `json:"route"`
		Credits float64 `json:"credits"`
	} `json:"byRoute"`
}

type CapyJam struct {
	ID             string          `json:"id"`
	Status         string          `json:"status"`
	RunStatus      string          `json:"runStatus"`
	Preview        *string         `json:"preview"`
	PrimaryMachine json.RawMessage `json:"primaryMachine"`
}

type CapyEvent struct {
	ID        string          `json:"id"`
	JamID     string          `json:"jamId"`
	Kind      string          `json:"kind"`
	State     string          `json:"state"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

type CapyEventsPage struct {
	Items       []CapyEvent `json:"items"`
	Cursor      *string     `json:"cursor"`
	NewerCursor *string     `json:"newerCursor"`
	ServerNow   string      `json:"serverNow"`
}

type capyBlock struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Text       string          `json:"text"`
	ToolName   string          `json:"toolName"`
	ToolCallID string          `json:"toolCallId"`
	Args       json.RawMessage `json:"args"`
}

type capyAssistantPayload struct {
	Blocks     []capyBlock `json:"blocks"`
	StopReason string      `json:"stopReason"`
	Usage      *struct {
		InputTokens      int64 `json:"inputTokens"`
		OutputTokens     int64 `json:"outputTokens"`
		CacheReadTokens  int64 `json:"cacheReadTokens"`
		CacheWriteTokens int64 `json:"cacheWriteTokens"`
		ReasoningTokens  int64 `json:"reasoningTokens"`
	} `json:"usage"`
	Model *struct {
		ModelID       string `json:"modelId"`
		ReasoningMode string `json:"reasoningMode"`
	} `json:"model"`
}

type capyMessageUserArgs struct {
	State string `json:"state"`
	Text  string `json:"text"`
}

type capyErrorPayload struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type capyLoginInfo struct {
	User         UserInfo
	SessionID    string
	ClientCookie string
}

type clerkSession struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	ExpireAt     int64  `json:"expire_at"`
	LastActiveAt int64  `json:"last_active_at"`
	User         struct {
		ID             string `json:"id"`
		Username       string `json:"username"`
		FirstName      string `json:"first_name"`
		LastName       string `json:"last_name"`
		ImageURL       string `json:"image_url"`
		EmailAddresses []struct {
			EmailAddress string `json:"email_address"`
		} `json:"email_addresses"`
	} `json:"user"`
}

type clerkClientInfo struct {
	Sessions      []clerkSession
	RotatedCookie string
}

func (c *CapyClient) accountContext(ctx context.Context, accountID string) context.Context {
	if proxy, err := c.store.AccountProxy(accountID); err == nil && proxy != "" {
		return withProxyOverride(ctx, proxy)
	}
	return ctx
}

func (c *CapyClient) Token(ctx context.Context, accountID string) (string, error) {
	ctx = c.accountContext(ctx, accountID)
	c.mu.Lock()
	cached, ok := c.tokens[accountID]
	c.mu.Unlock()
	if ok && cached.JWT != "" && time.Now().Add(capyTokenSafetyMargin).Before(cached.ExpiresAt) {
		return cached.JWT, nil
	}
	_, clientCookie, sessionID, err := c.store.Account(accountID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(clientCookie) == "" {
		return "", &capyCredentialsUnavailableError{err: errors.New("Capy login state is missing; import the __client cookie")}
	}
	if strings.TrimSpace(sessionID) == "" {
		info, resolveErr := c.fetchClerkClient(ctx, clientCookie)
		if resolveErr != nil {
			return "", resolveErr
		}
		session, sessionErr := selectClerkSession(info.Sessions, "")
		if sessionErr != nil {
			return "", sessionErr
		}
		sessionID = session.ID
		if info.RotatedCookie != "" && info.RotatedCookie != clientCookie {
			clientCookie = info.RotatedCookie
			_ = c.store.UpdateAccountCredentials(accountID, clientCookie, sessionID)
		} else {
			_ = c.store.UpdateAccountCredentials(accountID, "", sessionID)
		}
	}
	jwt, expiresAt, err := c.mintClerkToken(ctx, clientCookie, sessionID)
	if err != nil && capyCredentialsUnavailable(err) {
		info, resolveErr := c.fetchClerkClient(ctx, clientCookie)
		if resolveErr == nil {
			if session, sessionErr := selectClerkSession(info.Sessions, ""); sessionErr == nil && session.ID != sessionID {
				sessionID = session.ID
				if info.RotatedCookie != "" {
					clientCookie = info.RotatedCookie
				}
				_ = c.store.UpdateAccountCredentials(accountID, clientCookie, sessionID)
				jwt, expiresAt, err = c.mintClerkToken(ctx, clientCookie, sessionID)
			}
		}
	}
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.tokens[accountID] = cachedCapyToken{JWT: jwt, ExpiresAt: expiresAt}
	c.mu.Unlock()
	return jwt, nil
}

func (c *CapyClient) invalidateToken(accountID string) {
	c.mu.Lock()
	delete(c.tokens, accountID)
	c.mu.Unlock()
}

func (c *CapyClient) fetchClerkClient(ctx context.Context, clientCookie string) (clerkClientInfo, error) {
	base := strings.TrimRight(c.config.Snapshot().ClerkAPIBaseURL, "/")
	endpoint := base + "/v1/client?_clerk_api_version=" + capyClerkAPIVersion + "&_clerk_js_version=" + capyClerkJSVersion
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return clerkClientInfo{}, err
	}
	c.applyClerkHeaders(request, clientCookie)
	response, err := c.client.Do(request)
	if err != nil {
		return clerkClientInfo{}, fmt.Errorf("Capy sign-in service request failed: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return clerkClientInfo{}, err
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound {
		return clerkClientInfo{}, &capyCredentialsUnavailableError{err: fmt.Errorf("Capy login state is invalid or expired (%d); re-import the __client cookie", response.StatusCode)}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return clerkClientInfo{}, fmt.Errorf("Capy sign-in service returned %d: %s", response.StatusCode, compactError(body))
	}
	var envelope struct {
		Response *struct {
			Sessions []clerkSession `json:"sessions"`
		} `json:"response"`
		Sessions []clerkSession `json:"sessions"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return clerkClientInfo{}, fmt.Errorf("decode Capy sign-in response: %w", err)
	}
	sessions := envelope.Sessions
	if envelope.Response != nil {
		sessions = envelope.Response.Sessions
	}
	return clerkClientInfo{Sessions: sessions, RotatedCookie: rotatedClientCookie(response)}, nil
}

func selectClerkSession(sessions []clerkSession, preferredID string) (clerkSession, error) {
	if len(sessions) == 0 {
		return clerkSession{}, &capyCredentialsUnavailableError{err: errors.New("Capy login state has no active session; sign in again and re-import the __client cookie")}
	}
	if preferredID != "" {
		for _, session := range sessions {
			if session.ID == preferredID && session.Status == "active" {
				return session, nil
			}
		}
	}
	for _, session := range sessions {
		if session.Status == "active" {
			return session, nil
		}
	}
	return sessions[0], nil
}

func (c *CapyClient) mintClerkToken(ctx context.Context, clientCookie, sessionID string) (string, time.Time, error) {
	base := strings.TrimRight(c.config.Snapshot().ClerkAPIBaseURL, "/")
	endpoint := base + "/v1/client/sessions/" + url.PathEscape(sessionID) + "/tokens?_clerk_js_version=" + capyClerkJSVersion
	var response *http.Response
	var body []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, capyClerkTokenTimeout)
		request, reqErr := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, nil)
		if reqErr != nil {
			cancel()
			return "", time.Time{}, reqErr
		}
		c.applyClerkHeaders(request, clientCookie)
		response, err = c.client.Do(request)
		if err == nil {
			if response.StatusCode >= 500 && attempt < 2 {
				response.Body.Close()
				cancel()
				if !sleepContext(ctx, time.Duration(attempt+1)*250*time.Millisecond) {
					break
				}
				continue
			}
			body, err = io.ReadAll(io.LimitReader(response.Body, 2<<20))
			response.Body.Close()
			cancel()
			if err == nil {
				break
			}
		} else {
			cancel()
		}
		if ctx.Err() != nil || attempt == 2 {
			break
		}
		if !sleepContext(ctx, time.Duration(attempt+1)*250*time.Millisecond) {
			break
		}
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("Capy token request failed: %w", err)
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound {
		return "", time.Time{}, &capyCredentialsUnavailableError{err: fmt.Errorf("Capy session is no longer active (%d); re-import the __client cookie", response.StatusCode)}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", time.Time{}, fmt.Errorf("Capy token service returned %d: %s", response.StatusCode, compactError(body))
	}
	var envelope struct {
		JWT      string `json:"jwt"`
		Response *struct {
			JWT string `json:"jwt"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return "", time.Time{}, fmt.Errorf("decode Capy token response: %w", err)
	}
	jwt := envelope.JWT
	if jwt == "" && envelope.Response != nil {
		jwt = envelope.Response.JWT
	}
	if jwt == "" {
		return "", time.Time{}, &capyCredentialsUnavailableError{err: errors.New("Capy token service returned an empty token")}
	}
	expiresAt := time.Now().Add(50 * time.Second)
	if expiration, ok := jwtExpiration(jwt); ok {
		expiresAt = expiration
	}
	return jwt, expiresAt, nil
}

func (c *CapyClient) applyClerkHeaders(request *http.Request, clientCookie string) {
	request.Header.Set("Cookie", "__client="+clientCookie)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Origin", capyWebOrigin)
	request.Header.Set("Referer", capyWebReferer)
	request.Header.Set("User-Agent", c.config.Snapshot().UserAgent)
}

func rotatedClientCookie(response *http.Response) string {
	if response == nil {
		return ""
	}
	value := strings.TrimSpace(response.Header.Get("Authorization"))
	value = strings.TrimSpace(strings.TrimPrefix(value, "Bearer "))
	if strings.Count(value, ".") == 2 && strings.HasPrefix(value, "eyJ") {
		return value
	}
	for _, cookie := range response.Cookies() {
		if cookie.Name == "__client" && strings.TrimSpace(cookie.Value) != "" {
			return strings.TrimSpace(cookie.Value)
		}
	}
	return ""
}

func jwtExpiration(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

func (c *CapyClient) ValidateLogin(ctx context.Context, clientCookie, sessionID string) (capyLoginInfo, error) {
	clientCookie = strings.TrimSpace(clientCookie)
	if clientCookie == "" {
		return capyLoginInfo{}, errors.New("__client cookie is required")
	}
	info, err := c.fetchClerkClient(ctx, clientCookie)
	if err != nil {
		return capyLoginInfo{}, err
	}
	session, err := selectClerkSession(info.Sessions, strings.TrimSpace(sessionID))
	if err != nil {
		return capyLoginInfo{}, err
	}
	email := ""
	if len(session.User.EmailAddresses) > 0 {
		email = session.User.EmailAddresses[0].EmailAddress
	}
	name := strings.TrimSpace(strings.TrimSpace(session.User.FirstName + " " + session.User.LastName))
	if name == "" {
		name = email
	}
	if name == "" {
		name = session.User.Username
	}
	rotated := info.RotatedCookie
	if rotated == "" {
		rotated = clientCookie
	}
	return capyLoginInfo{
		User: UserInfo{
			ID: session.User.ID, Username: email, Name: name, Email: email, AvatarURL: session.User.ImageURL,
		},
		SessionID:    session.ID,
		ClientCookie: rotated,
	}, nil
}

func (c *CapyClient) doAppJSON(ctx context.Context, accountID, method, path string, body any, result any) (int, []byte, error) {
	ctx = c.accountContext(ctx, accountID)
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.Token(ctx, accountID)
		if err != nil {
			return 0, nil, err
		}
		base := strings.TrimRight(c.config.Snapshot().CapyAPIBaseURL, "/")
		var reader io.Reader
		if encoded != nil {
			reader = bytes.NewReader(encoded)
		}
		request, err := http.NewRequestWithContext(ctx, method, base+path, reader)
		if err != nil {
			return 0, nil, err
		}
		c.applyAppHeaders(request, token)
		if encoded != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := c.client.Do(request)
		if err != nil {
			return 0, nil, fmt.Errorf("Capy API request failed: %w", err)
		}
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 16<<20))
		_ = response.Body.Close()
		if readErr != nil {
			return response.StatusCode, data, readErr
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateToken(accountID)
			continue
		}
		if response.StatusCode == http.StatusUnauthorized {
			return response.StatusCode, data, &capyCredentialsUnavailableError{err: errors.New("Capy API rejected the session; re-import the __client cookie")}
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return response.StatusCode, data, parseCapyAPIError(response.StatusCode, data)
		}
		if result != nil && len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, result); err != nil {
				return response.StatusCode, data, fmt.Errorf("decode Capy API response: %w", err)
			}
		}
		return response.StatusCode, data, nil
	}
	return 0, nil, errors.New("Capy API request failed")
}

func (c *CapyClient) applyAppHeaders(request *http.Request, token string) {
	snapshot := c.config.Snapshot()
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Origin", capyWebOrigin)
	request.Header.Set("Referer", capyWebReferer)
	request.Header.Set("User-Agent", snapshot.UserAgent)
	request.Header.Set("x-capy-client-id", snapshot.CapyClientID)
	request.Header.Set("x-capy-client-surface", snapshot.CapyClientSurface)
	request.Header.Set("x-capy-client-features", snapshot.CapyClientFeatures)
	request.Header.Set("x-capy-timezone", snapshot.CapyTimezone)
}

func parseCapyAPIError(status int, data []byte) error {
	apiError := &capyAPIError{Status: status, Body: compactError(data)}
	var envelope struct {
		Tag     string `json:"_tag"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		apiError.Code = strings.TrimSpace(envelope.Code)
		if apiError.Code == "" {
			apiError.Code = strings.TrimSpace(envelope.Tag)
		}
		apiError.Message = strings.TrimSpace(envelope.Message)
		if apiError.Message == "" {
			apiError.Message = strings.TrimSpace(envelope.Error)
		}
	}
	return apiError
}

func (c *CapyClient) Profile(ctx context.Context, accountID string) (capyProfile, error) {
	var profile capyProfile
	_, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, "/app/me", nil, &profile)
	return profile, err
}

func (c *CapyClient) Models(ctx context.Context, accountID, orgID string) ([]CapyModel, error) {
	var models []CapyModel
	_, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, "/app/models?orgId="+url.QueryEscape(orgID), nil, &models)
	if models == nil {
		models = []CapyModel{}
	}
	return models, err
}

func (c *CapyClient) Devices(ctx context.Context, accountID, orgID string) ([]CapyDevice, error) {
	var wire []capyDeviceWire
	_, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, "/app/orgs/"+url.PathEscape(orgID)+"/devices", nil, &wire)
	if err != nil {
		return nil, err
	}
	devices := make([]CapyDevice, 0, len(wire))
	for _, item := range wire {
		devices = append(devices, CapyDevice{
			ID: item.ID, MachineID: item.MachineID, Name: item.Name, Hostname: item.Hostname,
			OS: item.OS, Arch: item.Arch, Connected: item.Connected, Access: item.Access,
			AgentAccess: item.AgentAccess, ComputerUseAccess: item.ComputerUseAccess,
			LastConnectedAt: item.LastConnectedAt, CreatedAt: item.CreatedAt,
		})
	}
	return devices, nil
}

func (c *CapyClient) Billing(ctx context.Context, accountID, orgID string) (*CapyBilling, error) {
	var wire capyBillingWire
	if _, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, "/app/orgs/"+url.PathEscape(orgID)+"/billing", nil, &wire); err != nil {
		return nil, err
	}
	billing := &CapyBilling{
		Customer: wire.Customer, PaidAllowed: wire.PaidAllowed, PaymentMethod: wire.PaymentMethod,
		PendingInvoiceURL: wire.PendingInvoiceURL, DefaultMachineSize: wire.DefaultMachineSize,
		Period: wire.Period, MachineMemory: wire.MachineMemory, AutoReload: wire.AutoReload,
		SponsoredAllowance: wire.SponsoredAllowance, SponsoredAllowances: wire.SponsoredAllowances,
		Comp: wire.Comp, PastDue: wire.PastDue,
	}
	billing.Plans = make([]CapyPlan, 0, len(wire.Plans))
	for _, plan := range wire.Plans {
		billing.Plans = append(billing.Plans, CapyPlan{
			PlanID: plan.PlanID, Name: plan.Name, Status: plan.Status,
			CanceledAt: plan.CanceledAt, ExpiresAt: plan.ExpiresAt, CurrentPeriodEnd: plan.CurrentPeriodEnd,
		})
	}
	if wire.Balance != nil {
		billing.Balance = &CapyBalance{
			GrantedCredits: wire.Balance.GrantedCredits, UsedCredits: wire.Balance.UsedCredits,
			RemainingCredits: wire.Balance.RemainingCredits, PlanRemainingCredits: wire.Balance.PlanRemainingCredits,
			PurchasedRemainingCredits: wire.Balance.PurchasedRemainingCredits, Unlimited: wire.Balance.Unlimited,
			Sources: wire.Balance.Sources,
		}
	}
	billing.Included = make([]CapyIncludedBalance, 0, len(wire.Included))
	for _, item := range wire.Included {
		billing.Included = append(billing.Included, CapyIncludedBalance{
			Feature: item.Feature, Granted: item.Granted, Used: item.Used, Remaining: item.Remaining, ResetsAt: item.ResetsAt,
		})
	}
	return billing, nil
}

func (c *CapyClient) Usage(ctx context.Context, accountID, orgID string) (*CapyUsage, error) {
	var wire capyUsageWire
	if _, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, "/app/orgs/"+url.PathEscape(orgID)+"/billing/usage", nil, &wire); err != nil {
		return nil, err
	}
	usage := &CapyUsage{From: wire.From, To: wire.To, ByRoute: make([]CapyUsageRoute, 0, len(wire.ByRoute))}
	for _, item := range wire.ByRoute {
		usage.ByRoute = append(usage.ByRoute, CapyUsageRoute{Route: item.Route, Credits: item.Credits})
	}
	return usage, nil
}

func (c *CapyClient) Sync(ctx context.Context, accountID string) (AccountView, error) {
	account, clientCookie, _, err := c.store.Account(accountID)
	if err != nil {
		return AccountView{}, err
	}
	if strings.TrimSpace(clientCookie) == "" {
		return AccountView{}, &capyCredentialsUnavailableError{err: errors.New("Capy login state is missing; import the __client cookie")}
	}
	profile, err := c.Profile(ctx, accountID)
	if err != nil {
		applyAccountSyncError(c.store, accountID, err)
		return AccountView{}, err
	}
	orgID := strings.TrimSpace(profile.Preferences.PreferredOrgID)
	if orgID == "" {
		err := errors.New("Capy account has no preferred organization")
		applyAccountSyncError(c.store, accountID, err)
		return AccountView{}, err
	}
	models, err := c.Models(ctx, accountID, orgID)
	if err != nil {
		applyAccountSyncError(c.store, accountID, err)
		return AccountView{}, err
	}
	devices, devicesErr := c.Devices(ctx, accountID, orgID)
	if devicesErr != nil {
		devices = account.Devices
	}
	billing, billingErr := c.Billing(ctx, accountID, orgID)
	if billingErr != nil {
		billing = account.Billing
	}
	usage, usageErr := c.Usage(ctx, accountID, orgID)
	if usageErr != nil {
		usage = account.Usage
	}
	now := time.Now().UTC()
	name := strings.TrimSpace(strings.TrimSpace(profile.FirstName + " " + profile.LastName))
	if name == "" {
		name = profile.Email
	}
	view, err := c.store.UpdateAccount(accountID, func(stored *Account) error {
		if strings.TrimSpace(profile.ID) != "" {
			stored.User.ID = profile.ID
		}
		if strings.TrimSpace(profile.Email) != "" {
			stored.User.Email = profile.Email
			stored.User.Username = profile.Email
		}
		if name != "" {
			stored.User.Name = name
		}
		if isGenericAccountName(stored.Name) {
			stored.Name = accountDefaultName(stored.User)
		}
		if strings.TrimSpace(profile.ImageURL) != "" {
			stored.User.AvatarURL = profile.ImageURL
		}
		stored.OrgID = orgID
		stored.Models = models
		stored.Devices = devices
		stored.Billing = billing
		stored.Usage = usage
		stored.LastSyncAt = &now
		stored.Status = "active"
		stored.LastError = ""
		return nil
	})
	if err != nil {
		return AccountView{}, err
	}
	return view, nil
}

func (c *CapyClient) CreateJam(ctx context.Context, accountID, orgID, modelID, reasoningMode, message, deviceID string) (CapyJam, error) {
	requestID := capyULID()
	model := map[string]any{
		"modelId": modelID,
		"modes":   nil,
	}
	if strings.TrimSpace(reasoningMode) != "" {
		model["reasoningMode"] = reasoningMode
	}
	payload := map[string]any{
		"jamId":     "jam_" + capyULID(),
		"requestId": requestID,
		"message":   message,
		"clientKey": requestID,
		"model":     model,
	}
	if strings.TrimSpace(deviceID) != "" {
		payload["device"] = map[string]any{
			"deviceId": strings.TrimSpace(deviceID),
			"workspace": map[string]any{
				"kind":            "worktree",
				"repos":           nil,
				"startFromOrigin": nil,
			},
		}
	}
	var jam CapyJam
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		createCtx, cancel := context.WithTimeout(ctx, capyCreateJamTimeout)
		_, _, err = c.doAppJSON(createCtx, accountID, http.MethodPost, "/app/orgs/"+url.PathEscape(orgID)+"/jams", payload, &jam)
		cancel()
		if err == nil || ctx.Err() != nil || !retryableCreateJamError(err) {
			break
		}
		if !sleepContext(ctx, 300*time.Millisecond) {
			break
		}
	}
	return jam, err
}

func retryableCreateJamError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if isTimeoutError(err) {
		return true
	}
	var apiError *capyAPIError
	if errors.As(err, &apiError) {
		return apiError.Status >= 500
	}
	return false
}

func (c *CapyClient) Events(ctx context.Context, accountID, orgID, jamID, after string) (CapyEventsPage, error) {
	path := "/app/orgs/" + url.PathEscape(orgID) + "/jams/" + url.PathEscape(jamID) + "/events?limit=500"
	if strings.TrimSpace(after) != "" {
		path += "&after=" + url.QueryEscape(after)
	}
	var page CapyEventsPage
	_, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, path, nil, &page)
	if page.Items == nil {
		page.Items = []CapyEvent{}
	}
	return page, err
}

func (c *CapyClient) Jam(ctx context.Context, accountID, orgID, jamID string) (CapyJam, error) {
	var jam CapyJam
	_, _, err := c.doAppJSON(ctx, accountID, http.MethodGet, "/app/orgs/"+url.PathEscape(orgID)+"/jams/"+url.PathEscape(jamID), nil, &jam)
	return jam, err
}

func (c *CapyClient) InterruptJam(ctx context.Context, accountID, orgID, jamID string) error {
	_, _, err := c.doAppJSON(ctx, accountID, http.MethodPost, "/app/orgs/"+url.PathEscape(orgID)+"/jams/"+url.PathEscape(jamID)+"/interrupt", map[string]any{}, nil)
	return err
}

func (c *CapyClient) SelectDevice(account Account, overrideID string) string {
	if c.config.Snapshot().CloudOnly {
		return ""
	}
	if override := strings.TrimSpace(overrideID); override != "" {
		return override
	}
	for _, device := range account.Devices {
		if device.Connected && strings.TrimSpace(device.ID) != "" {
			return device.ID
		}
	}
	return ""
}

type CapySyncService struct {
	capy     *CapyClient
	store    *Store
	interval time.Duration
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
}

func NewCapySyncService(capy *CapyClient, store *Store) *CapySyncService {
	return &CapySyncService{capy: capy, store: store, interval: 30 * time.Minute, stop: make(chan struct{}), done: make(chan struct{})}
}

func (s *CapySyncService) Start() {
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.syncAll()
			case <-s.stop:
				return
			}
		}
	}()
}

func (s *CapySyncService) syncAll() {
	accounts := make([]AccountView, 0)
	for _, account := range s.store.Accounts() {
		if account.Enabled && account.Status == "active" {
			accounts = append(accounts, account)
		}
	}
	if len(accounts) == 0 {
		return
	}
	workers := 10
	if len(accounts) < workers {
		workers = len(accounts)
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for accountID := range jobs {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				if _, err := s.capy.Sync(ctx, accountID); err != nil {
					log.Printf("sync Capy account %s: %v", accountID, err)
				}
				cancel()
			}
		}()
	}
	for _, account := range accounts {
		jobs <- account.ID
	}
	close(jobs)
	wg.Wait()
}

func (s *CapySyncService) Close() {
	s.once.Do(func() { close(s.stop) })
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
	}
}

func compactError(data []byte) string {
	value := strings.TrimSpace(string(data))
	if len(value) > 500 {
		value = value[:500] + "..."
	}
	if value == "" {
		return "empty response"
	}
	return value
}

const capyULIDAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func capyULID() string {
	now := uint64(time.Now().UnixMilli())
	var out [26]byte
	for i := 9; i >= 0; i-- {
		out[i] = capyULIDAlphabet[now%32]
		now /= 32
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		for i := range random {
			random[i] = byte(time.Now().UnixNano() >> (i % 8))
		}
	}
	for i := 0; i < 16; i++ {
		out[10+i] = capyULIDAlphabet[int(random[i])%32]
	}
	return string(out[:])
}
