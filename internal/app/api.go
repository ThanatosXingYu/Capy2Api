package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type API struct {
	store        *Store
	capy         *CapyClient
	models       *ModelRouter
	proxy        *Proxy
	keyLimiter   *apiKeyLimiter
	config       *ConfigManager
	mail         *MailClient
	registration *RegistrationService
	jobs         *AccountJobManager
	devicePool   *DevicePool
}

func (a *API) SetDevicePool(pool *DevicePool) {
	a.devicePool = pool
}

func (a *API) HandleStats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.proxy.Stats())
}

func (a *API) triggerDevicePool() {
	if a.devicePool != nil {
		a.devicePool.Trigger()
	}
}

func NewAPI(store *Store, capy *CapyClient, models *ModelRouter, proxy *Proxy, config *ConfigManager) *API {
	mail := NewMailClient(config)
	registration := NewRegistrationService(config, store, capy, mail)
	dataDir := ""
	if dataPath := strings.TrimSpace(config.Snapshot().DataPath); dataPath != "" {
		dataDir = filepath.Dir(dataPath)
	}
	return &API{
		store: store, capy: capy, models: models, proxy: proxy,
		keyLimiter: newAPIKeyLimiter(), config: config, mail: mail,
		registration: registration, jobs: NewAccountJobManager(registration, dataDir),
	}
}

func (a *API) HandleAccounts(w http.ResponseWriter, _ *http.Request) {
	accounts := a.store.Accounts()
	for index := range accounts {
		if a.proxy != nil {
			accounts[index].ActiveRequests, accounts[index].ConcurrencyLimit = a.proxy.AccountConcurrency(accounts[index].ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": accounts})
}

const (
	accountCredentialBundleVersion = 2
	maxAccountCredentialBundleSize = 4 << 20
	maxImportedAccounts            = 100
)

type accountCredentialBundle struct {
	Version    int                           `json:"version"`
	ExportedAt time.Time                     `json:"exported_at"`
	Accounts   []accountCredentialBundleItem `json:"accounts"`
}

type accountCredentialBundleItem struct {
	Name        string          `json:"name"`
	Note        string          `json:"note,omitempty"`
	Enabled     bool            `json:"enabled"`
	User        UserInfo        `json:"user"`
	Credentials CapyCredentials `json:"credentials"`
}

type accountCredentialImportError struct {
	Name   string `json:"name,omitempty"`
	UserID string `json:"user_id,omitempty"`
	Error  string `json:"error"`
}

type accountCredentialImportResponse struct {
	Data     []AccountView                  `json:"data"`
	Imported int                            `json:"imported"`
	Errors   []accountCredentialImportError `json:"errors,omitempty"`
}

func (a *API) HandleAccountCredentialExport(w http.ResponseWriter, r *http.Request) {
	bundle := accountCredentialBundle{
		Version:    accountCredentialBundleVersion,
		ExportedAt: time.Now().UTC(),
		Accounts:   make([]accountCredentialBundleItem, 0),
	}
	accountID := strings.TrimSpace(r.PathValue("id"))
	views := a.store.Accounts()
	if accountID != "" {
		found := false
		for _, view := range views {
			if view.ID == accountID {
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, http.StatusNotFound, errorResponse{Error: "账号不存在"})
			return
		}
		views = []AccountView{{ID: accountID}}
	}
	for _, view := range views {
		account, clientCookie, sessionID, err := a.store.Account(view.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "无法读取账号凭据"})
			return
		}
		account.Credentials.ClientCookie = clientCookie
		account.Credentials.SessionID = sessionID
		account.Credentials.LoginPassword = ""
		account.Credentials.ProxyURL = ""
		bundle.Accounts = append(bundle.Accounts, accountCredentialBundleItem{
			Name: account.Name, Note: account.Note, Enabled: account.Enabled, User: account.User, Credentials: account.Credentials,
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	filename := "capy2api-credentials-v2.json"
	if accountID != "" {
		filename = fmt.Sprintf("capy2api-credentials-%s-v2.json", accountID)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(bundle); err != nil {
		return
	}
}

func (a *API) HandleAccountCredentialImport(w http.ResponseWriter, r *http.Request) {
	var bundle accountCredentialBundle
	if !decodeJSONBody(w, r, &bundle, maxAccountCredentialBundleSize) {
		return
	}
	if bundle.Version != accountCredentialBundleVersion {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "不支持的凭据包版本"})
		return
	}
	if len(bundle.Accounts) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "凭据包不包含账号"})
		return
	}
	if len(bundle.Accounts) > maxImportedAccounts {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("凭据包最多包含 %d 个账号", maxImportedAccounts)})
		return
	}
	result := accountCredentialImportResponse{Data: make([]AccountView, 0, len(bundle.Accounts))}
	seenUsers := make(map[string]struct{}, len(bundle.Accounts))
	for _, item := range bundle.Accounts {
		item.Name = strings.TrimSpace(item.Name)
		item.Note = strings.TrimSpace(item.Note)
		item.Credentials.ClientCookie = strings.TrimSpace(item.Credentials.ClientCookie)
		item.Credentials.SessionID = strings.TrimSpace(item.Credentials.SessionID)
		if item.Credentials.ClientCookie == "" {
			result.Errors = append(result.Errors, accountCredentialImportError{Name: item.Name, UserID: item.User.ID, Error: "缺少 __client cookie"})
			continue
		}
		login, err := a.capy.ValidateLogin(r.Context(), item.Credentials.ClientCookie, item.Credentials.SessionID)
		if err != nil {
			result.Errors = append(result.Errors, accountCredentialImportError{Name: item.Name, UserID: item.User.ID, Error: "登录态无效: " + err.Error()})
			continue
		}
		if _, exists := seenUsers[login.User.ID]; exists {
			result.Errors = append(result.Errors, accountCredentialImportError{Name: item.Name, UserID: login.User.ID, Error: "凭据包中存在重复账号"})
			continue
		}
		seenUsers[login.User.ID] = struct{}{}
		account := Account{
			Name: item.Name, Note: item.Note, Enabled: item.Enabled, User: login.User,
			Credentials: CapyCredentials{CreatedAt: time.Now().UTC()},
		}
		view, err := a.store.ImportAccountCredentials(account, login.ClientCookie, login.SessionID)
		if err != nil {
			result.Errors = append(result.Errors, accountCredentialImportError{Name: item.Name, UserID: login.User.ID, Error: "保存凭据失败"})
			continue
		}
		synced, syncErr := a.capy.Sync(r.Context(), view.ID)
		if syncErr != nil {
			view = applyAccountSyncError(a.store, view.ID, syncErr)
			result.Errors = append(result.Errors, accountCredentialImportError{Name: item.Name, UserID: login.User.ID, Error: "凭据已保存，但账号同步失败: " + syncErr.Error()})
		} else {
			view = synced
		}
		result.Data = append(result.Data, view)
		result.Imported++
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, result)
}

