package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestModelRouterRequiresOnlineDevice(t *testing.T) {
	env := newFakeCapyEnv(t)
	account := env.importAccount()
	routes, err := env.models.ResolveCandidates(testAdsModel, APIKey{ID: "key_1"})
	if err != nil || len(routes) != 1 {
		t.Fatalf("online account routes = %d, err = %v", len(routes), err)
	}
	if _, err := env.store.UpdateAccount(account.ID, func(stored *Account) error {
		stored.Devices = nil
		return nil
	}); err != nil {
		t.Fatalf("clear devices: %v", err)
	}
	routes, err = env.models.ResolveCandidates(testAdsModel, APIKey{ID: "key_1"})
	if len(routes) != 0 {
		t.Fatalf("offline account routes = %d, want 0", len(routes))
	}
	var noDevice *noOnlineDeviceError
	if !errors.As(err, &noDevice) || noDevice.Model != testAdsModel {
		t.Fatalf("offline account error = %v, want noOnlineDeviceError for %s", err, testAdsModel)
	}
	recorder := env.proxyRequest("/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, testAdsModel))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline proxy status = %d, want 503, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "account_unavailable") {
		t.Fatalf("offline proxy body = %s", recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "online device") {
		t.Fatalf("offline proxy body = %s", recorder.Body.String())
	}
}

func TestProxyWaitsForOnlineDevice(t *testing.T) {
	env := newFakeCapyEnv(t)
	account := env.importAccount()
	if err := env.store.SetAccountLoginPassword(account.ID, "pass"); err != nil {
		t.Fatalf("set login password: %v", err)
	}
	if _, err := env.store.UpdateAccount(account.ID, func(stored *Account) error {
		stored.Devices = nil
		return nil
	}); err != nil {
		t.Fatalf("clear devices: %v", err)
	}
	pool := NewDevicePool(env.config, env.store, env.capy)
	env.proxy.SetDevicePool(pool)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, _ = env.store.UpdateAccount(account.ID, func(stored *Account) error {
			stored.Devices = []CapyDevice{{ID: "device_1", Name: "test-device", Connected: true}}
			return nil
		})
	}()
	recorder := env.proxyRequest("/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, testAdsModel))
	if recorder.Code != http.StatusOK {
		t.Fatalf("waiting proxy status = %d, want 200, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("waiting proxy body = %s", recorder.Body.String())
	}
	pool.mu.Lock()
	_, prioritized := pool.priority[account.ID]
	pool.mu.Unlock()
	if !prioritized {
		t.Fatal("offline account was not prioritized for device registration")
	}
}

func TestDevicePoolEnsureModelDeviceAddsPriorityContainer(t *testing.T) {
	env := newFakeCapyEnv(t)
	updated := env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(true)
	updated.DevicePoolSize = 3
	updated.DeviceImage = "capy2api-device:latest"
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update: %v", err)
	}
	first := importPoolAccount(t, env, "first@example.com", "pass-first", "active")
	second := importPoolAccount(t, env, "second@example.com", "pass-second", "active")
	third := importPoolAccount(t, env, "third@example.com", "pass-third", "active")
	for _, account := range []AccountView{first, second, third} {
		setPoolAccountModel(t, env, account.ID, testAdsModel)
		setPoolAccountConnected(t, env, account.ID, true)
	}
	docker, server := newFakeDocker(t)
	t.Setenv("DOCKER_HOST", server.URL)
	pool := NewDevicePool(env.config, env.store, env.capy)
	pool.reconcile()
	if len(docker.containers) != 3 {
		t.Fatalf("initial containers = %d, want 3", len(docker.containers))
	}
	fourth := importPoolAccount(t, env, "fourth@example.com", "pass-fourth", "active")
	setPoolAccountModel(t, env, fourth.ID, testAdsModel)
	setPoolAccountConnected(t, env, fourth.ID, false)
	if !pool.EnsureModelDevice(testAdsModel, false) {
		t.Fatal("EnsureModelDevice did not prioritize the offline model account")
	}
	pool.reconcile()
	if len(docker.containers) != 4 {
		t.Fatalf("containers after demand = %d, want 4", len(docker.containers))
	}
	foundFourth := false
	for _, container := range docker.containers {
		if container.summary.Labels[devicePoolAccountLabel] == fourth.ID {
			foundFourth = true
			break
		}
	}
	if !foundFourth {
		t.Fatalf("priority container for %s was not created", fourth.ID)
	}
	pool.mu.Lock()
	pool.priority = map[string]time.Time{}
	pool.mu.Unlock()
	pool.reconcile()
	if len(docker.containers) != 3 {
		t.Fatalf("containers after demand expiry = %d, want 3", len(docker.containers))
	}
}

func setPoolAccountModel(t *testing.T, env *fakeCapyEnv, accountID, modelID string) {
	t.Helper()
	if _, err := env.store.UpdateAccount(accountID, func(account *Account) error {
		account.Models = []CapyModel{{ID: modelID, Name: modelID, Limits: CapyModelLimits{Context: 128000, Output: 8192}}}
		return nil
	}); err != nil {
		t.Fatalf("set model for %s: %v", accountID, err)
	}
}

func setPoolAccountConnected(t *testing.T, env *fakeCapyEnv, accountID string, connected bool) {
	t.Helper()
	if _, err := env.store.UpdateAccount(accountID, func(account *Account) error {
		if connected {
			account.Devices = []CapyDevice{{ID: "device_" + accountID, Name: "test-device", Connected: true}}
		} else {
			account.Devices = nil
		}
		return nil
	}); err != nil {
		t.Fatalf("set connected for %s: %v", accountID, err)
	}
}

func TestHandleAccountSyncAll(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.importAccountWithCookie("test-cookie-2")
	request := httptest.NewRequest(http.MethodPost, "/api/accounts/sync-all", nil)
	recorder := httptest.NewRecorder()
	env.handler.HandleAccountSyncAll(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("sync-all status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var result struct {
		Total     int `json:"total"`
		Succeeded int `json:"succeeded"`
		Failed    int `json:"failed"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode sync-all: %v", err)
	}
	if result.Total != 2 || result.Succeeded != 2 || result.Failed != 0 {
		t.Fatalf("sync-all result = %+v, want total=2 succeeded=2 failed=0", result)
	}
}

func TestHandleAccountSyncAllStreamsProgress(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.importAccountWithCookie("test-cookie-2")
	request := httptest.NewRequest(http.MethodPost, "/api/accounts/sync-all", nil)
	request.Header.Set("Accept", "text/event-stream")
	recorder := httptest.NewRecorder()
	env.handler.HandleAccountSyncAll(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("sync-all status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "text/event-stream") {
		t.Fatalf("sync-all content-type = %q, want text/event-stream", contentType)
	}
	var progress []accountSyncProgress
	var done *accountSyncResponse
	for _, block := range strings.Split(strings.TrimSpace(recorder.Body.String()), "\n\n") {
		var event, data string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event: ") {
				event = strings.TrimPrefix(line, "event: ")
			}
			if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
		}
		switch event {
		case "progress":
			var item accountSyncProgress
			if err := json.Unmarshal([]byte(data), &item); err != nil {
				t.Fatalf("decode progress %q: %v", data, err)
			}
			progress = append(progress, item)
		case "done":
			var item accountSyncResponse
			if err := json.Unmarshal([]byte(data), &item); err != nil {
				t.Fatalf("decode done %q: %v", data, err)
			}
			done = &item
		}
	}
	if len(progress) != 2 {
		t.Fatalf("progress events = %d, want 2; body = %s", len(progress), recorder.Body.String())
	}
	for index, item := range progress {
		if item.Completed != index+1 || item.Total != 2 {
			t.Fatalf("progress[%d] = %+v, want completed=%d total=2", index, item, index+1)
		}
	}
	if done == nil || done.Total != 2 || done.Succeeded != 2 || done.Failed != 0 {
		t.Fatalf("done event = %+v, want total=2 succeeded=2 failed=0", done)
	}
}

func TestMapCapyErrorDeviceOffline(t *testing.T) {
	proxy := &Proxy{}
	mapped := proxy.mapCapyError(errors.New("This device is offline"))
	if mapped.Status != http.StatusServiceUnavailable || mapped.Code != "device_offline" {
		t.Fatalf("device offline mapping = %+v, want 503 device_offline", mapped)
	}
	if !isAccountRotationError(mapped) {
		t.Fatalf("device offline error should trigger account rotation")
	}
}

func TestCalculateTokensPerSecond(t *testing.T) {
	cases := []struct {
		name   string
		record UsageRecord
		want   float64
	}{
		{name: "non-streaming uses total latency", record: UsageRecord{OutputTokens: 100, LatencyMS: 2000}, want: 50},
		{name: "streaming uses completion latency", record: UsageRecord{OutputTokens: 100, LatencyMS: 2000, CompletionLatencyMS: 500, Streaming: true}, want: 200},
		{name: "streaming tiny completion falls back to total latency", record: UsageRecord{OutputTokens: 100, LatencyMS: 1000, CompletionLatencyMS: 1, Streaming: true}, want: 100},
		{name: "zero output tokens", record: UsageRecord{OutputTokens: 0, LatencyMS: 1000}, want: 0},
	}
	for _, tc := range cases {
		if got := calculateTokensPerSecond(tc.record); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRetryableCreateJamError(t *testing.T) {
	if !retryableCreateJamError(context.DeadlineExceeded) {
		t.Fatalf("context deadline should be retryable when request context is still alive")
	}
	if retryableCreateJamError(context.Canceled) {
		t.Fatalf("context canceled should not be retryable")
	}
	if !retryableCreateJamError(&capyAPIError{Status: http.StatusBadGateway, Message: "bad gateway"}) {
		t.Fatalf("5xx API error should be retryable")
	}
	if retryableCreateJamError(&capyAPIError{Status: http.StatusBadRequest, Message: "bad request"}) {
		t.Fatalf("4xx API error should not be retryable")
	}
}

func TestDeviceOfflineErrorPrioritizesModelAccount(t *testing.T) {
	env := newFakeCapyEnv(t)
	updated := env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(true)
	updated.DevicePoolSize = 3
	updated.DeviceImage = "capy2api-device:latest"
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update: %v", err)
	}
	first := importPoolAccount(t, env, "first@example.com", "pass-first", "active")
	second := importPoolAccount(t, env, "second@example.com", "pass-second", "active")
	third := importPoolAccount(t, env, "third@example.com", "pass-third", "active")
	for _, account := range []AccountView{first, second, third} {
		setPoolAccountModel(t, env, account.ID, testAdsModel)
		setPoolAccountConnected(t, env, account.ID, true)
	}
	_, server := newFakeDocker(t)
	t.Setenv("DOCKER_HOST", server.URL)
	pool := NewDevicePool(env.config, env.store, env.capy)
	pool.reconcile()
	fourth := importPoolAccount(t, env, "fourth@example.com", "pass-fourth", "active")
	setPoolAccountModel(t, env, fourth.ID, testAdsModel)
	setPoolAccountConnected(t, env, fourth.ID, false)
	env.proxy.SetDevicePool(pool)
	env.proxy.ensureDeviceForError("req_test", ModelRoute{Upstream: testAdsModel}, &capyRunError{Code: "device_offline"})
	pool.mu.Lock()
	_, prioritized := pool.priority[fourth.ID]
	pool.mu.Unlock()
	if !prioritized {
		t.Fatal("device_offline did not prioritize another account with the model")
	}
}

func TestModelUnavailableErrorPrioritizesModelAccount(t *testing.T) {
	env := newFakeCapyEnv(t)
	updated := env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(true)
	updated.DevicePoolSize = 3
	updated.DeviceImage = "capy2api-device:latest"
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update: %v", err)
	}
	first := importPoolAccount(t, env, "first@example.com", "pass-first", "active")
	second := importPoolAccount(t, env, "second@example.com", "pass-second", "active")
	third := importPoolAccount(t, env, "third@example.com", "pass-third", "active")
	for _, account := range []AccountView{first, second, third} {
		setPoolAccountModel(t, env, account.ID, testAdsModel)
		setPoolAccountConnected(t, env, account.ID, true)
	}
	_, server := newFakeDocker(t)
	t.Setenv("DOCKER_HOST", server.URL)
	pool := NewDevicePool(env.config, env.store, env.capy)
	pool.reconcile()
	fourth := importPoolAccount(t, env, "fourth@example.com", "pass-fourth", "active")
	setPoolAccountModel(t, env, fourth.ID, testAdsModel)
	setPoolAccountConnected(t, env, fourth.ID, false)
	env.proxy.SetDevicePool(pool)
	env.proxy.ensureDeviceForError("req_test", ModelRoute{Upstream: testAdsModel}, &capyRunError{Code: "model_unavailable"})
	pool.mu.Lock()
	_, prioritized := pool.priority[fourth.ID]
	pool.mu.Unlock()
	if !prioritized {
		t.Fatal("model_unavailable did not prioritize another account with the model")
	}
}

func TestDevicePoolPrefersAdsAccounts(t *testing.T) {
	env := newFakeCapyEnv(t)
	updated := env.config.Snapshot().Config
	updated.DevicePoolEnabled = boolPointer(true)
	updated.DevicePoolSize = 3
	updated.DeviceImage = "capy2api-device:latest"
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config update: %v", err)
	}
	common := CapyModel{ID: "common-model", Name: "common-model"}
	ads := CapyModel{ID: testAdsModel, Name: testAdsModel, Ads: true}
	for index := 0; index < 3; index++ {
		account := importPoolAccount(t, env, fmt.Sprintf("plain%d@example.com", index), fmt.Sprintf("pass-plain%d", index), "active")
		setPoolAccountModels(t, env, account.ID, []CapyModel{common})
		setPoolAccountConnected(t, env, account.ID, true)
	}
	_, server := newFakeDocker(t)
	t.Setenv("DOCKER_HOST", server.URL)
	pool := NewDevicePool(env.config, env.store, env.capy)
	pool.reconcile()
	adsAccounts := make([]AccountView, 0, 2)
	for index := 0; index < 2; index++ {
		account := importPoolAccount(t, env, fmt.Sprintf("ads%d@example.com", index), fmt.Sprintf("pass-ads%d", index), "active")
		setPoolAccountModels(t, env, account.ID, []CapyModel{common, ads})
		setPoolAccountConnected(t, env, account.ID, false)
		adsAccounts = append(adsAccounts, account)
	}
	pool.reconcile()
	selected := map[string]bool{}
	for _, container := range pool.Status().Containers {
		selected[container.AccountID] = true
	}
	for _, account := range adsAccounts {
		if !selected[account.ID] {
			t.Fatalf("ads account %s was not selected; selected = %v", account.ID, selected)
		}
	}
	if len(selected) != 3 {
		t.Fatalf("selected containers = %d, want 3", len(selected))
	}
}

func TestLoginImportStoresLoginPassword(t *testing.T) {
	env := newFakeCapyEnv(t)
	body := `{"name":"Password Account","cookie":"test-cookie","login_password":"pass-imported"}`
	request := httptest.NewRequest(http.MethodPost, "/api/accounts/login-import", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	env.handler.HandleAccountLoginImport(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("login import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var view AccountView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode login import: %v", err)
	}
	password, err := env.store.AccountLoginPassword(view.ID)
	if err != nil || password != "pass-imported" {
		t.Fatalf("stored login password = %q, err = %v, want pass-imported", password, err)
	}
}

func setPoolAccountModels(t *testing.T, env *fakeCapyEnv, accountID string, models []CapyModel) {
	t.Helper()
	if _, err := env.store.UpdateAccount(accountID, func(account *Account) error {
		account.Models = models
		return nil
	}); err != nil {
		t.Fatalf("set models for %s: %v", accountID, err)
	}
}
