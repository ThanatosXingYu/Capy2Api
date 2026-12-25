package app

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	maxConcurrentRequests   = 16
	maxConcurrentPerAccount = 4
	queueTimeout            = 15 * time.Second
)

var errQueueTimeout = errors.New("request queue timeout")
var errAccountUnavailable = errors.New("no healthy account is available")

func applyConcurrencyEnv() {
	if value := strings.TrimSpace(os.Getenv("CAPY2API_MAX_CONCURRENT")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			maxConcurrentRequests = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_MAX_CONCURRENT_PER_ACCOUNT")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			maxConcurrentPerAccount = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_DEFAULT_CONCURRENCY")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountDefaultConcurrency = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_MIN_CONCURRENCY")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountMinConcurrency = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_MAX_CONCURRENCY")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountMaxConcurrency = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_DYNAMIC_CONCURRENCY")); value != "" {
		accountDynamicConcurrency = value != "0" && !strings.EqualFold(value, "false")
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_QUEUE_TIMEOUT_MS")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			queueTimeout = time.Duration(parsed) * time.Millisecond
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_NO_PROGRESS_TIMEOUT_MS")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			capyNoProgressTimeout = time.Duration(parsed) * time.Millisecond
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_FAILURE_THRESHOLD")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountFailureThreshold = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_RECOVERY_SUCCESSES")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountRecoverySuccesses = parsed
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_COOLDOWN_BASE_MS")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountCooldownBase = time.Duration(parsed) * time.Millisecond
		}
	}
	if value := strings.TrimSpace(os.Getenv("CAPY2API_ACCOUNT_COOLDOWN_MAX_MS")); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			accountCooldownMax = time.Duration(parsed) * time.Millisecond
		}
	}
	if accountDefaultConcurrency < accountMinConcurrency {
		accountDefaultConcurrency = accountMinConcurrency
	}
	if accountDefaultConcurrency > accountMaxConcurrency {
		accountDefaultConcurrency = accountMaxConcurrency
	}
}

type LimiterSnapshot struct {
	Started             int64                            `json:"started"`
	Completed           int64                            `json:"completed"`
	ClientDisconnected  int64                            `json:"client_disconnected"`
	UpstreamTimeout     int64                            `json:"upstream_timeout"`
	UpstreamIdleTimeout int64                            `json:"upstream_idle_timeout"`
	UpstreamError       int64                            `json:"upstream_error"`
	QueueTimeout        int64                            `json:"queue_timeout"`
	AccountUnavailable  int64                            `json:"account_unavailable"`
	InsufficientQuota   int64                            `json:"insufficient_quota"`
	RelayError          int64                            `json:"relay_error"`
	Active              int                              `json:"active"`
	Queue               int                              `json:"queue"`
	PerAccount          map[string]int                   `json:"per_account"`
	PerAccountLimit     map[string]int                   `json:"per_account_limit,omitempty"`
	Health              map[string]AccountHealthSnapshot `json:"health,omitempty"`
	AccountStats        map[string]AccountUsageStats     `json:"account_stats,omitempty"`
	GlobalMax           int                              `json:"global_max"`
	PerAccountMax       int                              `json:"per_account_max"`
	QueueTimeoutMS      int64                            `json:"queue_timeout_ms"`
}

type RequestLimiter struct {
	mu            sync.Mutex
	notify        chan struct{}
	globalActive  int
	accountActive map[string]int
	queue         int
	snapshot      LimiterSnapshot
	health        *AccountHealthTracker
}

func NewRequestLimiter() *RequestLimiter {
	return &RequestLimiter{
		notify:        make(chan struct{}),
		accountActive: map[string]int{},
	}
}

func (l *RequestLimiter) SetHealthTracker(health *AccountHealthTracker) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.health = health
	l.mu.Unlock()
}

func (l *RequestLimiter) accountLimit(accountID string) int {
	if l.health != nil {
		return l.health.Limit(accountID)
	}
	return maxConcurrentPerAccount
}

func (l *RequestLimiter) accountAllowed(accountID string) bool {
	if l.health == nil {
		return true
	}
	return l.health.Allow(accountID)
}

