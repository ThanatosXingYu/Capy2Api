package app

import (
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
