package app

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIsDeepSeekPeak(t *testing.T) {
	peak := []time.Time{
		time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 24, 6, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 24, 9, 59, 0, 0, time.UTC),
	}
	for _, timestamp := range peak {
		if !isDeepSeekPeak(timestamp) {
			t.Fatalf("expected peak for %s", timestamp.Format(time.RFC3339))
		}
	}
	offPeak := []time.Time{
		time.Date(2026, 12, 24, 0, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 24, 5, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 1, 2, 0, 0, 0, time.UTC),
	}
	for _, timestamp := range offPeak {
		if isDeepSeekPeak(timestamp) {
			t.Fatalf("expected off-peak for %s", timestamp.Format(time.RFC3339))
		}
	}
}

func TestEstimateRequestCostDeepSeekFlash(t *testing.T) {
	record := UsageRecord{
		Model: "deepseek/deepseek-v4.1-flash-1214-ads", UpstreamModel: "deepseek/deepseek-v4.1-flash-1214-ads",
		Timestamp:   time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
		InputTokens: 1_000_000, CachedTokens: 400_000, OutputTokens: 100_000,
	}
	cost, peak, priced := estimateRequestCost(record, nil)
	if !priced || !peak {
		t.Fatalf("priced=%v peak=%v, want priced=true peak=true", priced, peak)
	}
	if math.Abs(cost-0.3024) > 1e-9 {
		t.Fatalf("peak cost = %v, want 0.3024", cost)
	}
	record.Timestamp = time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	cost, peak, priced = estimateRequestCost(record, nil)
	if !priced || peak {
		t.Fatalf("priced=%v peak=%v, want priced=true peak=false", priced, peak)
	}
	if math.Abs(cost-0.1512) > 1e-9 {
		t.Fatalf("off-peak cost = %v, want 0.1512", cost)
	}
}

func TestEstimateRequestCostDeepSeekProAndFallback(t *testing.T) {
	record := UsageRecord{
		Model: "deepseek/deepseek-v4-pro", UpstreamModel: "deepseek/deepseek-v4-pro",
		Timestamp:   time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
		InputTokens: 1_000_000, OutputTokens: 1_000_000,
	}
	cost, peak, priced := estimateRequestCost(record, nil)
	if !priced || !peak || math.Abs(cost-(1.32+3.96)) > 1e-9 {
		t.Fatalf("pro peak cost = %v peak=%v priced=%v, want 5.28", cost, peak, priced)
	}
	fallback := map[string]tokenPrice{"other/model": {InputCacheMiss: 2, InputCacheHit: 0.5, Output: 4}}
	record = UsageRecord{
		Model: "other/model", UpstreamModel: "other/model",
		Timestamp:   time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
		InputTokens: 1_000_000, CachedTokens: 500_000, OutputTokens: 1_000_000,
	}
	cost, peak, priced = estimateRequestCost(record, fallback)
	if !priced || peak || math.Abs(cost-(1+0.25+4)) > 1e-9 {
		t.Fatalf("fallback cost = %v peak=%v priced=%v, want 5.25", cost, peak, priced)
	}
}

func TestImportAccountUsesEmailLocalPartName(t *testing.T) {
	env := newFakeCapyEnv(t)
	view, err := env.store.ImportAccountCredentials(Account{
		Name: "Capy User", Enabled: true,
		User: UserInfo{ID: "user_local", Email: "zdjzp2405fxigg@mail.qlu.edu.kg", Name: "Capy User"},
	}, "cookie-local", "")
	if err != nil {
		t.Fatalf("import account: %v", err)
	}
	if view.Name != "zdjzp2405fxigg" {
		t.Fatalf("account name = %q, want email local part", view.Name)
	}
}

func TestHandleAccountsIncludesConcurrency(t *testing.T) {
	env := newFakeCapyEnv(t)
	account := env.importAccount()
	release, ok := env.proxy.limiter.TryAcquire(account.ID)
	if !ok {
		t.Fatal("failed to acquire account slot")
	}
	defer release()
	recorder := httptest.NewRecorder()
	env.handler.HandleAccounts(recorder, httptest.NewRequest(http.MethodGet, "/api/accounts", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("accounts status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Data []AccountView `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode accounts: %v", err)
	}
	if len(response.Data) != 1 {
		t.Fatalf("accounts = %d, want 1", len(response.Data))
	}
	if response.Data[0].ActiveRequests != 1 || response.Data[0].ConcurrencyLimit <= 0 {
		t.Fatalf("concurrency = %d/%d, want 1/positive", response.Data[0].ActiveRequests, response.Data[0].ConcurrencyLimit)
	}
}
