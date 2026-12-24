package app

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	maxConcurrentRequests   = 10
	maxConcurrentPerAccount = 3
	queueTimeout            = 30 * time.Second
)

var errQueueTimeout = errors.New("request queue timeout")

type LimiterSnapshot struct {
	Started             int64          `json:"started"`
	Completed           int64          `json:"completed"`
	ClientDisconnected  int64          `json:"client_disconnected"`
	UpstreamTimeout     int64          `json:"upstream_timeout"`
	UpstreamIdleTimeout int64          `json:"upstream_idle_timeout"`
	UpstreamError       int64          `json:"upstream_error"`
	QueueTimeout        int64          `json:"queue_timeout"`
	AccountUnavailable  int64          `json:"account_unavailable"`
	InsufficientQuota   int64          `json:"insufficient_quota"`
	RelayError          int64          `json:"relay_error"`
	Active              int            `json:"active"`
	Queue               int            `json:"queue"`
	PerAccount          map[string]int `json:"per_account"`
	GlobalMax           int            `json:"global_max"`
	PerAccountMax       int            `json:"per_account_max"`
	QueueTimeoutMS      int64          `json:"queue_timeout_ms"`
}

type RequestLimiter struct {
	mu            sync.Mutex
	notify        chan struct{}
	globalActive  int
	accountActive map[string]int
	queue         int
	snapshot      LimiterSnapshot
}

func NewRequestLimiter() *RequestLimiter {
	return &RequestLimiter{
		notify:        make(chan struct{}),
		accountActive: map[string]int{},
	}
}

func (l *RequestLimiter) TryAcquire(accountID string) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.globalActive >= maxConcurrentRequests || l.accountActive[accountID] >= maxConcurrentPerAccount {
		return nil, false
	}
	l.globalActive++
	l.accountActive[accountID]++
	return l.releaseFunc(accountID), true
}

func (l *RequestLimiter) Acquire(ctx context.Context, requestID, accountID string) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	started := time.Now()
	deadline := started.Add(queueTimeout)
	waiting := false
	for {
		l.mu.Lock()
		if l.globalActive < maxConcurrentRequests && l.accountActive[accountID] < maxConcurrentPerAccount {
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
	return result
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