func (a *API) HandleAccountLoginImport(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name          string `json:"name"`
		Note          string `json:"note"`
		Cookie        string `json:"cookie"`
		ClientCookie  string `json:"client_cookie"`
		SessionID     string `json:"session_id"`
		LoginPassword string `json:"login_password"`
		Enabled       *bool  `json:"enabled"`
	}
	if !decodeJSONBody(w, r, &request, 64<<10) {
		return
	}
	clientCookie := strings.TrimSpace(request.ClientCookie)
	if clientCookie == "" {
		clientCookie = strings.TrimSpace(request.Cookie)
	}
	if clientCookie == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "Capy __client cookie is required"})
		return
	}
	login, err := a.capy.ValidateLogin(r.Context(), clientCookie, strings.TrimSpace(request.SessionID))
	if err != nil {
		status := http.StatusBadRequest
		var apiError *capyAPIError
		if errors.As(err, &apiError) && apiError.Status >= 500 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, errorResponse{Error: "Capy 登录态无效: " + err.Error()})
		return
	}
	enabled := true
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	account := Account{
		Name: strings.TrimSpace(request.Name), Note: strings.TrimSpace(request.Note), Enabled: enabled,
		User: login.User, Credentials: CapyCredentials{CreatedAt: time.Now().UTC()},
	}
	view, err := a.store.ImportAccountCredentials(account, login.ClientCookie, login.SessionID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "保存登录态失败: " + err.Error()})
		return
	}
	if loginPassword := strings.TrimSpace(request.LoginPassword); loginPassword != "" {
		if err := a.store.SetAccountLoginPassword(view.ID, loginPassword); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "保存登录密码失败: " + err.Error()})
			return
		}
	}
	synced, syncErr := a.capy.Sync(r.Context(), view.ID)
	if syncErr != nil {
		view = applyAccountSyncError(a.store, view.ID, syncErr)
		a.triggerDevicePool()
		writeJSON(w, http.StatusOK, view)
		return
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, synced)
}