func (l *RequestLimiter) TryAcquire(accountID string) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.accountAllowed(accountID) {
		return nil, false
	}
	if l.globalActive >= maxConcurrentRequests || l.accountActive[accountID] >= l.accountLimit(accountID) {
		return nil, false
	}
	l.globalActive++
	l.accountActive[accountID]++
	return l.releaseFunc(accountID), true
}

func (l *RequestLimiter) Acquire(ctx context.Context, requestID, accountID string) (func(), error) {
	return l.acquire(ctx, requestID, accountID, false)
}

func (l *RequestLimiter) AcquireContinuation(ctx context.Context, requestID, accountID string) (func(), error) {
	return l.acquire(ctx, requestID, accountID, true)
}

func (l *RequestLimiter) acquire(ctx context.Context, requestID, accountID string, ignoreHealth bool) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	started := time.Now()
	deadline := started.Add(queueTimeout)
	waiting := false
	for {
		l.mu.Lock()
		if !ignoreHealth && !l.accountAllowed(accountID) {
			l.mu.Unlock()
			return nil, errAccountUnavailable
		}
		if l.globalActive < maxConcurrentRequests && l.accountActive[accountID] < l.accountLimit(accountID) {
			l.globalActive++
			l.accountActive[accountID]++
			if waiting {
				l.queue--
				log.Printf("queue_acquired request_id=%s account=%s waited_ms=%d active=%d queue=%d",
					requestID, accountID, time.Since(started).Milliseconds(), l.globalActive, l.queue)
			}
			l.mu.Unlock()
			return l.releaseFunc(accountID), nil
		}
		if !waiting {
			waiting = true
			l.queue++
			log.Printf("queue_wait request_id=%s account=%s active=%d queue=%d timeout=%s",
				requestID, accountID, l.globalActive, l.queue, queueTimeout)
		}
		notify := l.notify
		active := l.globalActive
		queue := l.queue
		l.mu.Unlock()

		remaining := time.Until(deadline)
		if remaining <= 0 {
			l.mu.Lock()
			l.queue--
			l.mu.Unlock()
			log.Printf("queue_timeout request_id=%s account=%s waited_ms=%d active=%d queue=%d",
				requestID, accountID, time.Since(started).Milliseconds(), active, queue)
			return nil, errQueueTimeout
		}
		timer := time.NewTimer(remaining)
		select {
		case <-notify:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			l.mu.Lock()
			l.queue--
			l.mu.Unlock()
			log.Printf("queue_canceled request_id=%s account=%s waited_ms=%d",
				requestID, accountID, time.Since(started).Milliseconds())
			return nil, ctx.Err()
		case <-timer.C:
			l.mu.Lock()
			l.queue--
			l.mu.Unlock()
			log.Printf("queue_timeout request_id=%s account=%s waited_ms=%d active=%d queue=%d",
				requestID, accountID, time.Since(started).Milliseconds(), active, queue)
			return nil, errQueueTimeout
		}
	}
}

func (l *RequestLimiter) AcquireAny(ctx context.Context, requestID string, accountIDs []string) (string, func(), error) {
	if l == nil {
		if len(accountIDs) == 0 {
			return "", nil, errAccountUnavailable
		}
		return accountIDs[0], func() {}, nil
	}
	if len(accountIDs) == 0 {
		return "", nil, errAccountUnavailable
	}
	started := time.Now()
	deadline := started.Add(queueTimeout)
	waiting := false
	for {
		l.mu.Lock()
		allowed := 0
		for _, accountID := range accountIDs {
			if !l.accountAllowed(accountID) {
				continue
			}
			allowed++
			if l.globalActive < maxConcurrentRequests && l.accountActive[accountID] < l.accountLimit(accountID) {
				l.globalActive++
				l.accountActive[accountID]++
				if waiting {
					l.queue--
					log.Printf("queue_acquired request_id=%s account=%s waited_ms=%d active=%d queue=%d",
						requestID, accountID, time.Since(started).Milliseconds(), l.globalActive, l.queue)
				}
				l.mu.Unlock()
				return accountID, l.releaseFunc(accountID), nil
			}
		}
		if allowed == 0 {
			l.mu.Unlock()
			return "", nil, errAccountUnavailable
		}
		if !waiting {
			waiting = true
			l.queue++
			log.Printf("queue_wait request_id=%s accounts=%s active=%d queue=%d timeout=%s",
				requestID, strings.Join(accountIDs, ","), l.globalActive, l.queue, queueTimeout)
		}
		notify := l.notify
		active := l.globalActive
		queue := l.queue
		l.mu.Unlock()

		remaining := time.Until(deadline)
		if remaining <= 0 {
			l.mu.Lock()
			l.queue--
			l.mu.Unlock()
			log.Printf("queue_timeout request_id=%s accounts=%s waited_ms=%d active=%d queue=%d",
				requestID, strings.Join(accountIDs, ","), time.Since(started).Milliseconds(), active, queue)
			return "", nil, errQueueTimeout
		}
		timer := time.NewTimer(remaining)
		select {
		case <-notify:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			l.mu.Lock()
			l.queue--
			l.mu.Unlock()
			log.Printf("queue_canceled request_id=%s accounts=%s waited_ms=%d",
				requestID, strings.Join(accountIDs, ","), time.Since(started).Milliseconds())
			return "", nil, ctx.Err()
		case <-timer.C:
			l.mu.Lock()
			l.queue--
			l.mu.Unlock()
			log.Printf("queue_timeout request_id=%s accounts=%s waited_ms=%d active=%d queue=%d",
				requestID, strings.Join(accountIDs, ","), time.Since(started).Milliseconds(), active, queue)
			return "", nil, errQueueTimeout
		}
	}
}

