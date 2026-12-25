package app

import (
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	accountDefaultConcurrency = 4
	accountMinConcurrency     = 1
	accountMaxConcurrency     = 4
	accountDynamicConcurrency = true
	accountFailureThreshold   = 2
	accountRecoverySuccesses  = 3
	accountCooldownBase       = 30 * time.Second
	accountCooldownMax        = 5 * time.Minute
	accountHealthWindow       = 20
)

type AccountHealthSnapshot struct {
	AccountID                 string     `json:"account_id"`
	Success                   int64      `json:"success"`
	Failure                   int64      `json:"failure"`
	Timeout                   int64      `json:"timeout"`
	ProtocolError             int64      `json:"protocol_error"`
	ConsecutiveFailures       int        `json:"consecutive_failures"`
	ConsecutiveTimeouts       int        `json:"consecutive_timeouts"`
	ConsecutiveProtocolErrors int        `json:"consecutive_protocol_errors"`
	SuccessRate               float64    `json:"success_rate"`
	ErrorRate                 float64    `json:"error_rate"`
	AvgFirstByteMS            float64    `json:"avg_first_byte_ms"`
	AvgLatencyMS              float64    `json:"avg_latency_ms"`
	P50LatencyMS              float64    `json:"p50_latency_ms"`
	P95LatencyMS              float64    `json:"p95_latency_ms"`
	P99LatencyMS              float64    `json:"p99_latency_ms"`
	MaxLatencyMS              float64    `json:"max_latency_ms"`
	ConcurrencyLimit          int        `json:"concurrency_limit"`
	CooldownUntil             *time.Time `json:"cooldown_until,omitempty"`
	LastError                 string     `json:"last_error,omitempty"`
	LastSuccessAt             *time.Time `json:"last_success_at,omitempty"`
	LastFailureAt             *time.Time `json:"last_failure_at,omitempty"`
	Disabled                  bool       `json:"disabled,omitempty"`
}

type AccountHealthUpdate struct {
	Limit               int
	CooldownUntil       *time.Time
	NewlyCooling        bool
	ClearedCooldown     bool
	ConsecutiveFailures int
}

type accountHealthState struct {
	success                   int64
	failure                   int64
	timeout                   int64
	protocolError             int64
	consecutiveFailures       int
	consecutiveSuccesses      int
	consecutiveTimeouts       int
	consecutiveProtocolErrors int
	limit                     int
	cooldownUntil             time.Time
	lastError                 string
	lastSuccessAt             time.Time
	lastFailureAt             time.Time
	latencies                 []float64
	firstBytes                []float64
	outcomes                  []bool
	disabled                  bool
}

type AccountHealthTracker struct {
	mu       sync.Mutex
	accounts map[string]*accountHealthState
}

func NewAccountHealthTracker() *AccountHealthTracker {
	return &AccountHealthTracker{accounts: map[string]*accountHealthState{}}
}

func (t *AccountHealthTracker) ensureLocked(accountID string) *accountHealthState {
	state := t.accounts[accountID]
	if state == nil {
		state = &accountHealthState{limit: clampAccountConcurrency(accountDefaultConcurrency)}
		t.accounts[accountID] = state
	}
	if state.limit < accountMinConcurrency {
		state.limit = accountMinConcurrency
	}
	if ceiling := accountConcurrencyCeiling(); state.limit > ceiling {
		state.limit = ceiling
	}
	return state
}

func accountConcurrencyCeiling() int {
	ceiling := accountMaxConcurrency
	if maxConcurrentPerAccount > 0 && maxConcurrentPerAccount < ceiling {
		ceiling = maxConcurrentPerAccount
	}
	if ceiling < accountMinConcurrency {
		ceiling = accountMinConcurrency
	}
	return ceiling
}

func clampAccountConcurrency(value int) int {
	if value < accountMinConcurrency {
		return accountMinConcurrency
	}
	if ceiling := accountConcurrencyCeiling(); value > ceiling {
		return ceiling
	}
	return value
}