func (a *API) HandleAccountRegister(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Name     string `json:"name"`
		Note     string `json:"note"`
		Proxy    string `json:"proxy"`
	}
	if !decodeJSONBody(w, r, &request, 16<<10) {
		return
	}
	if strings.TrimSpace(request.Email) == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "请填写邮箱地址"})
		return
	}
	job, err := a.jobs.StartRegister([]AccountJobItem{{
		Email: request.Email, Password: request.Password, Name: request.Name, Note: request.Note, Proxy: request.Proxy,
	}}, request.Note)
	if err != nil {
		writeAccountJobError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (a *API) HandleAccountRegisterBatch(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Emails  []string `json:"emails"`
		Proxies []string `json:"proxies"`
		Proxy   string   `json:"proxy"`
		Note    string   `json:"note"`
	}
	if !decodeJSONBody(w, r, &request, 128<<10) {
		return
	}
	items := make([]AccountJobItem, 0, len(request.Emails))
	for index, email := range request.Emails {
		if trimmed := strings.TrimSpace(email); trimmed != "" {
			proxy := strings.TrimSpace(request.Proxy)
			if len(request.Proxies) > 0 {
				proxy = strings.TrimSpace(request.Proxies[index%len(request.Proxies)])
			}
			items = append(items, AccountJobItem{Email: trimmed, Note: request.Note, Proxy: proxy})
		}
	}
	if len(items) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "请至少提供一个邮箱地址"})
		return
	}
	job, err := a.jobs.StartRegister(items, request.Note)
	if err != nil {
		writeAccountJobError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (a *API) HandleAccountCredentialBatchImport(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Accounts []struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			Name     string `json:"name"`
			Note     string `json:"note"`
			Proxy    string `json:"proxy"`
		} `json:"accounts"`
		Proxies []string `json:"proxies"`
		Proxy   string   `json:"proxy"`
	}
	if !decodeJSONBody(w, r, &request, 512<<10) {
		return
	}
	items := make([]AccountJobItem, 0, len(request.Accounts))
	for index, account := range request.Accounts {
		if strings.TrimSpace(account.Email) == "" || strings.TrimSpace(account.Password) == "" {
			continue
		}
		proxy := strings.TrimSpace(account.Proxy)
		if proxy == "" {
			proxy = strings.TrimSpace(request.Proxy)
		}
		if proxy == "" && len(request.Proxies) > 0 {
			proxy = strings.TrimSpace(request.Proxies[index%len(request.Proxies)])
		}
		items = append(items, AccountJobItem{Email: account.Email, Password: account.Password, Name: account.Name, Note: account.Note, Proxy: proxy})
	}
	if len(items) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "请至少提供一组有效的邮箱和密码"})
		return
	}
	job, err := a.jobs.StartImport(items)
	if err != nil {
		writeAccountJobError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func writeAccountJobError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, ErrAccountJobRunning) {
		status = http.StatusConflict
	}
	writeJSON(w, status, errorResponse{Error: err.Error()})
}

func (a *API) HandleAccountJobs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": a.jobs.List()})
}

func (a *API) HandleAccountJob(w http.ResponseWriter, r *http.Request) {
	job, ok := a.jobs.Get(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: "任务不存在"})
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (a *API) HandleDevicePool(w http.ResponseWriter, _ *http.Request) {
	if a.devicePool == nil {
		writeJSON(w, http.StatusOK, DevicePoolStatus{
			Error: "设备池尚未初始化", Containers: []DevicePoolContainer{}, UpdatedAt: time.Now().UTC(),
		})
		return
	}
	writeJSON(w, http.StatusOK, a.devicePool.Status())
}

func (a *API) HandleDevicePoolReconcile(w http.ResponseWriter, _ *http.Request) {
	if a.devicePool == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "设备池尚未初始化"})
		return
	}
	a.devicePool.Trigger()
	writeJSON(w, http.StatusAccepted, a.devicePool.Status())
}

func (a *API) HandleAccountUpdate(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name    *string `json:"name"`
		Note    *string `json:"note"`
		Enabled *bool   `json:"enabled"`
	}
	if !decodeJSONBody(w, r, &request, 8<<10) {
		return
	}
	accountID := r.PathValue("id")
	view, err := a.store.UpdateAccount(accountID, func(account *Account) error {
		if request.Name != nil && strings.TrimSpace(*request.Name) != "" {
			account.Name = strings.TrimSpace(*request.Name)
		}
		if request.Note != nil {
			account.Note = strings.TrimSpace(*request.Note)
		}
		if request.Enabled != nil {
			account.Enabled = *request.Enabled
			if *request.Enabled {
				if account.Status == "paused" || account.Status == "error" || account.Status == "quota_exhausted" {
					account.Status = "active"
					account.LastError = ""
				}
				account.CooldownUntil = nil
				account.ToolCapable = nil
			}
			if !*request.Enabled && !isBannedAccount(*account) {
				account.Status = "paused"
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, view)
}

func (a *API) HandleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteAccount(r.PathValue("id")); err != nil {
		writeStoreError(w, err)
		return
	}
	a.triggerDevicePool()
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) HandleErrorAccountsDelete(w http.ResponseWriter, _ *http.Request) {
	accountIDs, err := a.store.DeleteErrorAccounts()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, map[string]int{"deleted": len(accountIDs)})
}