func (l *RequestLimiter) releaseFunc(accountID string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			if l.globalActive > 0 {
				l.globalActive--
			}
			if l.accountActive[accountID] > 0 {
				l.accountActive[accountID]--
				if l.accountActive[accountID] == 0 {
					delete(l.accountActive, accountID)
				}
			}
			close(l.notify)
			l.notify = make(chan struct{})
			l.mu.Unlock()
		})
	}
}

func (l *RequestLimiter) RecordStarted() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.snapshot.Started++
	l.mu.Unlock()
}

func (l *RequestLimiter) RecordOutcome(outcome string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch outcome {
	case "completed":
		l.snapshot.Completed++
	case "client_disconnected":
		l.snapshot.ClientDisconnected++
	case "upstream_timeout":
		l.snapshot.UpstreamTimeout++
	case "upstream_idle_timeout":
		l.snapshot.UpstreamIdleTimeout++
	case "upstream_error":
		l.snapshot.UpstreamError++
	case "queue_timeout":
		l.snapshot.QueueTimeout++
	case "account_unavailable":
		l.snapshot.AccountUnavailable++
	case "insufficient_quota":
		l.snapshot.InsufficientQuota++
	default:
		l.snapshot.RelayError++
	}
}

func (l *RequestLimiter) Snapshot() LimiterSnapshot {
	if l == nil {
		return LimiterSnapshot{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	result := l.snapshot
	result.Active = l.globalActive
	result.Queue = l.queue
	result.GlobalMax = maxConcurrentRequests
	result.PerAccountMax = maxConcurrentPerAccount
	result.QueueTimeoutMS = queueTimeout.Milliseconds()
	result.PerAccount = make(map[string]int, len(l.accountActive))
	for accountID, count := range l.accountActive {
		result.PerAccount[accountID] = count
	}
	if l.health != nil {
		result.Health = l.health.Snapshot()
		result.PerAccountLimit = make(map[string]int, len(result.Health))
		for accountID := range result.Health {
			result.PerAccountLimit[accountID] = l.health.Limit(accountID)
		}
	}
	return result
}

func (l *RequestLimiter) AccountActive(accountID string) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accountActive[accountID]
}

func (l *RequestLimiter) AccountLimit(accountID string) int {
	if l == nil {
		return maxConcurrentPerAccount
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accountLimit(accountID)
}

func (l *RequestLimiter) StatsLine() string {
	snapshot := l.Snapshot()
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func (l *RequestLimiter) PerAccountSummary() string {
	snapshot := l.Snapshot()
	if len(snapshot.PerAccount) == 0 {
		return "-"
	}
	accountIDs := make([]string, 0, len(snapshot.PerAccount))
	for accountID := range snapshot.PerAccount {
		accountIDs = append(accountIDs, accountID)
	}
	sort.Strings(accountIDs)
	parts := make([]string, 0, len(accountIDs))
	for _, accountID := range accountIDs {
		parts = append(parts, accountID+":"+strconv.Itoa(snapshot.PerAccount[accountID]))
	}
	return strings.Join(parts, ",")
}