func (t *AccountHealthTracker) RecordSuccess(accountID string, firstByteMS, latencyMS float64) AccountHealthUpdate {
	if t == nil || accountID == "" {
		return AccountHealthUpdate{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	state := t.ensureLocked(accountID)
	now := time.Now()
	state.success++
	state.consecutiveFailures = 0
	state.consecutiveTimeouts = 0
	state.consecutiveProtocolErrors = 0
	state.consecutiveSuccesses++
	state.lastError = ""
	state.lastSuccessAt = now
	state.outcomes = appendBoundedBool(state.outcomes, true, accountHealthWindow)
	state.latencies = appendBoundedFloat(state.latencies, latencyMS, accountHealthWindow)
	if firstByteMS > 0 {
		state.firstBytes = appendBoundedFloat(state.firstBytes, firstByteMS, accountHealthWindow)
	}
	update := AccountHealthUpdate{Limit: state.limit}
	if !state.cooldownUntil.IsZero() {
		state.cooldownUntil = time.Time{}
		update.ClearedCooldown = true
	}
	if accountDynamicConcurrency && state.limit < accountConcurrencyCeiling() && state.consecutiveSuccesses >= accountRecoverySuccesses {
		state.limit++
		state.consecutiveSuccesses = 0
		update.Limit = state.limit
	}
	return update
}

func (t *AccountHealthTracker) RecordFailure(accountID, code string, firstByteMS, latencyMS float64) AccountHealthUpdate {
	if t == nil || accountID == "" {
		return AccountHealthUpdate{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	state := t.ensureLocked(accountID)
	now := time.Now()
	state.failure++
	state.consecutiveFailures++
	state.consecutiveSuccesses = 0
	state.lastError = code
	state.lastFailureAt = now
	timeout := isTimeoutOutcomeCode(code)
	protocol := isProtocolOutcomeCode(code)
	if timeout {
		state.timeout++
		state.consecutiveTimeouts++
		state.consecutiveProtocolErrors = 0
	} else if protocol {
		state.protocolError++
		state.consecutiveProtocolErrors++
		state.consecutiveTimeouts = 0
	} else {
		state.consecutiveTimeouts = 0
		state.consecutiveProtocolErrors = 0
	}
	state.outcomes = appendBoundedBool(state.outcomes, false, accountHealthWindow)
	state.latencies = appendBoundedFloat(state.latencies, latencyMS, accountHealthWindow)
	if firstByteMS > 0 {
		state.firstBytes = appendBoundedFloat(state.firstBytes, firstByteMS, accountHealthWindow)
	}
	if accountDynamicConcurrency && state.limit > accountMinConcurrency && !protocol {
		state.limit--
	}
	update := AccountHealthUpdate{Limit: state.limit, ConsecutiveFailures: state.consecutiveFailures}
	if state.consecutiveFailures >= accountFailureThreshold {
		exponent := state.consecutiveFailures - accountFailureThreshold
		if exponent > 4 {
			exponent = 4
		}
		duration := accountCooldownBase * time.Duration(1<<exponent)
		if duration > accountCooldownMax {
			duration = accountCooldownMax
		}
		until := now.Add(duration)
		if until.After(state.cooldownUntil) {
			state.cooldownUntil = until
			update.NewlyCooling = true
			update.CooldownUntil = &until
		}
	}
	return update
}

func (t *AccountHealthTracker) Allow(accountID string) bool {
	if t == nil || accountID == "" {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	state := t.ensureLocked(accountID)
	if state.disabled {
		return false
	}
	if state.cooldownUntil.IsZero() {
		return true
	}
	if time.Now().Before(state.cooldownUntil) {
		return false
	}
	state.cooldownUntil = time.Time{}
	return true
}

func (t *AccountHealthTracker) Limit(accountID string) int {
	if t == nil || accountID == "" {
		return maxConcurrentPerAccount
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ensureLocked(accountID).limit
}

func (t *AccountHealthTracker) SetDisabled(accountID string, disabled bool) {
	if t == nil || accountID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureLocked(accountID).disabled = disabled
}

func (t *AccountHealthTracker) Reset(accountID string) {
	if t == nil || accountID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.accounts, accountID)
}

func (t *AccountHealthTracker) AccountSnapshot(accountID string) AccountHealthSnapshot {
	if t == nil || accountID == "" {
		return AccountHealthSnapshot{AccountID: accountID}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	state := t.ensureLocked(accountID)
	return buildAccountHealthSnapshot(accountID, state, time.Now())
}

func buildAccountHealthSnapshot(accountID string, state *accountHealthState, now time.Time) AccountHealthSnapshot {
	snapshot := AccountHealthSnapshot{
		AccountID: accountID, Success: state.success, Failure: state.failure,
		Timeout: state.timeout, ProtocolError: state.protocolError,
		ConsecutiveFailures:       state.consecutiveFailures,
		ConsecutiveTimeouts:       state.consecutiveTimeouts,
		ConsecutiveProtocolErrors: state.consecutiveProtocolErrors,
		ConcurrencyLimit:          state.limit,
		LastError:                 state.lastError, Disabled: state.disabled,
	}
	if total := state.success + state.failure; total > 0 {
		snapshot.ErrorRate = math.Round(float64(state.failure)/float64(total)*10000) / 10000
	}
	if len(state.outcomes) > 0 {
		successes := 0
		for _, outcome := range state.outcomes {
			if outcome {
				successes++
			}
		}
		snapshot.SuccessRate = math.Round(float64(successes)/float64(len(state.outcomes))*10000) / 10000
	}
	if len(state.firstBytes) > 0 {
		snapshot.AvgFirstByteMS = math.Round(averageFloat(state.firstBytes)*100) / 100
	}
	if len(state.latencies) > 0 {
		snapshot.AvgLatencyMS = math.Round(averageFloat(state.latencies)*100) / 100
		sorted := append([]float64(nil), state.latencies...)
		sort.Float64s(sorted)
		snapshot.P50LatencyMS = math.Round(percentileFloat(sorted, 0.50)*100) / 100
		snapshot.P95LatencyMS = math.Round(percentileFloat(sorted, 0.95)*100) / 100
		snapshot.P99LatencyMS = math.Round(percentileFloat(sorted, 0.99)*100) / 100
		snapshot.MaxLatencyMS = math.Round(sorted[len(sorted)-1]*100) / 100
	}
	if !state.cooldownUntil.IsZero() && state.cooldownUntil.After(now) {
		until := state.cooldownUntil
		snapshot.CooldownUntil = &until
	}
	if !state.lastSuccessAt.IsZero() {
		at := state.lastSuccessAt
		snapshot.LastSuccessAt = &at
	}
	if !state.lastFailureAt.IsZero() {
		at := state.lastFailureAt
		snapshot.LastFailureAt = &at
	}
	return snapshot
}

func (t *AccountHealthTracker) Snapshot() map[string]AccountHealthSnapshot {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	result := make(map[string]AccountHealthSnapshot, len(t.accounts))
	now := time.Now()
	for accountID, state := range t.accounts {
		result[accountID] = buildAccountHealthSnapshot(accountID, state, now)
	}
	return result
}

func isTimeoutOutcomeCode(code string) bool {
	switch code {
	case "upstream_timeout", "upstream_idle_timeout", "upstream_stream_error", "device_offline":
		return true
	default:
		return false
	}
}

func isProtocolOutcomeCode(code string) bool {
	switch code {
	case "tool_call_protocol_error", "tool_call_unknown_tool", "tool_call_arguments_invalid",
		"native_tool_arguments_invalid", "parallel_tool_calls_disabled", "tool_choice_violation",
		"model_called_builtin_tool", "invalid_tool_continuation", "duplicate_tool_call",
		"tool_use_without_tool_calls", "empty_upstream_response":
		return true
	default:
		return false
	}
}

func appendBoundedFloat(values []float64, value float64, limit int) []float64 {
	if limit <= 0 {
		return values
	}
	values = append(values, value)
	if len(values) > limit {
		values = values[len(values)-limit:]
	}
	return values
}

func appendBoundedBool(values []bool, value bool, limit int) []bool {
	if limit <= 0 {
		return values
	}
	values = append(values, value)
	if len(values) > limit {
		values = values[len(values)-limit:]
	}
	return values
}

func averageFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	total := 0.0
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

func percentileFloat(sorted []float64, percentile float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if percentile <= 0 {
		return sorted[0]
	}
	if percentile >= 1 {
		return sorted[len(sorted)-1]
	}
	index := int(math.Ceil(percentile*float64(len(sorted)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

type AccountUsageStats struct {
	AccountID          string  `json:"account_id"`
	Requests           int64   `json:"requests"`
	Successes          int64   `json:"successes"`
	Failures           int64   `json:"failures"`
	ClientDisconnected int64   `json:"client_disconnected"`
	Timeouts           int64   `json:"timeouts"`
	ProtocolErrors     int64   `json:"protocol_errors"`
	SuccessRate        float64 `json:"success_rate"`
	ErrorRate          float64 `json:"error_rate"`
	AvgFirstByteMS     float64 `json:"avg_first_byte_ms"`
	AvgLatencyMS       float64 `json:"avg_latency_ms"`
	P50LatencyMS       float64 `json:"p50_latency_ms"`
	P95LatencyMS       float64 `json:"p95_latency_ms"`
	P99LatencyMS       float64 `json:"p99_latency_ms"`
	MaxLatencyMS       float64 `json:"max_latency_ms"`
	LastError          string  `json:"last_error,omitempty"`
}

func accountUsageStats(records []UsageRecord) map[string]AccountUsageStats {
	type accumulator struct {
		stats      AccountUsageStats
		firstBytes []float64
		latencies  []float64
	}
	accumulators := map[string]*accumulator{}
	for _, record := range records {
		if strings.TrimSpace(record.AccountID) == "" {
			continue
		}
		entry := accumulators[record.AccountID]
		if entry == nil {
			entry = &accumulator{stats: AccountUsageStats{AccountID: record.AccountID}}
			accumulators[record.AccountID] = entry
		}
		entry.stats.Requests++
		if record.Outcome == "client_disconnected" || record.Status == 499 {
			entry.stats.ClientDisconnected++
			continue
		}
		success := record.Status >= 200 && record.Status < 400
		if success {
			entry.stats.Successes++
		} else {
			entry.stats.Failures++
			if record.Error != "" {
				entry.stats.LastError = record.Error
			}
		}
		lowerOutcome := strings.ToLower(record.Outcome)
		lowerError := strings.ToLower(record.Error)
		if strings.Contains(lowerOutcome, "timeout") || record.Status == 504 || strings.Contains(lowerError, "timed out") || strings.Contains(lowerError, "no progress") {
			entry.stats.Timeouts++
		}
		if strings.Contains(lowerError, "tool_call_") || strings.Contains(lowerError, "tool call") || strings.Contains(lowerError, "parallel_tool_calls") || strings.Contains(lowerError, "tool_choice") {
			entry.stats.ProtocolErrors++
		}
		if record.FirstTokenLatencyMS > 0 {
			entry.firstBytes = append(entry.firstBytes, float64(record.FirstTokenLatencyMS))
		}
		if record.LatencyMS > 0 {
			entry.latencies = append(entry.latencies, float64(record.LatencyMS))
		}
	}
	result := make(map[string]AccountUsageStats, len(accumulators))
	for accountID, entry := range accumulators {
		stats := entry.stats
		completed := stats.Successes + stats.Failures
		if completed > 0 {
			stats.SuccessRate = math.Round(float64(stats.Successes)/float64(completed)*10000) / 10000
			stats.ErrorRate = math.Round(float64(stats.Failures)/float64(completed)*10000) / 10000
		}
		if len(entry.firstBytes) > 0 {
			stats.AvgFirstByteMS = math.Round(averageFloat(entry.firstBytes)*100) / 100
		}
		if len(entry.latencies) > 0 {
			stats.AvgLatencyMS = math.Round(averageFloat(entry.latencies)*100) / 100
			sort.Float64s(entry.latencies)
			stats.P50LatencyMS = math.Round(percentileFloat(entry.latencies, 0.50)*100) / 100
			stats.P95LatencyMS = math.Round(percentileFloat(entry.latencies, 0.95)*100) / 100
			stats.P99LatencyMS = math.Round(percentileFloat(entry.latencies, 0.99)*100) / 100
			stats.MaxLatencyMS = math.Round(entry.latencies[len(entry.latencies)-1]*100) / 100
		}
		result[accountID] = stats
	}
	return result
}