func (a *API) HandleBannedAccountsDelete(w http.ResponseWriter, _ *http.Request) {
	accountIDs, err := a.store.DeleteBannedAccounts()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, map[string]int{"deleted": len(accountIDs)})
}

func (a *API) HandleInactiveAccountsDelete(w http.ResponseWriter, r *http.Request) {
	includePaused := queryBool(r.URL.Query().Get("paused"))
	includeError := queryBool(r.URL.Query().Get("error"))
	if !includePaused && !includeError {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "请选择要清除的账号类型"})
		return
	}
	accountIDs, err := a.store.DeleteInactiveAccounts(includePaused, includeError)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, map[string]int{"deleted": len(accountIDs)})
}

func queryBool(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value == "1" || value == "true" || value == "yes"
}

func (a *API) HandleAccountSync(w http.ResponseWriter, r *http.Request) {
	accountID := r.PathValue("id")
	view, err := a.capy.Sync(r.Context(), accountID)
	if err != nil {
		applyAccountSyncError(a.store, accountID, err)
		a.triggerDevicePool()
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: err.Error()})
		return
	}
	a.triggerDevicePool()
	writeJSON(w, http.StatusOK, view)
}

type accountSyncFailure struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Error string `json:"error"`
}

type accountSyncResult struct {
	id   string
	name string
	err  error
}

type accountSyncProgress struct {
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Error     string `json:"error,omitempty"`
}

type accountSyncResponse struct {
	Total     int                  `json:"total"`
	Succeeded int                  `json:"succeeded"`
	Failed    int                  `json:"failed"`
	Failures  []accountSyncFailure `json:"failures"`
}

func (a *API) syncAccounts(ctx context.Context, accounts []AccountView, onProgress func(accountSyncProgress)) []accountSyncResult {
	results := make([]accountSyncResult, len(accounts))
	workers := 10
	if len(accounts) < workers {
		workers = len(accounts)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var progressMu sync.Mutex
	completed, succeeded, failed := 0, 0, 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				account := accounts[index]
				syncCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
				_, err := a.capy.Sync(syncCtx, account.ID)
				cancel()
				results[index] = accountSyncResult{id: account.ID, name: account.Name, err: err}
				if err != nil {
					applyAccountSyncError(a.store, account.ID, err)
				}
				progressMu.Lock()
				completed++
				if err != nil {
					failed++
				} else {
					succeeded++
				}
				if onProgress != nil {
					event := accountSyncProgress{
						Completed: completed, Total: len(accounts), Succeeded: succeeded, Failed: failed,
						ID: account.ID, Name: account.Name,
					}
					if err != nil {
						event.Error = err.Error()
					}
					onProgress(event)
				}
				progressMu.Unlock()
			}
		}()
	}
	for index := range accounts {
		select {
		case jobs <- index:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return results
		}
	}
	close(jobs)
	wg.Wait()
	return results
}

func buildAccountSyncResponse(accounts []AccountView, results []accountSyncResult) accountSyncResponse {
	failures := make([]accountSyncFailure, 0)
	for _, result := range results {
		if result.err != nil {
			failures = append(failures, accountSyncFailure{ID: result.id, Name: result.name, Error: result.err.Error()})
		}
	}
	return accountSyncResponse{
		Total: len(accounts), Succeeded: len(accounts) - len(failures), Failed: len(failures), Failures: failures,
	}
}

func (a *API) HandleAccountSyncAll(w http.ResponseWriter, r *http.Request) {
	accounts := a.store.Accounts()
	stream := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") || r.URL.Query().Get("stream") == "1"
	if !stream {
		if len(accounts) == 0 {
			writeJSON(w, http.StatusOK, accountSyncResponse{Total: 0, Succeeded: 0, Failed: 0, Failures: []accountSyncFailure{}})
			return
		}
		results := a.syncAccounts(r.Context(), accounts, nil)
		a.triggerDevicePool()
		writeJSON(w, http.StatusOK, buildAccountSyncResponse(accounts, results))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		if len(accounts) == 0 {
			writeJSON(w, http.StatusOK, accountSyncResponse{Total: 0, Succeeded: 0, Failed: 0, Failures: []accountSyncFailure{}})
			return
		}
		results := a.syncAccounts(r.Context(), accounts, nil)
		a.triggerDevicePool()
		writeJSON(w, http.StatusOK, buildAccountSyncResponse(accounts, results))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	writeEvent := func(event string, payload any) bool {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if len(accounts) == 0 {
		writeEvent("done", accountSyncResponse{Total: 0, Succeeded: 0, Failed: 0, Failures: []accountSyncFailure{}})
		return
	}
	results := a.syncAccounts(r.Context(), accounts, func(progress accountSyncProgress) {
		writeEvent("progress", progress)
	})
	a.triggerDevicePool()
	writeEvent("done", buildAccountSyncResponse(accounts, results))
}

func (a *API) HandleKeys(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": a.store.APIKeys()})
}

func (a *API) HandleCreateKey(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name             string   `json:"name"`
		AllowedModels    []string `json:"allowed_models"`
		ExpiresAt        string   `json:"expires_at"`
		RPMLimit         int      `json:"rpm_limit"`
		ConcurrencyLimit int      `json:"concurrency_limit"`
		RouteStrategy    string   `json:"route_strategy"`
	}
	if !decodeJSONBody(w, r, &request, 16<<10) {
		return
	}
	var expires *time.Time
	if strings.TrimSpace(request.ExpiresAt) != "" {
		parsed, err := time.Parse(time.RFC3339, request.ExpiresAt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "expires_at must use RFC 3339 format"})
			return
		}
		expires = &parsed
	}
	if request.RPMLimit < 0 || request.ConcurrencyLimit < 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "API key limits cannot be negative"})
		return
	}
	if request.RouteStrategy != "" && !validRouteStrategy(request.RouteStrategy) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "route_strategy must be fill or round_robin"})
		return
	}
	view, secret, err := a.store.CreateAPIKeyWithRouting(request.Name, request.AllowedModels, expires, request.RPMLimit, request.ConcurrencyLimit, request.RouteStrategy)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": view, "secret": secret})
}

func (a *API) HandleUpdateKey(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name             *string   `json:"name"`
		Enabled          *bool     `json:"enabled"`
		AllowedModels    *[]string `json:"allowed_models"`
		RPMLimit         *int      `json:"rpm_limit"`
		ConcurrencyLimit *int      `json:"concurrency_limit"`
		RouteStrategy    *string   `json:"route_strategy"`
	}
	if !decodeJSONBody(w, r, &request, 16<<10) {
		return
	}
	if request.Name != nil && strings.TrimSpace(*request.Name) == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "API key name cannot be empty"})
		return
	}
	if (request.RPMLimit != nil && *request.RPMLimit < 0) || (request.ConcurrencyLimit != nil && *request.ConcurrencyLimit < 0) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "API key limits cannot be negative"})
		return
	}
	if request.RouteStrategy != nil && !validRouteStrategy(*request.RouteStrategy) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "route_strategy must be fill or round_robin"})
		return
	}
	view, err := a.store.UpdateAPIKeyWithRouting(r.PathValue("id"), request.Name, request.Enabled, request.AllowedModels, nil, request.RPMLimit, request.ConcurrencyLimit, request.RouteStrategy)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *API) HandleDeleteKey(w http.ResponseWriter, r *http.Request) {
	keyID := r.PathValue("id")
	if err := a.store.DeleteAPIKey(keyID); err != nil {
		writeStoreError(w, err)
		return
	}
	a.keyLimiter.forget(keyID)
	if a.models != nil {
		a.models.ForgetAPIKeyRoutes(keyID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) HandleModels(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"data": a.models.Catalog()})
}

func (a *API) HandleModelSetting(w http.ResponseWriter, r *http.Request) {
	var setting ModelSetting
	if !decodeJSONBody(w, r, &setting, 8<<10) {
		return
	}
	setting.Upstream = strings.TrimSpace(setting.Upstream)
	setting.Alias = strings.TrimSpace(setting.Alias)
	found := false
	for _, model := range a.models.Catalog() {
		if model.Upstream == setting.Upstream {
			found = true
			continue
		}
		if setting.Alias != "" && (model.Alias == setting.Alias || model.Upstream == setting.Alias) {
			writeJSON(w, http.StatusConflict, errorResponse{Error: "model alias is already in use"})
			return
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: "upstream model not found"})
		return
	}
	if err := a.store.SetModelSetting(setting); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, setting)
}

func (a *API) HandleDeleteModel(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Upstream string `json:"upstream"`
	}
	if !decodeJSONBody(w, r, &request, 8<<10) {
		return
	}
	request.Upstream = strings.TrimSpace(request.Upstream)
	if _, exists := a.store.ModelSettings()[request.Upstream]; !exists {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: "model setting not found"})
		return
	}
	if err := a.store.DeleteModelSetting(request.Upstream); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type dashboardResponse struct {
	Range             string              `json:"range"`
	Summary           dashboardSummary    `json:"summary"`
	Trend             []dashboardTrend    `json:"trend"`
	ModelDistribution []modelDistribution `json:"model_distribution"`
	RecentRequests    []auditListItem     `json:"recent_requests"`
}

const dashboardRPMWindow = 10 * time.Minute

type dashboardSummary struct {
	Requests        int64   `json:"requests"`
	RPM             float64 `json:"rpm"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CachedTokens    int64   `json:"cached_tokens"`
	ReasoningTokens int64   `json:"reasoning_tokens"`
	TotalTokens     int64   `json:"total_tokens"`
	CostUSD         float64 `json:"cost_usd"`
	PeakCostUSD     float64 `json:"peak_cost_usd"`
	OffPeakCostUSD  float64 `json:"off_peak_cost_usd"`
	CostCNY         float64 `json:"cost_cny"`
	SuccessRate     float64 `json:"success_rate"`
	AverageLatency  int64   `json:"average_latency_ms"`
	ActiveAccounts  int     `json:"active_accounts"`
	TotalAccounts   int     `json:"total_accounts"`
	ActiveKeys      int     `json:"active_keys"`
}

type dashboardTrend struct {
	Start        time.Time `json:"start"`
	Label        string    `json:"label"`
	Requests     int64     `json:"requests"`
	Errors       int64     `json:"errors"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
}

type modelDistribution struct {
	Model        string `json:"model"`
	Requests     int64  `json:"requests"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

type auditListItem struct {
	ID                  string    `json:"id"`
	Timestamp           time.Time `json:"timestamp"`
	Method              string    `json:"method"`
	Path                string    `json:"path"`
	Model               string    `json:"model"`
	UpstreamModel       string    `json:"upstream_model"`
	AccountName         string    `json:"account_name"`
	KeyName             string    `json:"key_name"`
	Status              int       `json:"status"`
	LatencyMS           int64     `json:"latency_ms"`
	FirstTokenLatencyMS int64     `json:"first_token_latency_ms,omitempty"`
	CompletionLatencyMS int64     `json:"completion_latency_ms,omitempty"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	TokensPerSecond     float64   `json:"tokens_per_second,omitempty"`
	CachedTokens        int64     `json:"cached_tokens,omitempty"`
	ReasoningTokens     int64     `json:"reasoning_tokens,omitempty"`
	CostUSD             float64   `json:"cost_usd,omitempty"`
	Outcome             string    `json:"outcome,omitempty"`
	Streaming           bool      `json:"streaming"`
	HasRequestBody      bool      `json:"has_request_body"`
	HasResponseBody     bool      `json:"has_response_body"`
	RetryCount          int       `json:"retry_count"`
}

type auditListResponse struct {
	Items    []auditListItem `json:"items"`
	Total    int             `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
	Pages    int             `json:"pages"`
}

type auditDetailResponse struct {
	UsageRecord
	AccountName string `json:"account_name"`
	KeyName     string `json:"key_name"`
}

type auditCleanupRequest struct {
	Days int `json:"days"`
}

type auditCleanupResponse struct {
	Affected int       `json:"affected"`
	Cutoff   time.Time `json:"cutoff"`
}

func auditItem(record UsageRecord, accountName, keyName string) auditListItem {
	method := record.Method
	if method == "" {
		method = http.MethodPost
	}
	tokensPerSecond := calculateTokensPerSecond(record)
	return auditListItem{
		ID: record.ID, Timestamp: record.Timestamp, Method: method, Path: record.Path,
		Model: record.Model, UpstreamModel: record.UpstreamModel, AccountName: accountName, KeyName: keyName,
		Status: record.Status, LatencyMS: record.LatencyMS,
		FirstTokenLatencyMS: record.FirstTokenLatencyMS, CompletionLatencyMS: record.CompletionLatencyMS, InputTokens: record.InputTokens,
		OutputTokens: record.OutputTokens, TokensPerSecond: tokensPerSecond, CachedTokens: record.CachedTokens,
		ReasoningTokens: record.ReasoningTokens, CostUSD: estimateDeepSeekRequestCost(record), Outcome: record.Outcome, Streaming: record.Streaming,
		HasRequestBody: record.RequestBody != "", HasResponseBody: record.ResponseBody != "",
		RetryCount: record.RetryCount,
	}
}

func (a *API) auditNames() (map[string]string, map[string]string) {
	accounts := map[string]string{}
	for _, account := range a.store.Accounts() {
		accounts[account.ID] = account.Name
	}
	keys := map[string]string{}
	for _, key := range a.store.APIKeys() {
		keys[key.ID] = key.Name
	}
	return accounts, keys
}

func (a *API) HandleAudits(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	methodFilter := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("method")))
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	statusCode, statusError := strconv.Atoi(statusFilter)
	accounts, keys := a.auditNames()
	response := auditListResponse{Items: []auditListItem{}, Page: page, PageSize: pageSize}
	start := (page - 1) * pageSize
	records := a.store.UsageRecords()
	for index := len(records) - 1; index >= 0; index-- {
		record := records[index]
		method := record.Method
		if method == "" {
			method = http.MethodPost
		}
		if methodFilter != "" && method != methodFilter {
			continue
		}
		switch statusFilter {
		case "success":
			if record.Status < 200 || record.Status >= 400 {
				continue
			}
		case "error":
			if record.Status >= 200 && record.Status < 400 {
				continue
			}
		default:
			if statusError == nil && record.Status != statusCode {
				continue
			}
		}
		accountName, keyName := accounts[record.AccountID], keys[record.APIKeyID]
		if query != "" {
			haystack := strings.ToLower(strings.Join([]string{
				record.ID, record.Path, record.Model, record.UpstreamModel, accountName, keyName,
			}, "\n"))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		if response.Total >= start && len(response.Items) < pageSize {
			response.Items = append(response.Items, auditItem(record, accountName, keyName))
		}
		response.Total++
	}
	response.Pages = (response.Total + pageSize - 1) / pageSize
	writeJSON(w, http.StatusOK, response)
}

func (a *API) HandleAuditDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	records := a.store.UsageRecords()
	for index := len(records) - 1; index >= 0; index-- {
		if records[index].ID != id {
			continue
		}
		record := records[index]
		if record.Method == "" {
			record.Method = http.MethodPost
		}
		record.TokensPerSecond = calculateTokensPerSecond(record)
		accounts, keys := a.auditNames()
		writeJSON(w, http.StatusOK, auditDetailResponse{
			UsageRecord: record, AccountName: accounts[record.AccountID], KeyName: keys[record.APIKeyID],
		})
		return
	}
	writeJSON(w, http.StatusNotFound, errorResponse{Error: "audit request not found"})
}

func (a *API) HandleAuditRecordCleanup(w http.ResponseWriter, r *http.Request) {
	a.handleAuditCleanup(w, r, false)
}

func (a *API) HandleAuditDetailCleanup(w http.ResponseWriter, r *http.Request) {
	a.handleAuditCleanup(w, r, true)
}

func (a *API) handleAuditCleanup(w http.ResponseWriter, r *http.Request, detailsOnly bool) {
	var request auditCleanupRequest
	if !decodeJSONBody(w, r, &request, 1<<10) {
		return
	}
	if request.Days < 1 || request.Days > maxAuditRetention {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("days must be between 1 and %d", maxAuditRetention)})
		return
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -request.Days)
	var (
		affected int
		err      error
	)
	if detailsOnly {
		affected, err = a.store.ClearUsageDetailsBefore(cutoff)
	} else {
		affected, err = a.store.DeleteUsageRecordsBefore(cutoff)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, auditCleanupResponse{Affected: affected, Cutoff: cutoff})
}

func (a *API) HandleDashboard(w http.ResponseWriter, r *http.Request) {
	rangeName := r.URL.Query().Get("range")
	duration, bucket := dashboardRange(rangeName)
	if rangeName == "" {
		rangeName = "24h"
	}
	now := time.Now().UTC()
	start := now.Add(-duration)
	rpmStart := now.Add(-dashboardRPMWindow)
	bucketCount := int(duration / bucket)
	trend := make([]dashboardTrend, bucketCount)
	for i := 0; i < bucketCount; i++ {
		bucketStart := start.Add(time.Duration(i) * bucket)
		label := bucketStart.Format("15:04")
		if bucket >= 24*time.Hour {
			label = bucketStart.Format("01-02")
		}
		trend[i] = dashboardTrend{Start: bucketStart, Label: label}
	}
	response := dashboardResponse{Range: rangeName, Trend: trend}
	models := map[string]*modelDistribution{}
	accounts := map[string]string{}
	modelPricing := map[string]tokenPrice{}
	for _, account := range a.store.Accounts() {
		accounts[account.ID] = account.Name
		response.Summary.TotalAccounts++
		if account.Enabled && account.Status == "active" {
			response.Summary.ActiveAccounts++
		}
		for _, model := range account.Models {
			if model.Pricing == nil {
				continue
			}
			modelPricing[model.ID] = tokenPrice{
				InputCacheMiss: model.Pricing.Input,
				InputCacheHit:  model.Pricing.CacheRead,
				Output:         model.Pricing.Output,
			}
		}
	}
	keys := map[string]string{}
	for _, key := range a.store.APIKeys() {
		keys[key.ID] = key.Name
		if key.Enabled && (key.ExpiresAt == nil || key.ExpiresAt.After(now)) {
			response.Summary.ActiveKeys++
		}
	}
	var latencyTotal int64
	var successes int64
	var recentRequests int64
	records := a.store.UsageRecords()
	for i := len(records) - 1; i >= 0 && len(response.RecentRequests) < 20; i-- {
		record := records[i]
		response.RecentRequests = append(response.RecentRequests, auditItem(record, accounts[record.AccountID], keys[record.APIKeyID]))
	}
	for _, record := range records {
		if record.Timestamp.Before(start) || record.Timestamp.After(now.Add(time.Minute)) {
			continue
		}
		if !record.Timestamp.Before(rpmStart) && !record.Timestamp.After(now) {
			recentRequests++
		}
		response.Summary.Requests++
		response.Summary.InputTokens += record.InputTokens
		response.Summary.OutputTokens += record.OutputTokens
		response.Summary.CachedTokens += record.CachedTokens
		response.Summary.ReasoningTokens += record.ReasoningTokens
		if cost, peak, priced := estimateRequestCost(record, modelPricing); priced {
			response.Summary.CostUSD += cost
			if peak {
				response.Summary.PeakCostUSD += cost
			} else {
				response.Summary.OffPeakCostUSD += cost
			}
		}
		latencyTotal += record.LatencyMS
		if record.Status >= 200 && record.Status < 400 {
			successes++
		}
		index := int(record.Timestamp.Sub(start) / bucket)
		if index >= 0 && index < len(response.Trend) {
			point := &response.Trend[index]
			point.Requests++
			point.InputTokens += record.InputTokens
			point.OutputTokens += record.OutputTokens
			if record.Status < 200 || record.Status >= 400 {
				point.Errors++
			}
		}
		entry := models[record.Model]
		if entry == nil {
			entry = &modelDistribution{Model: record.Model}
			models[record.Model] = entry
		}
		entry.Requests++
		entry.InputTokens += record.InputTokens
		entry.OutputTokens += record.OutputTokens
	}
	response.Summary.RPM = float64(recentRequests) / dashboardRPMWindow.Minutes()
	response.Summary.TotalTokens = response.Summary.InputTokens + response.Summary.OutputTokens + response.Summary.CachedTokens + response.Summary.ReasoningTokens
	response.Summary.CostCNY = response.Summary.CostUSD * usdToCNYRate
	if response.Summary.Requests > 0 {
		response.Summary.SuccessRate = float64(successes) / float64(response.Summary.Requests) * 100
		response.Summary.AverageLatency = latencyTotal / response.Summary.Requests
	}
	for _, entry := range models {
		response.ModelDistribution = append(response.ModelDistribution, *entry)
	}
	sort.Slice(response.ModelDistribution, func(i, j int) bool {
		return response.ModelDistribution[i].Requests > response.ModelDistribution[j].Requests
	})
	writeJSON(w, http.StatusOK, response)
}

func dashboardRange(value string) (time.Duration, time.Duration) {
	switch value {
	case "7d":
		return 7 * 24 * time.Hour, 24 * time.Hour
	case "30d":
		return 30 * 24 * time.Hour, 24 * time.Hour
	default:
		return 24 * time.Hour, time.Hour
	}
}

func (a *API) RequireAPIKey(next func(http.ResponseWriter, *http.Request, APIKey)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(token), "bearer ") {
			token = strings.TrimSpace(token[7:])
		} else {
			token = strings.TrimSpace(r.Header.Get("X-API-Key"))
		}
		key, ok := a.store.AuthenticateAPIKey(token)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="Capy2Api"`)
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "invalid or expired API key")
			return
		}
		release, rejection, allowed := a.keyLimiter.acquire(key)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(rejection.retryAfter))
			writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_exceeded", rejection.message)
			return
		}
		defer release()
		next(w, r, key)
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil || ensureJSONEOF(decoder) != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid request body"})
		return false
	}
	return true
}

func writeStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "not found") {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: "resource not found"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, errorResponse{Error: err.Error()})
}

func parseInt(value string, fallback int) int {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}
