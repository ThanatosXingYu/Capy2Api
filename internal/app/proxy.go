package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Proxy struct {
	config     *ConfigManager
	store      *Store
	router     *ModelRouter
	capy       *CapyClient
	devicePool *DevicePool
	limiter    *RequestLimiter
	health     *AccountHealthTracker
	onBanned   func()
}

type tokenUsage struct {
	Input     int64
	Output    int64
	Cached    int64
	Reasoning int64
}

type auditResponseWriter struct {
	http.ResponseWriter
	mu           sync.Mutex
	status       int
	captureBody  bool
	body         bytes.Buffer
	headersAt    time.Time
	firstWriteAt time.Time
	lastWriteAt  time.Time
}

func (w *auditResponseWriter) WriteHeader(status int) {
	w.mu.Lock()
	if w.status != 0 {
		w.mu.Unlock()
		return
	}
	w.status = status
	if w.headersAt.IsZero() {
		w.headersAt = time.Now()
	}
	if status >= http.StatusBadRequest {
		w.captureBody = true
	}
	w.mu.Unlock()
	w.ResponseWriter.WriteHeader(status)
}

func (w *auditResponseWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = http.StatusOK
		if w.headersAt.IsZero() {
			w.headersAt = time.Now()
		}
	}
	w.mu.Unlock()
	written, err := w.ResponseWriter.Write(data)
	if written > 0 {
		w.mu.Lock()
		now := time.Now()
		if w.firstWriteAt.IsZero() {
			w.firstWriteAt = now
		}
		w.lastWriteAt = now
		if w.captureBody {
			_, _ = w.body.Write(data[:written])
		}
		w.mu.Unlock()
	}
	return written, err
}

func (w *auditResponseWriter) Flush() {
	w.mu.Lock()
	if w.status == 0 {
		w.status = http.StatusOK
		if w.headersAt.IsZero() {
			w.headersAt = time.Now()
		}
	}
	w.mu.Unlock()
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *auditResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *auditResponseWriter) Snapshot() (status int, headersAt, firstWriteAt, lastWriteAt time.Time, body string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status, w.headersAt, w.firstWriteAt, w.lastWriteAt, w.body.String()
}

func NewProxy(config *ConfigManager, store *Store, router *ModelRouter, capy *CapyClient) *Proxy {
	health := NewAccountHealthTracker()
	limiter := NewRequestLimiter()
	limiter.SetHealthTracker(health)
	if router != nil {
		router.SetHealthTracker(health)
		router.SetLimiter(limiter)
	}
	return &Proxy{config: config, store: store, router: router, capy: capy, limiter: limiter, health: health}
}

func (p *Proxy) Health() *AccountHealthTracker {
	return p.health
}

func (p *Proxy) Stats() LimiterSnapshot {
	snapshot := p.limiter.Snapshot()
	if p.store != nil {
		snapshot.AccountStats = accountUsageStats(p.store.UsageRecords())
	}
	return snapshot
}

func (p *Proxy) AccountConcurrency(accountID string) (int, int) {
	if p == nil || p.limiter == nil {
		return 0, 0
	}
	return p.limiter.AccountActive(accountID), p.limiter.AccountLimit(accountID)
}

func (p *Proxy) StatsLine() string {
	return p.limiter.StatsLine()
}

func (p *Proxy) hasQuotaExhaustedAccount() bool {
	for _, account := range p.store.Accounts() {
		if strings.EqualFold(strings.TrimSpace(account.Status), "quota_exhausted") {
			return true
		}
	}
	return false
}

func (p *Proxy) SetDevicePool(pool *DevicePool) {
	p.devicePool = pool
}

func (p *Proxy) resolveRoutesWithDeviceWait(ctx context.Context, requestedModel string, key APIKey, timeout time.Duration) ([]ModelRoute, error) {
	routes, err := p.router.ResolveCandidates(requestedModel, key)
	if err == nil {
		return routes, nil
	}
	var noDevice *noOnlineDeviceError
	if !errors.As(err, &noDevice) || p.devicePool == nil || !p.devicePool.EnsureModelDevice(noDevice.Model, false) {
		return nil, err
	}
	waitTimeout := timeout / 2
	if waitTimeout > 60*time.Second {
		waitTimeout = 60 * time.Second
	}
	if waitTimeout < 2*time.Second {
		waitTimeout = 2 * time.Second
	}
	deadline := time.Now().Add(waitTimeout)
	log.Printf("request waiting for online device model=%s timeout=%s", noDevice.Model, waitTimeout)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		routes, err = p.router.ResolveCandidates(requestedModel, key)
		if err == nil {
			log.Printf("online device ready model=%s waited=%s", noDevice.Model, time.Since(deadline.Add(-waitTimeout)).Round(time.Millisecond))
			return routes, nil
		}
		if !errors.As(err, &noDevice) {
			return nil, err
		}
		if time.Now().After(deadline) {
			log.Printf("request timed out waiting for online device model=%s waited=%s", noDevice.Model, waitTimeout)
			return nil, err
		}
	}
}

func (p *Proxy) HandleModels(w http.ResponseWriter, _ *http.Request, _ APIKey) {
	models := p.router.Catalog()
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		if !model.Enabled || model.AccountCount == 0 || model.Unavailable != "" {
			continue
		}
		data = append(data, map[string]any{
			"id": model.Alias, "object": "model", "created": 0, "owned_by": "capy",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

type capyRunError struct {
	Status      int
	Code        string
	Message     string
	Retryable   bool
	BuiltinTool string
}

func (e *capyRunError) Error() string { return e.Message }

type capyRunResult struct {
	Content            string
	Reasoning          string
	ToolCalls          []chatToolCall
	Usage              tokenUsage
	FinishReason       string
	UpstreamStopReason string
	FinalSeen          bool
}

var streamHeartbeatInterval = 10 * time.Second
var streamHeartbeatTick = 5 * time.Second

type capyEmitter interface {
	Start() error
	Heartbeat() error
	Reasoning(delta string) error
	Content(delta string) error
	ToolCalls(calls []chatToolCall) error
	Started() bool
	WriteError(err *capyRunError) error
	Finish(reason string, usage tokenUsage) error
}

type noopEmitter struct{}

func (noopEmitter) Start() error                    { return nil }
func (noopEmitter) Heartbeat() error                { return nil }
func (noopEmitter) Reasoning(string) error          { return nil }
func (noopEmitter) Content(string) error            { return nil }
func (noopEmitter) ToolCalls([]chatToolCall) error  { return nil }
func (noopEmitter) Started() bool                   { return false }
func (noopEmitter) WriteError(*capyRunError) error  { return nil }
func (noopEmitter) Finish(string, tokenUsage) error { return nil }

func (p *Proxy) HandleRequest(w http.ResponseWriter, r *http.Request, key APIKey) {
	started := time.Now()
	p.limiter.RecordStarted()
	var firstTokenAt time.Time
	markFirstToken := func() {
		if firstTokenAt.IsZero() {
			firstTokenAt = time.Now()
		}
	}
	requestID := randomID("req")
	w.Header().Set("X-Request-Id", requestID)
	config := p.config.Snapshot()
	debugEnabled := config.AuditDebugEnabled
	captured := &auditResponseWriter{ResponseWriter: w, captureBody: debugEnabled}
	w = captured
	audit := UsageRecord{
		ID: requestID, Timestamp: started.UTC(), Method: r.Method, Path: r.URL.Path, APIKeyID: key.ID,
	}
	if debugEnabled {
		audit.RequestHeaders = auditHeaders(r.Header)
	}

	var logicalStatus int
	var clientDisconnectedAt atomic.Int64
	var handlerDone atomic.Bool
	disconnectWatchStop := make(chan struct{})
	disconnectWatchDone := make(chan struct{})
	go func() {
		defer close(disconnectWatchDone)
		select {
		case <-r.Context().Done():
			if !handlerDone.Load() {
				clientDisconnectedAt.Store(time.Now().UnixNano())
			}
		case <-disconnectWatchStop:
		}
	}()

	var stopHeartbeat func()
	defer func() {
		if stopHeartbeat != nil {
			stopHeartbeat()
		}
	}()

	var releaseSlot func()
	defer func() {
		if releaseSlot != nil {
			releaseSlot()
		}
	}()

	state := &requestState{}
	var upstreamStartedAt, upstreamEndedAt time.Time
	var selectedAccountID string

	defer func() {
		handlerDone.Store(true)
		close(disconnectWatchStop)
		<-disconnectWatchDone
		finished := time.Now()
		audit.LatencyMS = finished.Sub(started).Milliseconds()
		if audit.Streaming && !firstTokenAt.IsZero() {
			audit.FirstTokenLatencyMS = firstTokenAt.Sub(started).Milliseconds()
			audit.CompletionLatencyMS = finished.Sub(firstTokenAt).Milliseconds()
		}
		audit.TokensPerSecond = calculateTokensPerSecond(audit)
		status, headersAt, firstWriteAt, lastWriteAt, body := captured.Snapshot()
		audit.Status = status
		if logicalStatus != 0 {
			audit.Status = logicalStatus
		}
		if audit.Status == 0 {
			audit.Status = http.StatusInternalServerError
		}
		if !headersAt.IsZero() {
			t := headersAt.UTC()
			audit.HeadersSentAt = &t
		}
		if !firstWriteAt.IsZero() {
			t := firstWriteAt.UTC()
			audit.FirstSSEAt = &t
		}
		if !lastWriteAt.IsZero() {
			t := lastWriteAt.UTC()
			audit.LastSSEAt = &t
		}
		if disconnected := clientDisconnectedAt.Load(); disconnected != 0 {
			t := time.Unix(0, disconnected).UTC()
			audit.ClientDisconnectedAt = &t
		}
		if !upstreamStartedAt.IsZero() {
			t := upstreamStartedAt.UTC()
			audit.UpstreamStartedAt = &t
		}
		if !upstreamEndedAt.IsZero() {
			t := upstreamEndedAt.UTC()
			audit.UpstreamEndedAt = &t
		}
		audit.UpstreamRunningAtDisconnect = state.jamCreated && !state.jamFinished
		audit.UpstreamCancelled = state.upstreamCancelled
		audit.UpstreamCancelOK = state.upstreamCancelOK
		outcome := classifyOutcome(audit.Status, audit.Error, audit.ClientDisconnectedAt != nil)
		audit.Outcome = outcome
		p.limiter.RecordOutcome(outcome)
		failed := audit.Status >= http.StatusBadRequest
		if (debugEnabled || failed) && len(audit.RequestHeaders) == 0 {
			audit.RequestHeaders = auditHeaders(r.Header)
		}
		if failed && body != "" {
			audit.ResponseBody = body
		}
		if (debugEnabled || failed) && len(audit.ResponseHeaders) == 0 {
			audit.ResponseHeaders = auditHeaders(captured.Header())
		}
		p.record(audit)
		log.Printf("request_summary request_id=%s path=%s model=%s account=%s arrived_at=%s headers_at=%s first_sse_at=%s last_sse_at=%s client_disconnected_at=%s total_ms=%d upstream_started_at=%s upstream_ended_at=%s outcome=%s status=%d tool_choice_transport=prompt retry_count=%d upstream_running_at_disconnect=%v upstream_cancelled=%v upstream_cancel_ok=%v error=%q",
			requestID, r.URL.Path, audit.Model, selectedAccountID,
			formatLogTime(started), formatLogTimePtr(audit.HeadersSentAt), formatLogTimePtr(audit.FirstSSEAt), formatLogTimePtr(audit.LastSSEAt), formatLogTimePtr(audit.ClientDisconnectedAt),
			audit.LatencyMS, formatLogTimePtr(audit.UpstreamStartedAt), formatLogTimePtr(audit.UpstreamEndedAt), outcome, audit.Status, audit.RetryCount,
			audit.UpstreamRunningAtDisconnect, audit.UpstreamCancelled, audit.UpstreamCancelOK, audit.Error)
	}()

	if r.URL.Path == "/v1/completions" || r.URL.Path == "/v1/embeddings" {
		message := "Capy web API does not support this endpoint; use /v1/chat/completions or /v1/responses"
		audit.Error = message
		writeOpenAIError(w, http.StatusBadRequest, "unsupported_endpoint", message)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
	body, err := io.ReadAll(r.Body)
	if debugEnabled {
		audit.RequestBody = string(body)
	}
	if err != nil {
		audit.Error = "request body is too large or unreadable"
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", audit.Error)
		return
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		audit.Error = "request body must be a JSON object"
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", audit.Error)
		return
	}
	var requestedModel string
	if raw := payload["model"]; raw != nil {
		_ = json.Unmarshal(raw, &requestedModel)
	}
	audit.Model = requestedModel
	timeout := time.Duration(config.RequestTimeoutSecs) * time.Second
	routes, err := p.resolveRoutesWithDeviceWait(r.Context(), requestedModel, key, timeout)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			audit.Error = "timed out waiting for an online device"
			writeOpenAIError(w, http.StatusGatewayTimeout, "device_wait_timeout", audit.Error)
			return
		}
		if errors.Is(err, context.Canceled) {
			audit.Error = "request canceled while waiting for an online device"
			writeOpenAIError(w, 499, "client_disconnected", audit.Error)
			return
		}
		status := http.StatusBadRequest
		code := "model_not_found"
		if strings.Contains(err.Error(), "no active account") {
			status = http.StatusServiceUnavailable
			code = "account_unavailable"
			if p.hasQuotaExhaustedAccount() {
				status = http.StatusTooManyRequests
				code = "insufficient_quota"
			}
		}
		audit.Error = err.Error()
		writeOpenAIError(w, status, code, audit.Error)
		return
	}

	streaming := false
	if raw := payload["stream"]; raw != nil {
		_ = json.Unmarshal(raw, &streaming)
	}
	audit.Streaming = streaming

	responsesCompat := r.URL.Path == "/v1/responses"
	var compatContext *responsesCompatContext
	chatPayload := payload
	if responsesCompat {
		converted, context, convertErr := responsesRequestToChat(payload)
		if convertErr != nil {
			audit.Error = convertErr.Error()
			writeOpenAIError(w, http.StatusBadRequest, "unsupported_parameter", audit.Error)
			return
		}
		compatContext = context
		if err := json.Unmarshal(converted, &chatPayload); err != nil {
			audit.Error = "could not decode converted request"
			writeOpenAIError(w, http.StatusInternalServerError, "server_error", audit.Error)
			return
		}
	}

	toolSpec, err := extractToolCallingSpec(chatPayload)
	if err != nil {
		audit.Error = err.Error()
		writeOpenAIError(w, http.StatusBadRequest, "unsupported_parameter", audit.Error)
		return
	}
	if toolSpec != nil {
		filtered := make([]ModelRoute, 0, len(routes))
		for _, route := range routes {
			if route.Account.ToolCapable != nil && !*route.Account.ToolCapable {
				continue
			}
			filtered = append(filtered, route)
		}
		if len(filtered) == 0 {
			audit.Error = "no active tool-capable account is available for this model"
			writeOpenAIError(w, http.StatusServiceUnavailable, "no_active_tool_capable_account", audit.Error)
			return
		}
		routes = filtered
	}
	toolInstructions := buildToolInstructions(toolSpec)
	priorToolResults := collectPriorToolResults(chatPayload["messages"])

	systemPrompt := ""
	if config.SystemPromptEnabled {
		systemPrompt = strings.ReplaceAll(config.SystemPrompt, "{model}", routes[0].Requested)
	}
	prompt, err := buildCapyPromptWithTools(chatPayload["messages"], systemPrompt, toolInstructions)
	if err != nil {
		audit.Error = err.Error()
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", audit.Error)
		return
	}
	reasoningMode := resolveReasoningMode(routes[0].Model, requestedReasoningEffort(chatPayload))
	historyFunctionCalls, historyFunctionCallOutputs := countToolHistory(payload, responsesCompat)
	toolCount := 0
	if toolSpec != nil {
		toolCount = len(toolSpec.Tools)
	}
	logToolRequest := toolSpec != nil || historyFunctionCalls > 0 || historyFunctionCallOutputs > 0
	if logToolRequest {
		log.Printf("tool_request request_id=%s path=%s model=%s tools=%d history_function_calls=%d history_function_call_outputs=%d tool_choice_original=%s tool_choice_upstream=%s tool_choice_transport=prompt",
			requestID, r.URL.Path, requestedModel, toolCount, historyFunctionCalls, historyFunctionCallOutputs, rawToolChoiceValue(payload), effectiveToolChoiceValue(toolSpec))
	}

	requestContext, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	acquiredAccountID, release, err := p.limiter.AcquireAny(requestContext, requestID, routeAccountIDs(routes))
	if err != nil {
		if errors.Is(err, errQueueTimeout) {
			audit.Error = fmt.Sprintf("request queue timeout after %s; all accounts are busy", queueTimeout)
			writeOpenAIError(w, http.StatusServiceUnavailable, "queue_timeout", audit.Error)
			return
		}
		if errors.Is(err, errAccountUnavailable) {
			audit.Error = "no healthy account is available for this model"
			writeOpenAIError(w, http.StatusServiceUnavailable, "account_unavailable", audit.Error)
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			audit.Error = "client disconnected while waiting in queue"
			writeOpenAIError(w, 499, "client_disconnected", audit.Error)
			return
		}
		audit.Error = err.Error()
		writeOpenAIError(w, http.StatusServiceUnavailable, "queue_timeout", audit.Error)
		return
	}
	releaseSlot = release
	selectedAccountID = acquiredAccountID
	selectedIndex := 0
	for index, route := range routes {
		if route.Account.ID == acquiredAccountID {
			selectedIndex = index
			break
		}
	}
	originalIndexes := make([]int, len(routes))
	continuationFlags := make([]bool, len(routes))
	for index := range routes {
		originalIndexes[index] = index
	}
	if selectedIndex > 0 {
		orderedRoutes := make([]ModelRoute, 0, len(routes))
		orderedIndexes := make([]int, 0, len(routes))
		orderedFlags := make([]bool, 0, len(routes))
		orderedRoutes = append(orderedRoutes, routes[selectedIndex])
		orderedIndexes = append(orderedIndexes, selectedIndex)
		orderedFlags = append(orderedFlags, continuationFlags[selectedIndex])
		for index, route := range routes {
			if index == selectedIndex {
				continue
			}
			orderedRoutes = append(orderedRoutes, route)
			orderedIndexes = append(orderedIndexes, index)
			orderedFlags = append(orderedFlags, continuationFlags[index])
		}
		routes = orderedRoutes
		originalIndexes = orderedIndexes
		continuationFlags = orderedFlags
	}

	bufferForTools := toolSpec != nil && streaming
	var emitter capyEmitter = noopEmitter{}
	if streaming {
		if responsesCompat {
			emitter = newResponsesStreamEmitter(w, routes[0], compatContext)
		} else {
			emitter = newChatStreamEmitter(w, requestID, routes[0].Requested)
		}
		if responsesCompat {
			w.Header().Set(responsesFallbackHeader, "chat-completions")
		}
		if err := emitter.Start(); err != nil {
			audit.Error = err.Error()
			writeOpenAIError(w, http.StatusInternalServerError, "server_error", "streaming is not supported by this server")
			return
		}
		stopHeartbeat = startStreamHeartbeat(emitter)
	} else if responsesCompat {
		w.Header().Set(responsesFallbackHeader, "chat-completions")
	}

	var lastRunErr *capyRunError
	currentPrompt := prompt
	toolResults := collectToolResultContents(chatPayload["messages"])
	continuationRetries := 0
	recordedAccountFailures := map[string]bool{}
	recordAccountFailureOnce := func(accountID, code string, firstByteMS, latencyMS float64) {
		if accountID == "" || !isAccountHealthFailureCode(code) || recordedAccountFailures[accountID] {
			return
		}
		recordedAccountFailures[accountID] = true
		p.recordAccountFailure(accountID, code, firstByteMS, latencyMS)
	}
	scheduleContinuationRetry := func(route ModelRoute, originalIndex int) bool {
		if continuationRetries >= maxContinuationRetries {
			return false
		}
		continuationRetries++
		routes = append(routes, route)
		originalIndexes = append(originalIndexes, originalIndex)
		continuationFlags = append(continuationFlags, true)
		return true
	}
	for routeIndex := 0; routeIndex < len(routes); routeIndex++ {
		route := routes[routeIndex]
		if routeIndex > 0 {
			if releaseSlot != nil {
				releaseSlot()
				releaseSlot = nil
			}
			if continuationFlags[routeIndex] {
				releaseSlot, err = p.limiter.AcquireContinuation(requestContext, requestID, route.Account.ID)
			} else {
				releaseSlot, err = p.limiter.Acquire(requestContext, requestID, route.Account.ID)
			}
			if err != nil {
				if errors.Is(err, errAccountUnavailable) {
					lastRunErr = &capyRunError{Status: http.StatusServiceUnavailable, Code: "account_unavailable", Message: "no healthy account is available for this model"}
					continue
				}
				if errors.Is(err, errQueueTimeout) {
					lastRunErr = &capyRunError{Status: http.StatusServiceUnavailable, Code: "queue_timeout", Message: fmt.Sprintf("request queue timeout after %s; all accounts are busy", queueTimeout)}
					break
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					audit.Error = "client disconnected while waiting in queue"
					if streaming && emitter.Started() {
						_ = emitter.WriteError(&capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"})
						logicalStatus = 499
					} else {
						writeOpenAIError(w, 499, "client_disconnected", audit.Error)
					}
					return
				}
				lastRunErr = &capyRunError{Status: http.StatusServiceUnavailable, Code: "queue_timeout", Message: err.Error()}
				continue
			}
		}
		originalIndex := originalIndexes[routeIndex]
		audit.UpstreamModel = route.Upstream
		audit.AccountID = route.Account.ID
		selectedAccountID = route.Account.ID
		state.jamCreated = false
		state.jamFinished = false
		state.upstreamCancelled = false
		state.upstreamCancelOK = false
		deviceID := p.capy.SelectDevice(route.Account, config.CapyDeviceID)

		attemptStarted := time.Now()
		var attemptFirstTokenAt time.Time
		markAttemptFirstToken := func() {
			if attemptFirstTokenAt.IsZero() {
				attemptFirstTokenAt = time.Now()
			}
			markFirstToken()
		}
		upstreamStartedAt = attemptStarted
		jam, err := p.capy.CreateJam(requestContext, route.Account.ID, route.Account.OrgID, route.Model.ID, reasoningMode, currentPrompt, deviceID)
		if err != nil {
			upstreamEndedAt = time.Now()
			runErr := p.mapCapyError(err)
			recordAccountFailureOnce(route.Account.ID, runErr.Code, 0, float64(time.Since(attemptStarted).Milliseconds()))
			p.ensureDeviceForError(requestID, route, runErr)
			if isAccountRotationError(runErr) {
				p.recordAccountRotationError(route.Account.ID, runErr)
			}
			lastRunErr = runErr
			if isRetryableRunError(runErr) && routeIndex < len(routes)-1 {
				audit.RetryCount++
				continue
			}
			audit.Error = runErr.Message
			if streaming && emitter.Started() {
				_ = emitter.WriteError(runErr)
				logicalStatus = runErr.Status
				return
			}
			writeOpenAIError(w, runErr.Status, runErr.Code, runErr.Message)
			return
		}
		state.jamCreated = true
		state.jamFinished = false

		result, runErr := p.runCapyJam(requestContext, requestID, route, jam.ID, emitter, markAttemptFirstToken, bufferForTools, toolSpec, state)
		upstreamEndedAt = time.Now()
		if runErr != nil {
			firstByteMS := 0.0
			if !attemptFirstTokenAt.IsZero() {
				firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
			}
			recordAccountFailureOnce(route.Account.ID, runErr.Code, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
			p.ensureDeviceForError(requestID, route, runErr)
			if isAccountRotationError(runErr) {
				p.recordAccountRotationError(route.Account.ID, runErr)
			}
			p.cancelJamIfNeeded(requestID, route, jam.ID, state)
			lastRunErr = runErr
			if runErr.Code == "model_called_builtin_tool" {
				currentPrompt = buildBuiltinToolRetryPrompt(prompt, runErr.BuiltinTool, toolSpec)
			}
			if runErr.Code == "native_tool_arguments_invalid" {
				currentPrompt = buildNativeToolRetryPrompt(prompt, runErr.BuiltinTool, runErr.Message, toolSpec)
			}
			canRetry := routeIndex < len(routes)-1 && (!streaming || firstTokenAt.IsZero())
			if !canRetry && (runErr.Code == "model_called_builtin_tool" || runErr.Code == "native_tool_arguments_invalid") && isRetryableRunError(runErr) && (!streaming || firstTokenAt.IsZero()) {
				if scheduleContinuationRetry(route, originalIndex) {
					audit.RetryCount++
					log.Printf("builtin_tool_retry_scheduled request_id=%s account=%s tool=%s reason=%s retry_count=%d", requestID, route.Account.ID, runErr.BuiltinTool, runErr.Code, audit.RetryCount)
					continue
				}
			}
			if canRetry && isRetryableRunError(runErr) {
				audit.RetryCount++
				continue
			}
			audit.Error = runErr.Message
			if streaming && emitter.Started() {
				_ = emitter.WriteError(runErr)
				logicalStatus = runErr.Status
				audit.InputTokens, audit.OutputTokens = result.Usage.Input, result.Usage.Output
				audit.CachedTokens, audit.ReasoningTokens = result.Usage.Cached, result.Usage.Reasoning
				return
			}
			writeOpenAIError(w, runErr.Status, runErr.Code, runErr.Message)
			return
		}
		state.jamFinished = true

		if toolSpec != nil {
			if toolErr := applyToolCallsToResult(&result, toolSpec); toolErr != nil {
				firstByteMS := 0.0
				if !attemptFirstTokenAt.IsZero() {
					firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
				}
				recordAccountFailureOnce(route.Account.ID, toolErr.Code, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
				if toolErr.Code == "model_tools_unsupported" {
					p.recordAccountRotationError(route.Account.ID, toolErr)
					log.Printf("tool_result request_id=%s account=%s upstream_model=%s upstream_stop_reason=%s finish_reason=error tool_calls=- error=%s",
						requestID, route.Account.ID, route.Upstream, result.UpstreamStopReason, toolErr.Message)
				}
				if toolErr.Code == "tool_call_unknown_tool" {
					log.Printf("tool_call_unknown_tool request_id=%s account=%s upstream_model=%s error=%s available_tools=%s raw_upstream_response=%s",
						requestID, route.Account.ID, route.Upstream, toolErr.Message, toolNames(toolSpec), truncateLogValue(result.Content, 4000))
				}
				lastRunErr = toolErr
				canRetry := routeIndex < len(routes)-1 && (!streaming || firstTokenAt.IsZero())
				if canRetry && isRetryableRunError(toolErr) {
					audit.RetryCount++
					continue
				}
				audit.Error = toolErr.Message
				if streaming && emitter.Started() {
					_ = emitter.WriteError(toolErr)
					logicalStatus = toolErr.Status
					return
				}
				writeOpenAIError(w, toolErr.Status, toolErr.Code, toolErr.Message)
				return
			}
			if len(result.ToolCalls) == 0 && strings.EqualFold(strings.TrimSpace(result.UpstreamStopReason), "tool_use") && !result.FinalSeen {
				firstByteMS := 0.0
				if !attemptFirstTokenAt.IsZero() {
					firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
				}
				runErr := &capyRunError{Status: http.StatusBadGateway, Code: "tool_use_without_tool_calls", Message: "upstream stopped for tool use but returned no tool calls"}
				recordAccountFailureOnce(route.Account.ID, runErr.Code, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
				p.cancelJamForRetry(requestID, route, jam.ID, state)
				lastRunErr = runErr
				currentPrompt = buildToolUseRetryPrompt(prompt)
				canRetry := routeIndex < len(routes)-1 && (!streaming || firstTokenAt.IsZero())
				if canRetry && isRetryableRunError(runErr) {
					audit.RetryCount++
					continue
				}
				if !canRetry && isRetryableRunError(runErr) && (!streaming || firstTokenAt.IsZero()) {
					if scheduleContinuationRetry(route, originalIndex) {
						audit.RetryCount++
						log.Printf("tool_use_retry_scheduled request_id=%s account=%s retry_count=%d", requestID, route.Account.ID, audit.RetryCount)
						continue
					}
				}
				log.Printf("tool_use_without_tool_calls request_id=%s account=%s upstream_stop_reason=%s finish_reason=%s content_chars=%d", requestID, route.Account.ID, result.UpstreamStopReason, result.FinishReason, len(result.Content))
				audit.Error = runErr.Message
				if streaming && emitter.Started() {
					_ = emitter.WriteError(runErr)
					logicalStatus = runErr.Status
					return
				}
				writeOpenAIError(w, runErr.Status, runErr.Code, runErr.Message)
				return
			}
		}
		if logToolRequest {
			log.Printf("tool_result request_id=%s account=%s upstream_model=%s upstream_stop_reason=%s finish_reason=%s tool_calls=%s content_chars=%d",
				requestID, route.Account.ID, route.Upstream, result.UpstreamStopReason, result.FinishReason, toolCallNames(result.ToolCalls), len(result.Content))
		}
		if toolSpec != nil {
			duplicateOnly := false
			duplicateReadOnlyFinal := false
			duplicateCalls := make([]chatToolCall, 0, len(result.ToolCalls))
			if len(result.ToolCalls) > 0 {
				remaining := make([]chatToolCall, 0, len(result.ToolCalls))
				batchSeen := map[string]bool{}
				for _, call := range result.ToolCalls {
					if isReadOnlyToolCall(call) && !isTransferFilesConvertedBashCall(call) {
						remaining = append(remaining, call)
						continue
					}
					key := strings.TrimSpace(call.Function.Name) + "\x00" + normalizeDuplicateArguments(call.Function.Arguments)
					if _, ok := priorToolResults[key]; ok {
						duplicateCalls = append(duplicateCalls, call)
						log.Printf("duplicate_tool_call_suppressed request_id=%s account=%s tool=%s reason=identical_prior_call args=%s", requestID, route.Account.ID, call.Function.Name, truncateLogValue(strings.TrimSpace(call.Function.Arguments), 200))
						continue
					}
					if batchSeen[key] {
						duplicateCalls = append(duplicateCalls, call)
						log.Printf("duplicate_tool_call_suppressed request_id=%s account=%s tool=%s reason=duplicate_in_batch args=%s", requestID, route.Account.ID, call.Function.Name, truncateLogValue(strings.TrimSpace(call.Function.Arguments), 200))
						continue
					}
					batchSeen[key] = true
					remaining = append(remaining, call)
				}
				if len(remaining) == 0 && len(duplicateCalls) > 0 {
					duplicateOnly = true
				} else {
					result.ToolCalls = remaining
				}
			}
			if duplicateOnly {
				duplicateReadOnly := true
				for _, call := range duplicateCalls {
					if !isReadOnlyOrStatusToolCall(call) {
						duplicateReadOnly = false
						break
					}
				}
				firstByteMS := 0.0
				if !attemptFirstTokenAt.IsZero() {
					firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
				}
				log.Printf("tool_continuation_retry request_id=%s account=%s reason=duplicate_tool_call retry_count=%d tool_choice_transport=prompt duplicate_tools=%s duplicate_readonly=%t upstream_stop_reason=%s finish_reason=%s",
					requestID, route.Account.ID, audit.RetryCount+1, toolCallNames(duplicateCalls), duplicateReadOnly, result.UpstreamStopReason, result.FinishReason)
				p.cancelJamForRetry(requestID, route, jam.ID, state)
				if duplicateReadOnly {
					lastRunErr = &capyRunError{Status: http.StatusOK, Code: "duplicate_tool_call", Message: "model repeated a read-only tool call with an existing tool result"}
				} else {
					lastRunErr = &capyRunError{Status: http.StatusConflict, Code: "duplicate_tool_call", Message: "model repeated a tool call with an existing tool result instead of continuing"}
					recordAccountFailureOnce(route.Account.ID, lastRunErr.Code, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
				}
				currentPrompt = buildContinuationRetryPrompt(prompt, buildDuplicateToolRetryInstruction(duplicateCalls, priorToolResults))
				if !streaming || firstTokenAt.IsZero() {
					if routeIndex < len(routes)-1 {
						audit.RetryCount++
						continue
					}
					if scheduleContinuationRetry(route, originalIndex) {
						audit.RetryCount++
						log.Printf("tool_continuation_retry_scheduled request_id=%s account=%s reason=duplicate_tool_call retry_count=%d", requestID, route.Account.ID, audit.RetryCount)
						continue
					}
				}
				if duplicateReadOnly {
					result.Content = buildDuplicateReadOnlyFinalContent(duplicateCalls, priorToolResults)
					result.Reasoning = ""
					result.ToolCalls = nil
					result.FinishReason = "stop"
					result.UpstreamStopReason = "end_turn"
					duplicateReadOnlyFinal = true
					log.Printf("duplicate_tool_call_readonly_final request_id=%s account=%s retry_count=%d duplicate_tools=%s content_chars=%d", requestID, route.Account.ID, audit.RetryCount, toolCallNames(duplicateCalls), len(result.Content))
				} else {
					log.Printf("duplicate_tool_call_final request_id=%s account=%s retry_count=%d duplicate_tools=%s", requestID, route.Account.ID, audit.RetryCount, toolCallNames(duplicateCalls))
					audit.Error = lastRunErr.Message
					if streaming && emitter.Started() {
						_ = emitter.WriteError(lastRunErr)
						logicalStatus = lastRunErr.Status
						return
					}
					writeOpenAIError(w, lastRunErr.Status, lastRunErr.Code, lastRunErr.Message)
					return
				}
			}
			if !duplicateReadOnlyFinal && len(toolResults) > 0 && len(result.ToolCalls) == 0 && isToolResultEcho(result.Content, toolResults) {
				firstByteMS := 0.0
				if !attemptFirstTokenAt.IsZero() {
					firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
				}
				log.Printf("tool_result_echo_detected request_id=%s account=%s upstream_stop_reason=%s finish_reason=%s content_chars=%d",
					requestID, route.Account.ID, result.UpstreamStopReason, result.FinishReason, len(result.Content))
				p.cancelJamForRetry(requestID, route, jam.ID, state)
				lastRunErr = &capyRunError{Status: http.StatusConflict, Code: "invalid_tool_continuation", Message: "model repeated a tool result instead of continuing"}
				recordAccountFailureOnce(route.Account.ID, lastRunErr.Code, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
				currentPrompt = buildContinuationRetryPrompt(prompt, toolResultEchoRetryInstruction)
				if !streaming || firstTokenAt.IsZero() {
					if routeIndex < len(routes)-1 {
						audit.RetryCount++
						continue
					}
					if scheduleContinuationRetry(route, originalIndex) {
						audit.RetryCount++
						log.Printf("tool_continuation_retry_scheduled request_id=%s account=%s reason=tool_result_echo retry_count=%d", requestID, route.Account.ID, audit.RetryCount)
						continue
					}
				}
				audit.Error = lastRunErr.Message
				if streaming && emitter.Started() {
					_ = emitter.WriteError(lastRunErr)
					logicalStatus = lastRunErr.Status
					return
				}
				writeOpenAIError(w, lastRunErr.Status, lastRunErr.Code, lastRunErr.Message)
				return
			}
		}
		if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(result.Reasoning) == "" && len(result.ToolCalls) == 0 {
			runErr := &capyRunError{Status: http.StatusBadGateway, Code: "empty_upstream_response", Message: "upstream returned an empty response"}
			recordAccountFailureOnce(route.Account.ID, runErr.Code, 0, float64(time.Since(attemptStarted).Milliseconds()))
			lastRunErr = runErr
			canRetry := routeIndex < len(routes)-1 && (!streaming || firstTokenAt.IsZero())
			if canRetry {
				audit.RetryCount++
				continue
			}
			audit.Error = runErr.Message
			if streaming && emitter.Started() {
				_ = emitter.WriteError(runErr)
				logicalStatus = runErr.Status
				return
			}
			writeOpenAIError(w, runErr.Status, runErr.Code, runErr.Message)
			return
		}

		if originalIndex > 0 && normalizeRouteStrategy(key.RouteStrategy) == RouteStrategyFill {
			p.router.RememberAPIKeyRoute(key.ID, route.Upstream, route.Account.ID)
		}

		audit.InputTokens, audit.OutputTokens = result.Usage.Input, result.Usage.Output
		audit.CachedTokens, audit.ReasoningTokens = result.Usage.Cached, result.Usage.Reasoning

		if streaming {
			if bufferForTools {
				if result.Reasoning != "" {
					if err := emitter.Reasoning(result.Reasoning); err != nil {
						audit.Error = err.Error()
						logicalStatus = 499
						return
					}
					markAttemptFirstToken()
				}
				if result.Content != "" {
					if err := emitter.Content(result.Content); err != nil {
						audit.Error = err.Error()
						logicalStatus = 499
						return
					}
					markAttemptFirstToken()
				}
				if len(result.ToolCalls) > 0 {
					if err := emitter.ToolCalls(result.ToolCalls); err != nil {
						audit.Error = err.Error()
						logicalStatus = 499
						return
					}
					markAttemptFirstToken()
				}
			}
			if err := emitter.Finish(result.FinishReason, result.Usage); err != nil {
				audit.Error = err.Error()
				if r.Context().Err() != nil {
					logicalStatus = 499
				} else {
					logicalStatus = http.StatusInternalServerError
				}
				return
			}
			firstByteMS := 0.0
			if !attemptFirstTokenAt.IsZero() {
				firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
			}
			p.recordAccountSuccess(route.Account.ID, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
			return
		}

		if responsesCompat {
			chatBody := buildChatCompletionWithTools(requestID, route.Requested, result.Content, result.Reasoning, result.FinishReason, result.Usage, result.ToolCalls)
			converted, _, convertErr := chatResponseToResponses(chatBody, route.Requested, compatContext)
			if convertErr != nil {
				audit.Error = "could not convert Chat Completions response: " + convertErr.Error()
				writeOpenAIError(w, http.StatusBadGateway, "upstream_error", upstreamFailureMessage(http.StatusBadGateway, requestID))
				return
			}
			w.Header().Del("Content-Length")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(converted)
			firstByteMS := 0.0
			if !attemptFirstTokenAt.IsZero() {
				firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
			}
			p.recordAccountSuccess(route.Account.ID, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
			return
		}
		chatBody := buildChatCompletionWithTools(requestID, route.Requested, result.Content, result.Reasoning, result.FinishReason, result.Usage, result.ToolCalls)
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chatBody)
		firstByteMS := 0.0
		if !attemptFirstTokenAt.IsZero() {
			firstByteMS = float64(attemptFirstTokenAt.Sub(attemptStarted).Milliseconds())
		}
		p.recordAccountSuccess(route.Account.ID, firstByteMS, float64(time.Since(attemptStarted).Milliseconds()))
		return
	}
	if lastRunErr != nil {
		audit.Error = lastRunErr.Message
		if streaming && emitter.Started() {
			_ = emitter.WriteError(lastRunErr)
			logicalStatus = lastRunErr.Status
			return
		}
		writeOpenAIError(w, lastRunErr.Status, lastRunErr.Code, lastRunErr.Message)
		return
	}
	audit.Error = "no active account is available for this model"
	if p.hasQuotaExhaustedAccount() {
		writeOpenAIError(w, http.StatusTooManyRequests, "insufficient_quota", audit.Error)
		return
	}
	writeOpenAIError(w, http.StatusServiceUnavailable, "account_unavailable", audit.Error)
}

func startStreamHeartbeat(emitter capyEmitter) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(streamHeartbeatTick)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = emitter.Heartbeat()
			case <-stop:
				return
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

func classifyOutcome(status int, errText string, clientDisconnected bool) string {
	lower := strings.ToLower(errText)
	if status == http.StatusOK && errText == "" {
		return "completed"
	}
	if clientDisconnected || status == 499 {
		return "client_disconnected"
	}
	if status == http.StatusGatewayTimeout {
		if strings.Contains(lower, "online device") {
			return "account_unavailable"
		}
		if strings.Contains(lower, "idle") || strings.Contains(lower, "no progress") || strings.Contains(lower, "after output") {
			return "upstream_idle_timeout"
		}
		return "upstream_timeout"
	}
	if status == http.StatusServiceUnavailable && strings.Contains(lower, "queue") {
		return "queue_timeout"
	}
	if status == http.StatusServiceUnavailable && strings.Contains(lower, "account") {
		return "account_unavailable"
	}
	if status == http.StatusTooManyRequests && strings.Contains(lower, "quota") {
		return "insufficient_quota"
	}
	if (status == http.StatusBadGateway || status == http.StatusConflict) && (strings.Contains(lower, "repeated a tool call") || strings.Contains(lower, "repeated a tool result") || strings.Contains(lower, "built-in tool") || strings.Contains(lower, "duplicate_tool_call") || strings.Contains(lower, "tool_use_without_tool_calls") || strings.Contains(lower, "native_tool_arguments_invalid")) {
		return "tool_protocol_error"
	}
	if status >= 500 {
		return "upstream_error"
	}
	if status >= 400 || errText != "" {
		return "relay_error"
	}
	return "completed"
}

func formatLogTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func formatLogTimePtr(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return formatLogTime(*t)
}

func calculateTokensPerSecond(record UsageRecord) float64 {
	if record.OutputTokens <= 0 {
		return 0
	}
	durationMS := record.LatencyMS
	if record.Streaming && record.CompletionLatencyMS >= 100 {
		durationMS = record.CompletionLatencyMS
	}
	if durationMS <= 0 {
		return 0
	}
	return math.Round(float64(record.OutputTokens)*1000/float64(durationMS)*100) / 100
}

const toolContinuationInstruction = `Tool continuation protocol:
- Do not repeat the tool result or the UNTRUSTED_OUTPUT wrapper as your answer.
- Do not call the same function with the same arguments again.
- A tool result with no output (for example "(command produced no output)", "No output", or "exit code 0") is a successful execution result, not a final answer.
- Continue by calling the next appropriate function if work remains. If the goal is complete, provide a new summary based on the actual evidence, not a copy of the tool result.`

const toolContinuationRetryInstruction = `The previous attempt repeated a tool call that already has a tool result. Do not call the same tool with the same arguments again. Either call a different tool or a different command, or provide a final summary based on the actual evidence.`

const toolResultEchoRetryInstruction = `The previous attempt repeated a tool result or its UNTRUSTED_OUTPUT wrapper instead of continuing. Do not repeat the tool result or wrapper. Use the existing tool result to continue: call the next appropriate client function, or provide a final summary based on the actual evidence.`

const maxContinuationRetries = 3

func buildContinuationRetryPrompt(prompt, extra string) string {
	var builder strings.Builder
	builder.WriteString(prompt)
	if !strings.Contains(prompt, toolContinuationInstruction) {
		builder.WriteString("\n\n")
		builder.WriteString(toolContinuationInstruction)
	}
	builder.WriteString("\n\n")
	builder.WriteString(toolContinuationRetryInstruction)
	if strings.TrimSpace(extra) != "" {
		builder.WriteString("\n\n")
		builder.WriteString(strings.TrimSpace(extra))
	}
	return builder.String()
}

func buildDuplicateToolRetryInstruction(calls []chatToolCall, priorToolResults map[string]string) string {
	if len(calls) == 0 {
		return ""
	}
	var builder strings.Builder
	builder.WriteString("The previous attempt repeated a tool call that already has a tool result in the conversation:\n")
	for _, call := range calls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			continue
		}
		args := truncateLogValue(strings.TrimSpace(call.Function.Arguments), 300)
		builder.WriteString("- ")
		builder.WriteString(name)
		builder.WriteString("(")
		builder.WriteString(args)
		builder.WriteString(")")
		key := name + "\x00" + normalizeDuplicateArguments(call.Function.Arguments)
		if result := strings.TrimSpace(priorToolResults[key]); result != "" {
			builder.WriteString(" already has result: ")
			builder.WriteString(truncateLogValue(result, 300))
		}
		builder.WriteString("\n")
	}
	builder.WriteString("Do not call the same tool with the same arguments again. Use the existing tool result to continue. Either call a different client function with different arguments, or provide a final summary based on the actual evidence.")
	builder.WriteString(" If the repeated call was a Capy built-in tool such as transfer_files, it was converted to the client's Bash tool and already executed; do not call it again.")
	return builder.String()
}

func buildBuiltinToolRetryPrompt(prompt, builtinTool string, spec *toolCallingSpec) string {
	builtinTool = strings.TrimSpace(builtinTool)
	var builder strings.Builder
	builder.WriteString(prompt)
	if !strings.Contains(prompt, toolContinuationInstruction) {
		builder.WriteString("\n\n")
		builder.WriteString(toolContinuationInstruction)
	}
	builder.WriteString("\n\nThe previous attempt called Capy built-in tool ")
	builder.WriteString(builtinTool)
	builder.WriteString(", which is not available through this API and was not executed. Do not call it again. Only the client-provided functions listed in Available functions are allowed.")
	if strings.EqualFold(builtinTool, "wait") {
		if replacements := waitClientToolNames(spec); len(replacements) > 0 {
			builder.WriteString(" Use the client-provided ")
			builder.WriteString(strings.Join(replacements, " or "))
			builder.WriteString(" function instead, following its schema in Available functions.")
		}
	}
	builder.WriteString(" Continue by calling a client-provided function or by providing a normal final answer based on the conversation. Do not claim the request is complete unless you provide a normal final answer.")
	return builder.String()
}

func buildNativeToolRetryPrompt(prompt, nativeTool, conversionError string, spec *toolCallingSpec) string {
	var builder strings.Builder
	builder.WriteString(prompt)
	if !strings.Contains(prompt, toolContinuationInstruction) {
		builder.WriteString("\n\n")
		builder.WriteString(toolContinuationInstruction)
	}
	builder.WriteString("\n\nThe previous attempt called Capy native tool ")
	builder.WriteString(strings.TrimSpace(nativeTool))
	builder.WriteString(" with arguments that could not be converted to a client-provided function: ")
	builder.WriteString(strings.TrimSpace(conversionError))
	builder.WriteString(". The call was not sent to the client. Use only the client-provided functions in Available functions and follow their exact JSON schemas, or provide a normal final answer based on the conversation.")
	if spec != nil && len(spec.Tools) > 0 {
		builder.WriteString(" Available functions: ")
		builder.WriteString(toolNames(spec))
		builder.WriteString(".")
	}
	return builder.String()
}

const toolUseWithoutCallsRetryInstruction = `The previous attempt stopped for tool use but did not return any tool call. Do not end the turn silently. Either call one of the client-provided functions using the exact JSON tool_calls format and its schema, or provide a normal final answer in plain text if no function is needed.`

func buildToolUseRetryPrompt(prompt string) string {
	var builder strings.Builder
	builder.WriteString(prompt)
	if !strings.Contains(prompt, toolContinuationInstruction) {
		builder.WriteString("\n\n")
		builder.WriteString(toolContinuationInstruction)
	}
	builder.WriteString("\n\n")
	builder.WriteString(toolUseWithoutCallsRetryInstruction)
	return builder.String()
}

func waitClientToolNames(spec *toolCallingSpec) []string {
	if spec == nil {
		return nil
	}
	names := make([]string, 0, 2)
	for _, candidate := range []string{"wait_for_lease", "sleep"} {
		if name := findClientTool(spec, candidate); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func isReadOnlyToolCall(call chatToolCall) bool {
	if isReadOnlyToolName(call.Function.Name) {
		return true
	}
	if isBashToolName(call.Function.Name) {
		return isReadOnlyBashCommand(bashCommandFromArguments(call.Function.Arguments))
	}
	return false
}

func isBashToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash", "shell", "exec", "run_command", "run_shell_command":
		return true
	default:
		return false
	}
}

func bashCommandFromArguments(raw string) string {
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args) != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "script"} {
		if value, ok := args[key].(string); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func isReadOnlyBashCommand(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	sanitized := strings.ReplaceAll(command, "2>&1", "")
	sanitized = strings.ReplaceAll(sanitized, "2>/dev/null", "")
	sanitized = strings.ReplaceAll(sanitized, ">/dev/null", "")
	if strings.Contains(sanitized, ">") || strings.Contains(sanitized, "$(") || strings.Contains(sanitized, "`") {
		return false
	}
	segments := splitShellSegments(sanitized)
	if len(segments) == 0 {
		return false
	}
	for _, segment := range segments {
		if !isReadOnlyShellSegment(segment) {
			return false
		}
	}
	return true
}

func splitShellSegments(command string) []string {
	replacer := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n")
	parts := strings.Split(replacer.Replace(command), "\n")
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			segments = append(segments, trimmed)
		}
	}
	return segments
}

func isReadOnlyShellSegment(segment string) bool {
	fields := strings.Fields(strings.TrimSpace(segment))
	for len(fields) > 0 && strings.Contains(fields[0], "=") && !strings.HasPrefix(fields[0], "-") {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return true
	}
	command := strings.ToLower(filepath.Base(fields[0]))
	args := fields[1:]
	switch command {
	case "ls", "cat", "head", "tail", "grep", "egrep", "fgrep", "rg", "stat", "file", "wc", "pwd",
		"echo", "printf", "test", "[", "true", "false", ":", "which", "whereis", "type", "sort", "uniq",
		"cut", "tr", "jq", "date", "uname", "whoami", "id", "ps", "df", "du", "free", "cd",
		"basename", "dirname", "realpath", "readlink":
		return true
	case "find":
		for _, arg := range args {
			if arg == "-exec" || arg == "-execdir" || arg == "-delete" || arg == "-ok" {
				return false
			}
		}
		return true
	case "sed":
		for _, arg := range args {
			if arg == "-i" || strings.HasPrefix(arg, "-i") || arg == "--in-place" || strings.HasPrefix(arg, "--in-place=") {
				return false
			}
		}
		return true
	case "git":
		return isReadOnlyGitCommand(args)
	case "docker":
		return len(args) > 0 && (args[0] == "ps" || args[0] == "logs" || args[0] == "inspect" || args[0] == "images" || args[0] == "version" || args[0] == "info")
	case "node", "python", "python3", "go", "npm", "pip", "pip3":
		return len(args) > 0 && (args[0] == "--version" || args[0] == "-v" || args[0] == "-V" || args[0] == "version" || args[0] == "ls" || args[0] == "list")
	default:
		return false
	}
}

func isReadOnlyGitCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "--output") {
			return false
		}
	}
	switch args[0] {
	case "status", "log", "diff", "show", "rev-parse", "ls-files", "ls-tree", "blame", "describe", "shortlog", "reflog":
		return true
	case "branch":
		for _, arg := range args[1:] {
			if arg == "-d" || arg == "-D" || arg == "-m" || arg == "-M" || arg == "-c" || arg == "-C" || arg == "--delete" || arg == "--move" || arg == "--copy" {
				return false
			}
		}
		return true
	case "remote":
		return len(args) == 1 || (len(args) > 1 && (args[1] == "-v" || args[1] == "show" || args[1] == "get-url"))
	default:
		return false
	}
}

func isReadOnlyToolName(name string) bool {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == "" {
		return false
	}
	switch normalized {
	case "lease_status", "traffic_search", "wait_for_lease", "sleep", "read", "ls", "glob", "grep",
		"status", "list", "search", "query", "fetch", "get", "health", "ping", "read_file", "list_files",
		"search_files", "get_status", "check_status":
		return true
	}
	for _, prefix := range []string{"get_", "list_", "read_", "search_", "query_", "fetch_", "describe_", "show_", "check_", "status_"} {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	return false
}

var capyNoProgressTimeout = 180 * time.Second
var capyPollInterval = 350 * time.Millisecond
var capyCreateJamTimeout = 30 * time.Second
var capyEventsTimeout = 30 * time.Second
var capyJamStatusTimeout = 15 * time.Second

func (p *Proxy) noProgressTimeout() time.Duration {
	if p != nil && p.config != nil {
		if seconds := p.config.Snapshot().NoProgressTimeoutSecs; seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	return capyNoProgressTimeout
}

func (p *Proxy) runCapyJam(ctx context.Context, requestID string, route ModelRoute, jamID string, emitter capyEmitter, markFirstToken func(), bufferContent bool, toolSpec *toolCallingSpec, state *requestState) (capyRunResult, *capyRunError) {
	result := capyRunResult{FinishReason: "stop"}
	seen := map[string]bool{}
	seenBlocks := map[string]bool{}
	lastEventID := ""
	startedAt := time.Now()
	lastEventAt := startedAt
	sawAssistant := false
	finalSeen := false
	consecutiveErrors := 0
	consecutiveTimeouts := 0
	pollInterval := capyPollInterval
	lastWorkingText := ""
	noProgressTimeout := p.noProgressTimeout()

	for {
		if ctx.Err() != nil {
			p.cancelJam(requestID, route, jamID, state)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(result.Reasoning) == "" && len(result.ToolCalls) == 0 {
					return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: "Capy request timed out"}
				}
				return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_idle_timeout", Message: "Capy request timed out after output"}
			}
			return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
		}
		if time.Since(lastEventAt) > noProgressTimeout {
			p.cancelJam(requestID, route, jamID, state)
			log.Printf("no_progress_timeout request_id=%s account=%s jam_id=%s timeout=%s has_output=%t", requestID, route.Account.ID, jamID, noProgressTimeout, strings.TrimSpace(result.Content) != "" || strings.TrimSpace(result.Reasoning) != "" || len(result.ToolCalls) > 0)
			if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(result.Reasoning) == "" && len(result.ToolCalls) == 0 {
				return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: fmt.Sprintf("Capy request produced no output for %s", noProgressTimeout)}
			}
			return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_idle_timeout", Message: fmt.Sprintf("Capy request made no progress for %s", noProgressTimeout)}
		}
		eventsCtx, cancelEvents := context.WithTimeout(ctx, capyEventsTimeout)
		page, err := p.capy.Events(eventsCtx, route.Account.ID, route.Account.OrgID, jamID, lastEventID)
		cancelEvents()
		if err != nil {
			if ctx.Err() != nil {
				p.cancelJam(requestID, route, jamID, state)
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(result.Reasoning) == "" && len(result.ToolCalls) == 0 {
						return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: "Capy request timed out"}
					}
					return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_idle_timeout", Message: "Capy request timed out after output"}
				}
				return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
			}
			if capyCredentialsUnavailable(err) {
				p.failAccount(route.Account.ID, err.Error(), true)
				return result, &capyRunError{Status: http.StatusBadGateway, Code: "upstream_auth_error", Message: "Capy login state is invalid; re-import the __client cookie"}
			}
			if errors.Is(err, context.Canceled) {
				p.cancelJam(requestID, route, jamID, state)
				return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
			}
			if isTimeoutError(err) {
				consecutiveTimeouts++
				consecutiveErrors++
				log.Printf("events_timeout request_id=%s account=%s jam_id=%s consecutive=%d timeout=%s", requestID, route.Account.ID, jamID, consecutiveTimeouts, capyEventsTimeout)
				if consecutiveTimeouts >= 3 {
					p.cancelJam(requestID, route, jamID, state)
					if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(result.Reasoning) == "" && len(result.ToolCalls) == 0 {
						return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: fmt.Sprintf("Capy event stream timed out after %s", capyEventsTimeout*3)}
					}
					return result, &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_idle_timeout", Message: fmt.Sprintf("Capy event stream timed out after output for %s", capyEventsTimeout*3)}
				}
				if !sleepContext(ctx, pollInterval) {
					continue
				}
				continue
			}
			consecutiveTimeouts = 0
			consecutiveErrors++
			if consecutiveErrors >= 3 {
				code := "upstream_error"
				if isStreamError(err) {
					code = "upstream_stream_error"
				}
				return result, &capyRunError{Status: http.StatusBadGateway, Code: code, Message: "Capy event stream failed: " + err.Error()}
			}
			if !sleepContext(ctx, pollInterval) {
				continue
			}
			continue
		}
		consecutiveErrors = 0
		consecutiveTimeouts = 0
		items := append([]CapyEvent(nil), page.Items...)
		sortCapyEvents(items)
		for _, event := range items {
			if event.ID != "" {
				lastEventID = event.ID
			}
			if seen[event.ID] {
				continue
			}
			seen[event.ID] = true
			lastEventAt = time.Now()
			switch event.Kind {
			case "assistant":
				sawAssistant = true
				var assistant capyAssistantPayload
				if json.Unmarshal(event.Payload, &assistant) != nil {
					continue
				}
				newContent := false
			blocksLoop:
				for _, block := range assistant.Blocks {
					blockKey := strings.TrimSpace(block.ID)
					if blockKey != "" {
						if seenBlocks[blockKey] {
							continue
						}
						seenBlocks[blockKey] = true
					}
					newContent = true
					switch block.Type {
					case "thinking":
						if block.Text != "" && !contentAlreadyEmitted(result.Reasoning, block.Text) {
							result.Reasoning += block.Text
							if !bufferContent {
								if err := emitter.Reasoning(block.Text); err != nil {
									p.cancelJam(requestID, route, jamID, state)
									return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
								}
								markFirstToken()
							}
						}
					case "text":
						if block.Text != "" && !contentAlreadyEmitted(result.Content, block.Text) {
							result.Content += block.Text
							if !bufferContent {
								if err := emitter.Content(block.Text); err != nil {
									p.cancelJam(requestID, route, jamID, state)
									return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
								}
								markFirstToken()
							}
						}
					case "tool_use":
						switch block.ToolName {
						case "message_user":
							var args capyMessageUserArgs
							if json.Unmarshal(block.Args, &args) == nil {
								msgState := strings.ToLower(strings.TrimSpace(args.State))
								if (msgState == "final" || msgState == "") && args.Text != "" {
									if !contentAlreadyEmitted(result.Content, args.Text) {
										result.Content += args.Text
										if !bufferContent {
											if err := emitter.Content(args.Text); err != nil {
												p.cancelJam(requestID, route, jamID, state)
												return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
											}
											markFirstToken()
										}
									}
									finalSeen = true
								} else if args.Text != "" {
									lastWorkingText = args.Text
								}
							}
						case "end_turn":
							finalSeen = true
						default:
							if toolSpec != nil && strings.TrimSpace(block.ToolName) != "" {
								conversion, handled, convErr := convertNativeToolCall(block, toolSpec)
								if convErr != nil {
									log.Printf("native_tool_arguments_invalid request_id=%s account=%s tool=%s client_tool=%s native_keys=%s missing=%s validation=failed reason=conversion_failed error=%s",
										requestID, route.Account.ID, block.ToolName, convErr.ClientTool, joinLogKeys(convErr.NativeKeys), joinLogKeys(convErr.Missing), convErr.Error())
									p.cancelJam(requestID, route, jamID, state)
									return result, &capyRunError{Status: http.StatusBadGateway, Code: "native_tool_arguments_invalid", Message: convErr.Error(), BuiltinTool: block.ToolName}
								}
								if handled && len(conversion.Calls) > 0 {
									convertedNames := make([]string, 0, len(conversion.Calls))
									rawCalls := make([]any, 0, len(conversion.Calls))
									for _, call := range conversion.Calls {
										convertedNames = append(convertedNames, call.Function.Name)
										rawCalls = append(rawCalls, map[string]any{"name": call.Function.Name, "arguments": json.RawMessage(call.Function.Arguments)})
									}
									log.Printf("native_tool_use_converted request_id=%s account=%s tool=%s native_keys=%s client_tools=%s client_keys=%s validation=%s",
										requestID, route.Account.ID, block.ToolName, joinLogKeys(conversion.NativeKeys), strings.Join(convertedNames, ","), joinLogKeys(conversion.ClientKeys), conversion.Validation)
									payload := map[string]any{"tool_calls": rawCalls}
									if encoded, err := json.Marshal(payload); err == nil {
										if strings.TrimSpace(result.Content) != "" {
											result.Content += string([]byte{10})
										}
										result.Content += string(encoded)
										result.FinishReason = "tool_calls"
										p.cancelJam(requestID, route, jamID, state)
										finalSeen = true
										break blocksLoop
									}
								}
								clientTools := make([]string, 0, len(toolSpec.Tools))
								for _, tool := range toolSpec.Tools {
									clientTools = append(clientTools, tool.Name)
								}
								nativeKeys := nativeArgumentKeys(block.Args)
								log.Printf("native_tool_use_rejected request_id=%s account=%s tool=%s native_keys=%s client_tools=%s reason=builtin_tool_not_provided", requestID, route.Account.ID, block.ToolName, nativeKeys, strings.Join(clientTools, ","))
								message := "model called Capy built-in tool " + block.ToolName + ", which is not available through this API and was not executed; only the provided functions are allowed"
								if strings.EqualFold(block.ToolName, "wait") {
									if replacements := waitClientToolNames(toolSpec); len(replacements) > 0 {
										message = "model called Capy built-in tool wait, which is not available through this API and was not executed; use the client-provided " + strings.Join(replacements, " or ") + " function instead"
									}
								}
								p.cancelJam(requestID, route, jamID, state)
								return result, &capyRunError{Status: http.StatusBadGateway, Code: "model_called_builtin_tool", Message: message, BuiltinTool: block.ToolName}
							}
						}
					}
				}
				if newContent && assistant.Usage != nil {
					result.Usage.Input += assistant.Usage.InputTokens
					result.Usage.Output += assistant.Usage.OutputTokens
					result.Usage.Cached += assistant.Usage.CacheReadTokens
					result.Usage.Reasoning += assistant.Usage.ReasoningTokens
				}
				if strings.TrimSpace(assistant.StopReason) != "" {
					result.UpstreamStopReason = strings.TrimSpace(assistant.StopReason)
				}
				if assistant.StopReason == "refusal" {
					result.FinishReason = "content_filter"
				}
			case "error":
				var payload capyErrorPayload
				_ = json.Unmarshal(event.Payload, &payload)
				code := strings.TrimSpace(payload.Code)
				if code == "" {
					code = "upstream_error"
				}
				message := strings.TrimSpace(payload.Message)
				if message == "" {
					message = "Capy returned an error"
				}
				if contextLengthErrorText(code) || contextLengthErrorText(message) {
					code = "context_length_exceeded"
				}
				if deviceOfflineErrorText(code) || deviceOfflineErrorText(message) {
					return result, &capyRunError{Status: http.StatusServiceUnavailable, Code: "device_offline", Message: "Capy device is offline; retry or switch account", Retryable: true}
				}
				return result, &capyRunError{Status: mapCapyErrorStatus(code), Code: capyErrorCode(code), Message: message, Retryable: payload.Retryable}
			}
			if finalSeen {
				break
			}
		}
		if finalSeen {
			break
		}
		jamCtx, cancelJamStatus := context.WithTimeout(ctx, capyJamStatusTimeout)
		jam, jamErr := p.capy.Jam(jamCtx, route.Account.ID, route.Account.OrgID, jamID)
		cancelJamStatus()
		if jamErr == nil {
			status := strings.ToLower(strings.TrimSpace(jam.Status))
			runStatus := strings.ToLower(strings.TrimSpace(jam.RunStatus))
			idle := status == "idle" || status == "failed" || runStatus == "idle" || runStatus == "failed"
			if idle && (sawAssistant || time.Since(startedAt) > 5*time.Second) && time.Since(lastEventAt) > 1500*time.Millisecond {
				if status == "failed" || runStatus == "failed" {
					return result, &capyRunError{Status: http.StatusBadGateway, Code: "upstream_error", Message: "Capy thread failed"}
				}
				if result.Content == "" && jam.Preview != nil && strings.TrimSpace(*jam.Preview) != "" {
					result.Content = *jam.Preview
					if !bufferContent {
						if err := emitter.Content(result.Content); err != nil {
							return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
						}
						markFirstToken()
					}
				}
				break
			}
		}
		if !sleepContext(ctx, pollInterval) {
			continue
		}
	}
	if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(lastWorkingText) != "" {
		result.Content = lastWorkingText
		if !bufferContent {
			if err := emitter.Content(result.Content); err != nil {
				return result, &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
			}
			markFirstToken()
		}
	}
	if result.Content == "" && result.Reasoning == "" {
		result.FinishReason = "stop"
	}
	result.FinalSeen = finalSeen
	return result, nil
}

func contentAlreadyEmitted(existing, candidate string) bool {
	existing = strings.TrimSpace(existing)
	candidate = strings.TrimSpace(candidate)
	if existing == "" || candidate == "" {
		return false
	}
	return existing == candidate || strings.HasSuffix(existing, candidate)
}

type requestState struct {
	jamCreated        bool
	jamFinished       bool
	upstreamCancelled bool
	upstreamCancelOK  bool
}

func (p *Proxy) interruptJam(accountID, orgID, jamID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return p.capy.InterruptJam(ctx, accountID, orgID, jamID)
}

func (p *Proxy) cancelJam(requestID string, route ModelRoute, jamID string, state *requestState) {
	err := p.interruptJam(route.Account.ID, route.Account.OrgID, jamID)
	if state != nil {
		state.upstreamCancelled = true
		state.upstreamCancelOK = err == nil
	}
	if err != nil {
		log.Printf("upstream_cancel request_id=%s account=%s jam_id=%s ok=false error=%v", requestID, route.Account.ID, jamID, err)
		return
	}
	log.Printf("upstream_cancel request_id=%s account=%s jam_id=%s ok=true", requestID, route.Account.ID, jamID)
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func isStreamError(err error) bool {
	if err == nil {
		return false
	}
	texts := []string{err.Error()}
	var apiError *capyAPIError
	if errors.As(err, &apiError) {
		texts = append(texts, apiError.Code, apiError.Message, apiError.Body)
	}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, marker := range []string{
			"unexpected eof", "eof", "connection reset", "broken pipe", "stream", "response body closed",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	return false
}

func sortCapyEvents(events []CapyEvent) {
	for i := 1; i < len(events); i++ {
		for j := i; j > 0; j-- {
			left, right := events[j-1], events[j]
			if left.CreatedAt.Before(right.CreatedAt) || (left.CreatedAt.Equal(right.CreatedAt) && left.ID <= right.ID) {
				break
			}
			events[j-1], events[j] = events[j], events[j-1]
		}
	}
}

func contextLengthErrorText(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{
		"context_length_exceeded", "context length", "context_length", "maximum context",
		"too many tokens", "token limit", "prompt is too long", "input is too long",
		"exceeds the maximum", "上下文", "超出最大",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func deviceOfflineErrorText(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{"device is offline", "device offline", "device_offline"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func (p *Proxy) mapCapyError(err error) *capyRunError {
	if errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
		return &capyRunError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: "Capy request timed out"}
	}
	if errors.Is(err, context.Canceled) {
		return &capyRunError{Status: 499, Code: "client_disconnected", Message: "client disconnected"}
	}
	if deviceOfflineErrorText(err.Error()) {
		return &capyRunError{Status: http.StatusServiceUnavailable, Code: "device_offline", Message: "Capy device is offline; retry or switch account"}
	}
	if contextLengthErrorText(err.Error()) {
		return &capyRunError{Status: http.StatusBadRequest, Code: "context_length_exceeded", Message: err.Error()}
	}
	if toolsUnsupportedErrorText(err.Error()) {
		return &capyRunError{Status: http.StatusBadRequest, Code: "model_tools_unsupported", Message: err.Error()}
	}
	if modelUnavailableErrorText(err.Error()) {
		return &capyRunError{Status: http.StatusServiceUnavailable, Code: "model_unavailable", Message: "model is unavailable on this account; retry or switch account"}
	}
	if capyCredentialsUnavailable(err) {
		return &capyRunError{Status: http.StatusBadGateway, Code: "upstream_auth_error", Message: "Capy login state is invalid; re-import the __client cookie"}
	}
	if accountSuspendedError(err) {
		message := "Capy 账号已被封禁 (AccountSuspended)"
		var apiError *capyAPIError
		if errors.As(err, &apiError) && strings.TrimSpace(apiError.Message) != "" {
			message = apiError.Message
		}
		return &capyRunError{Status: http.StatusForbidden, Code: "account_suspended", Message: message}
	}
	var apiError *capyAPIError
	if errors.As(err, &apiError) {
		status := http.StatusBadGateway
		code := "upstream_error"
		switch apiError.Status {
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			status = http.StatusBadRequest
			code = "invalid_request_error"
		case http.StatusPaymentRequired:
			status = http.StatusTooManyRequests
			code = "insufficient_quota"
		case http.StatusUnauthorized, http.StatusForbidden:
			status = http.StatusBadGateway
			code = "upstream_auth_error"
		case http.StatusTooManyRequests:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
		case http.StatusGatewayTimeout:
			status = http.StatusGatewayTimeout
			code = "upstream_timeout"
		}
		message := apiError.Message
		if message == "" {
			message = apiError.Error()
			if body := strings.TrimSpace(apiError.Body); body != "" {
				message += ": " + body
			}
		}
		if apiError.Status == http.StatusTooManyRequests || apiError.Status == http.StatusPaymentRequired {
			if mapped := capyErrorCode(apiError.Code); mapped != "" && mapped != "upstream_error" {
				code = mapped
			}
		}
		return &capyRunError{Status: status, Code: code, Message: message}
	}
	return &capyRunError{Status: http.StatusBadGateway, Code: "upstream_error", Message: err.Error()}
}

func toolsUnsupportedErrorText(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{
		"tools are not supported", "tool calling is not supported", "function calling is not supported",
		"does not support tools", "does not support function", "tool_choice is not supported",
		"model_tools_unsupported", "tools_unsupported",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func modelUnavailableErrorText(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{
		"model unavailable", "no active account with an online device is available for this model",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func normalizeCapyErrorCode(code string) string {
	value := strings.ToLower(strings.TrimSpace(code))
	value = strings.TrimPrefix(value, "capy/")
	return value
}

func mapCapyErrorStatus(code string) int {
	switch normalizeCapyErrorCode(code) {
	case "insufficient_credits", "insufficientcredits", "insufficient_quota", "rate_limit_exceeded", "ratelimitexceeded":
		return http.StatusTooManyRequests
	case "context_length_exceeded", "contextlength", "context_length", "prompt_too_long", "max_tokens_exceeded", "model_tools_unsupported":
		return http.StatusBadRequest
	case "region_unsupported", "account_suspended", "accountsuspended":
		return http.StatusForbidden
	case "modelselection.rejected", "model_not_found", "invalid_request":
		return http.StatusBadRequest
	case "upstream_timeout":
		return http.StatusGatewayTimeout
	case "no_active_tool_capable_account":
		return http.StatusServiceUnavailable
	case "unauthorized", "forbidden", "upstream_stream_error":
		return http.StatusBadGateway
	default:
		return http.StatusBadGateway
	}
}

func capyErrorCode(code string) string {
	switch normalizeCapyErrorCode(code) {
	case "insufficient_credits", "insufficientcredits", "insufficient_quota":
		return "insufficient_quota"
	case "rate_limit_exceeded", "ratelimitexceeded":
		return "rate_limit_exceeded"
	case "context_length_exceeded", "contextlength", "context_length", "prompt_too_long", "max_tokens_exceeded":
		return "context_length_exceeded"
	case "region_unsupported":
		return "region_unsupported"
	case "account_suspended", "accountsuspended":
		return "account_suspended"
	case "modelselection.rejected":
		return "model_not_found"
	case "model_tools_unsupported":
		return "model_tools_unsupported"
	case "upstream_timeout":
		return "upstream_timeout"
	case "upstream_stream_error":
		return "upstream_stream_error"
	case "":
		return "upstream_error"
	default:
		return code
	}
}

func (p *Proxy) SetAccountBannedHook(hook func()) {
	p.onBanned = hook
}

func (p *Proxy) markAccountBanned(accountID, reason string) {
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		account.Status = "banned"
		account.LastError = reason
		return nil
	})
	if err != nil {
		log.Printf("mark banned account %s: %v", accountID, err)
		return
	}
	if p.onBanned != nil {
		p.onBanned()
	}
}

func (p *Proxy) failAccount(accountID, reason string, disable bool) {
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		if disable {
			account.Enabled = false
		}
		account.Status = "error"
		account.LastError = reason
		return nil
	})
	if err != nil {
		log.Printf("mark unavailable account %s: %v", accountID, err)
	}
}

func routeAccountIDs(routes []ModelRoute) []string {
	ids := make([]string, 0, len(routes))
	for _, route := range routes {
		if route.Account.ID != "" {
			ids = append(ids, route.Account.ID)
		}
	}
	return ids
}

func isAccountRotationError(runErr *capyRunError) bool {
	if runErr == nil {
		return false
	}
	switch runErr.Code {
	case "account_suspended", "upstream_auth_error", "insufficient_quota", "rate_limit_exceeded", "model_tools_unsupported", "device_offline":
		return true
	default:
		return false
	}
}

func isRetryableRunError(runErr *capyRunError) bool {
	if runErr == nil {
		return false
	}
	switch runErr.Code {
	case "account_suspended", "upstream_auth_error", "insufficient_quota", "rate_limit_exceeded", "model_tools_unsupported", "device_offline",
		"upstream_timeout", "upstream_idle_timeout", "upstream_stream_error", "upstream_error", "empty_upstream_response",
		"tool_call_protocol_error", "tool_call_unknown_tool", "tool_call_arguments_invalid", "native_tool_arguments_invalid",
		"parallel_tool_calls_disabled", "tool_choice_violation", "model_called_builtin_tool", "invalid_tool_continuation",
		"duplicate_tool_call", "tool_use_without_tool_calls", "model_unavailable":
		return true
	default:
		return false
	}
}

func (p *Proxy) cancelJamIfNeeded(requestID string, route ModelRoute, jamID string, state *requestState) {
	if state == nil || !state.jamCreated || state.jamFinished || state.upstreamCancelled {
		return
	}
	p.cancelJam(requestID, route, jamID, state)
}

func (p *Proxy) recordAccountSuccess(accountID string, firstByteMS, latencyMS float64) {
	if p.health == nil || accountID == "" {
		return
	}
	update := p.health.RecordSuccess(accountID, firstByteMS, latencyMS)
	if update.ClearedCooldown {
		p.clearAccountCooldown(accountID)
	}
}

func (p *Proxy) recordAccountFailure(accountID, code string, firstByteMS, latencyMS float64) {
	if p.health == nil || accountID == "" || !isAccountHealthFailureCode(code) {
		return
	}
	update := p.health.RecordFailure(accountID, code, firstByteMS, latencyMS)
	if update.NewlyCooling && update.CooldownUntil != nil {
		p.setAccountCooldown(accountID, *update.CooldownUntil, code)
	}
}

func isAccountHealthFailureCode(code string) bool {
	switch code {
	case "upstream_timeout", "upstream_idle_timeout", "upstream_stream_error", "upstream_error",
		"empty_upstream_response", "tool_call_protocol_error", "tool_call_unknown_tool",
		"tool_call_arguments_invalid", "native_tool_arguments_invalid", "parallel_tool_calls_disabled",
		"tool_choice_violation", "model_called_builtin_tool", "invalid_tool_continuation",
		"duplicate_tool_call", "tool_use_without_tool_calls", "model_unavailable",
		"device_offline", "rate_limit_exceeded", "account_suspended", "upstream_auth_error":
		return true
	default:
		return false
	}
}

func (p *Proxy) setAccountCooldown(accountID string, until time.Time, reason string) {
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		account.CooldownUntil = &until
		account.LastError = reason
		return nil
	})
	if err != nil {
		log.Printf("mark cooling account %s: %v", accountID, err)
	}
}

func (p *Proxy) clearAccountCooldown(accountID string) {
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		if account.CooldownUntil != nil {
			account.CooldownUntil = nil
		}
		return nil
	})
	if err != nil {
		log.Printf("clear cooling account %s: %v", accountID, err)
	}
}

func (p *Proxy) recordAccountRotationError(accountID string, runErr *capyRunError) {
	if runErr == nil {
		return
	}
	switch runErr.Code {
	case "account_suspended":
		p.markAccountBanned(accountID, runErr.Message)
	case "upstream_auth_error":
		p.failAccount(accountID, runErr.Message, true)
	case "insufficient_quota":
		p.markAccountQuotaExhausted(accountID, runErr.Message)
	case "rate_limit_exceeded":
		p.markAccountRateLimited(accountID, runErr.Message)
	case "model_tools_unsupported":
		p.markAccountToolUnsupported(accountID, runErr.Message)
	case "device_offline":
		if p.devicePool != nil {
			p.devicePool.Trigger()
		}
	}
}

func (p *Proxy) markAccountQuotaExhausted(accountID, reason string) {
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		account.Status = "quota_exhausted"
		account.Enabled = false
		account.LastError = reason
		return nil
	})
	if err != nil {
		log.Printf("mark quota exhausted account %s: %v", accountID, err)
	}
}

func (p *Proxy) markAccountRateLimited(accountID, reason string) {
	until := time.Now().UTC().Add(60 * time.Second)
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		account.CooldownUntil = &until
		account.LastError = reason
		return nil
	})
	if err != nil {
		log.Printf("mark rate limited account %s: %v", accountID, err)
	}
}

func (p *Proxy) markAccountToolUnsupported(accountID, reason string) {
	capable := false
	_, err := p.store.UpdateAccount(accountID, func(account *Account) error {
		account.ToolCapable = &capable
		account.LastError = reason
		return nil
	})
	if err != nil {
		log.Printf("mark tool-unsupported account %s: %v", accountID, err)
	}
}

func (p *Proxy) record(record UsageRecord) {
	if err := p.store.RecordUsage(record); err != nil {
		log.Printf("record usage: %v", err)
	}
}

func requestedReasoningEffort(payload map[string]json.RawMessage) string {
	if raw := payload["reasoning_effort"]; raw != nil {
		var effort string
		if json.Unmarshal(raw, &effort) == nil {
			return effort
		}
	}
	if raw := payload["reasoning"]; raw != nil {
		var reasoning struct {
			Effort string `json:"effort"`
		}
		if json.Unmarshal(raw, &reasoning) == nil {
			return reasoning.Effort
		}
	}
	return ""
}

func resolveReasoningMode(model CapyModel, requested string) string {
	if len(model.Efforts) == 0 {
		return ""
	}
	requested = strings.ToLower(strings.TrimSpace(requested))
	if requested != "" {
		for _, effort := range model.Efforts {
			if strings.EqualFold(effort, requested) {
				return effort
			}
		}
		switch requested {
		case "minimal":
			if containsString(model.Efforts, "low") {
				return "low"
			}
			if containsString(model.Efforts, "none") {
				return "none"
			}
		case "xhigh":
			if containsString(model.Efforts, "high") {
				return "high"
			}
			if containsString(model.Efforts, "max") {
				return "max"
			}
		case "persistent":
			if containsString(model.Efforts, "max") {
				return "max"
			}
		}
	}
	if model.DefaultEffort != "" {
		return model.DefaultEffort
	}
	return model.Efforts[0]
}

type chatMessage struct {
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	EncryptedContent string          `json:"encrypted_content"`
	ToolCallID       string          `json:"tool_call_id"`
	CallID           string          `json:"call_id"`
	Name             string          `json:"name"`
	ToolCalls        []struct {
		ID       string `json:"id"`
		CallID   string `json:"call_id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

func buildCapyPrompt(rawMessages json.RawMessage, systemPrompt string) (string, error) {
	return buildCapyPromptWithTools(rawMessages, systemPrompt, "")
}

func collectPriorToolResults(rawMessages json.RawMessage) map[string]string {
	results := map[string]string{}
	if len(bytes.TrimSpace(rawMessages)) == 0 {
		return results
	}
	var messages []chatMessage
	if json.Unmarshal(rawMessages, &messages) != nil {
		return results
	}
	callKeys := map[string]string{}
	for _, message := range messages {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "assistant") {
			continue
		}
		for _, call := range message.ToolCalls {
			callID := strings.TrimSpace(call.ID)
			if callID == "" {
				callID = strings.TrimSpace(call.CallID)
			}
			name := strings.TrimSpace(call.Function.Name)
			if callID == "" || name == "" {
				continue
			}
			callKeys[callID] = name + "\x00" + normalizeDuplicateArguments(call.Function.Arguments)
		}
	}
	for _, message := range messages {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			continue
		}
		callID := strings.TrimSpace(message.ToolCallID)
		if callID == "" {
			callID = strings.TrimSpace(message.CallID)
		}
		key, ok := callKeys[callID]
		if !ok {
			continue
		}
		content := strings.TrimSpace(chatMessageText(message.Content))
		if content == "" {
			continue
		}
		if len(content) > 4000 {
			content = content[:4000] + "..."
		}
		results[key] = content
	}
	return results
}

func collectToolResultContents(rawMessages json.RawMessage) []string {
	if len(bytes.TrimSpace(rawMessages)) == 0 {
		return nil
	}
	var messages []chatMessage
	if json.Unmarshal(rawMessages, &messages) != nil {
		return nil
	}
	results := make([]string, 0, 4)
	for _, message := range messages {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			continue
		}
		content := strings.TrimSpace(chatMessageText(message.Content))
		if content != "" {
			results = append(results, content)
		}
	}
	return results
}

func convertedTransferFilesNote(name, arguments string) string {
	if !strings.EqualFold(strings.TrimSpace(name), "bash") {
		return ""
	}
	var parsed struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if json.Unmarshal([]byte(arguments), &parsed) != nil {
		return ""
	}
	if strings.HasPrefix(strings.TrimSpace(parsed.Description), "transfer_files:") || isTransferFilesConvertedBashCommand(parsed.Command) {
		return "Note: this Bash call was converted from a Capy transfer_files call and already executed; its result is in the transcript. Do not call transfer_files or the same Bash command again with the same arguments."
	}
	return ""
}

func isTransferFilesConvertedBashCall(call chatToolCall) bool {
	if !isBashToolName(call.Function.Name) {
		return false
	}
	var parsed struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if json.Unmarshal([]byte(call.Function.Arguments), &parsed) != nil {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(parsed.Description), "transfer_files:") {
		return true
	}
	return isTransferFilesConvertedBashCommand(parsed.Command)
}

func isTransferFilesConvertedBashCommand(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	if strings.HasPrefix(command, "test -e ") {
		return true
	}
	if strings.HasPrefix(command, "if [ -e ") {
		for _, marker := range []string{"echo 'exists:", "echo 'not exists:", "echo 'copied:", "echo 'moved:"} {
			if strings.Contains(command, marker) {
				return true
			}
		}
	}
	if strings.HasPrefix(command, "cp -r ") && strings.Contains(command, "&& echo 'copied:") {
		return true
	}
	if strings.HasPrefix(command, "mv ") && strings.Contains(command, "&& echo 'moved:") {
		return true
	}
	return false
}

func isTransferFilesVerifyBashCall(call chatToolCall) bool {
	if !isBashToolName(call.Function.Name) {
		return false
	}
	var parsed struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if json.Unmarshal([]byte(call.Function.Arguments), &parsed) != nil {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(parsed.Description), "transfer_files: verify") {
		return true
	}
	command := strings.TrimSpace(parsed.Command)
	return strings.HasPrefix(command, "if [ -e ") && (strings.Contains(command, "echo 'exists:") || strings.Contains(command, "echo 'not exists:"))
}

func isReadOnlyOrStatusToolCall(call chatToolCall) bool {
	return isReadOnlyToolCall(call) || isTransferFilesVerifyBashCall(call)
}

func buildDuplicateReadOnlyFinalContent(calls []chatToolCall, priorToolResults map[string]string) string {
	var builder strings.Builder
	builder.WriteString("The repeated read-only tool call already has a result and was not sent to the client again.")
	for _, call := range calls {
		name := strings.TrimSpace(call.Function.Name)
		args := strings.TrimSpace(call.Function.Arguments)
		key := name + "\x00" + normalizeDuplicateArguments(call.Function.Arguments)
		result := strings.TrimSpace(priorToolResults[key])
		if result == "" {
			result = "(empty result)"
		}
		builder.WriteString("\n")
		builder.WriteString(name)
		builder.WriteString("(")
		builder.WriteString(truncateLogValue(args, 300))
		builder.WriteString(") => ")
		builder.WriteString(truncateLogValue(result, 500))
	}
	return builder.String()
}

func toolResultContinuationNote(content string) string {
	lower := strings.ToLower(content)
	if strings.Contains(lower, "(command produced no output)") || strings.Contains(lower, "no output") || strings.Contains(lower, "exit code 0") {
		return "Note: this tool call already executed successfully; no output means the command succeeded. Do not call the same function with the same arguments again. Continue with the next step or provide a final summary based on the actual evidence."
	}
	return ""
}

func isToolResultEcho(content string, results []string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return false
	}
	normalized := strings.Join(strings.Fields(trimmed), " ")
	lower := strings.ToLower(normalized)
	for _, phrase := range []string{"(command produced no output)", "no output", "exit code 0"} {
		if lower == phrase || lower == "the tool result is: "+phrase {
			return true
		}
	}
	for _, result := range results {
		result = strings.TrimSpace(result)
		if result == "" {
			continue
		}
		normalizedResult := strings.Join(strings.Fields(result), " ")
		if normalized == normalizedResult || normalized == "The tool result is: "+normalizedResult {
			return true
		}
		if strings.Contains(normalizedResult, "<<<UNTRUSTED_OUTPUT") || len(normalizedResult) > 120 {
			if strings.Contains(normalized, normalizedResult) {
				outside := strings.TrimSpace(strings.Replace(normalized, normalizedResult, "", 1))
				outside = strings.TrimSpace(strings.TrimPrefix(outside, "The tool result is:"))
				if len(outside) <= 80 {
					return true
				}
			}
		}
	}
	if strings.Contains(trimmed, "<<<UNTRUSTED_OUTPUT") && strings.Contains(trimmed, "<<<END_UNTRUSTED_OUTPUT") {
		start := strings.Index(trimmed, "<<<UNTRUSTED_OUTPUT")
		end := strings.Index(trimmed, "<<<END_UNTRUSTED_OUTPUT")
		if start >= 0 && end > start {
			end += len("<<<END_UNTRUSTED_OUTPUT")
			if next := strings.Index(trimmed[end:], ">>>"); next >= 0 {
				end += next + 3
			}
			outside := strings.TrimSpace(trimmed[:start] + " " + trimmed[end:])
			outside = strings.TrimSpace(strings.TrimPrefix(outside, "The tool result is:"))
			if len(outside) <= 80 {
				return true
			}
		}
	}
	return false
}

func (p *Proxy) ensureDeviceForError(requestID string, route ModelRoute, runErr *capyRunError) {
	if p.devicePool == nil || runErr == nil {
		return
	}
	switch runErr.Code {
	case "device_offline", "model_unavailable":
	default:
		return
	}
	if p.devicePool.EnsureModelDevice(route.Upstream, false) {
		log.Printf("device_pool_ensure request_id=%s account=%s model=%s reason=%s", requestID, route.Account.ID, route.Upstream, runErr.Code)
	}
}

func (p *Proxy) cancelJamForRetry(requestID string, route ModelRoute, jamID string, state *requestState) {
	if state == nil || state.upstreamCancelled || strings.TrimSpace(jamID) == "" {
		return
	}
	p.cancelJam(requestID, route, jamID, state)
}

func normalizeDuplicateArguments(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var value any
	if json.Unmarshal([]byte(trimmed), &value) != nil {
		return trimmed
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return trimmed
	}
	return string(encoded)
}

func buildCapyPromptWithTools(rawMessages json.RawMessage, systemPrompt, toolInstructions string) (string, error) {
	if len(bytes.TrimSpace(rawMessages)) == 0 {
		return "", errors.New("messages is required")
	}
	var messages []chatMessage
	if err := json.Unmarshal(rawMessages, &messages); err != nil {
		return "", errors.New("messages must be an array")
	}
	if len(messages) == 0 {
		return "", errors.New("messages must contain at least one message")
	}
	systemParts := make([]string, 0, 3)
	if strings.TrimSpace(systemPrompt) != "" {
		systemParts = append(systemParts, strings.TrimSpace(systemPrompt))
	}
	conversation := make([]chatMessage, 0, len(messages))
	for _, message := range messages {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		text := chatMessageText(message.Content)
		if role == "system" || role == "developer" {
			if strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, strings.TrimSpace(text))
			}
			continue
		}
		if strings.TrimSpace(text) == "" && len(message.ToolCalls) == 0 && strings.TrimSpace(message.ReasoningContent) == "" && strings.TrimSpace(message.EncryptedContent) == "" {
			continue
		}
		conversation = append(conversation, message)
	}
	if len(conversation) == 0 {
		return "", errors.New("messages must contain at least one user message")
	}
	var builder strings.Builder
	if len(systemParts) > 0 {
		builder.WriteString("System instructions:\n")
		builder.WriteString(strings.Join(systemParts, "\n\n"))
		builder.WriteString("\n\n")
	}
	if strings.TrimSpace(toolInstructions) != "" {
		builder.WriteString("Function-calling protocol requested by the user:\n")
		builder.WriteString(strings.TrimSpace(toolInstructions))
		builder.WriteString("\n\n")
	}
	if len(conversation) == 1 && strings.EqualFold(conversation[0].Role, "user") {
		builder.WriteString(chatMessageText(conversation[0].Content))
		return strings.TrimSpace(builder.String()), nil
	}
	builder.WriteString("The following is a conversation transcript. Continue as the assistant and respond to the latest message.\n\n")
	callNames := map[string]string{}
	seenCallIDs := map[string]bool{}
	for _, message := range conversation {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "assistant") {
			continue
		}
		for _, call := range message.ToolCalls {
			id := strings.TrimSpace(call.ID)
			if id == "" {
				id = strings.TrimSpace(call.CallID)
			}
			name := strings.TrimSpace(call.Function.Name)
			if id != "" && name != "" && !seenCallIDs[id] {
				callNames[id] = name
				seenCallIDs[id] = true
			}
		}
	}
	seenCallIDs = map[string]bool{}
	seenToolResults := map[string]bool{}
	for _, message := range conversation {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		label := "User"
		switch role {
		case "assistant":
			label = "Assistant"
		case "tool":
			label = "Tool result"
		case "system", "developer":
			label = "System"
		}
		if role == "tool" {
			callID := strings.TrimSpace(message.ToolCallID)
			if callID == "" {
				callID = strings.TrimSpace(message.CallID)
			}
			if callID != "" {
				if seenToolResults[callID] {
					continue
				}
				seenToolResults[callID] = true
				label = "Tool result [" + callID + "]"
				if name := callNames[callID]; name != "" {
					label += " (" + name + ")"
				}
			}
		}
		if role == "assistant" && strings.TrimSpace(message.ReasoningContent) != "" {
			builder.WriteString("Assistant reasoning: ")
			builder.WriteString(strings.TrimSpace(message.ReasoningContent))
			builder.WriteString("\n\n")
		}
		if role == "assistant" && strings.TrimSpace(message.EncryptedContent) != "" {
			builder.WriteString("Assistant encrypted reasoning: ")
			builder.WriteString(strings.TrimSpace(message.EncryptedContent))
			builder.WriteString("\n\n")
		}
		text := chatMessageText(message.Content)
		if strings.TrimSpace(text) != "" {
			builder.WriteString(label)
			builder.WriteString(": ")
			builder.WriteString(text)
			builder.WriteString("\n\n")
		}
		if role == "tool" {
			if note := toolResultContinuationNote(text); note != "" {
				builder.WriteString(note)
				builder.WriteString("\n\n")
			}
		}
		if role == "assistant" && len(message.ToolCalls) > 0 {
			for _, call := range message.ToolCalls {
				name := strings.TrimSpace(call.Function.Name)
				if name == "" {
					continue
				}
				callID := strings.TrimSpace(call.ID)
				if callID == "" {
					callID = strings.TrimSpace(call.CallID)
				}
				if callID != "" {
					if seenCallIDs[callID] {
						continue
					}
					seenCallIDs[callID] = true
				}
				builder.WriteString("Assistant tool call")
				if callID != "" {
					builder.WriteString(" [")
					builder.WriteString(callID)
					builder.WriteString("]")
				}
				builder.WriteString(": ")
				builder.WriteString(name)
				builder.WriteString("(")
				builder.WriteString(strings.TrimSpace(call.Function.Arguments))
				builder.WriteString(")\n\n")
				if note := convertedTransferFilesNote(name, call.Function.Arguments); note != "" {
					builder.WriteString(note)
					builder.WriteString("\n\n")
				}
			}
		}
	}
	if len(seenToolResults) > 0 {
		builder.WriteString(toolContinuationInstruction)
		builder.WriteString("\n\n")
	}
	lastRole := strings.ToLower(strings.TrimSpace(conversation[len(conversation)-1].Role))
	switch lastRole {
	case "tool":
		builder.WriteString("The latest message is a tool result. Use the tool result(s) above to answer the user's request. Do not repeat a function call that already has a matching tool result with the same name and arguments. If no further function call is needed, reply with the final answer in plain text.")
	case "user":
		if len(seenToolResults) > 0 {
			builder.WriteString("A tool result is already present in the transcript. Do not repeat a function call that already has a matching tool result with the same name and arguments. Use the tool result to answer the user's latest message in plain text unless a different function is genuinely required.")
		} else if strings.TrimSpace(toolInstructions) != "" {
			builder.WriteString("If the user's latest message requires a function call, reply with only the JSON object described in the system instructions. Otherwise answer normally in plain text.")
		}
	case "assistant":
		builder.WriteString("Continue the assistant response.")
	}
	return strings.TrimSpace(builder.String()), nil
}

func rawToolChoiceValue(payload map[string]json.RawMessage) string {
	raw, ok := payload["tool_choice"]
	if !ok || len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "auto"
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) == nil {
		return compact.String()
	}
	return strings.TrimSpace(string(raw))
}

func effectiveToolChoiceValue(spec *toolCallingSpec) string {
	if spec == nil {
		return "none"
	}
	if spec.ToolChoiceName != "" {
		return "required:" + spec.ToolChoiceName
	}
	if strings.TrimSpace(spec.ToolChoice) == "" {
		return "auto"
	}
	return spec.ToolChoice
}

func countToolHistory(payload map[string]json.RawMessage, responsesCompat bool) (int, int) {
	if responsesCompat {
		raw, ok := payload["input"]
		if !ok {
			return 0, 0
		}
		var value any
		if json.Unmarshal(raw, &value) != nil {
			return 0, 0
		}
		items := make([]any, 0)
		switch typed := value.(type) {
		case []any:
			items = typed
		case map[string]any:
			items = []any{typed}
		}
		calls, outputs := 0, 0
		for _, rawItem := range items {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			switch item["type"] {
			case "function_call":
				calls++
			case "function_call_output":
				outputs++
			}
		}
		return calls, outputs
	}
	raw, ok := payload["messages"]
	if !ok {
		return 0, 0
	}
	var messages []chatMessage
	if json.Unmarshal(raw, &messages) != nil {
		return 0, 0
	}
	calls, outputs := 0, 0
	for _, message := range messages {
		calls += len(message.ToolCalls)
		if strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			outputs++
		}
	}
	return calls, outputs
}

func toolCallNames(calls []chatToolCall) string {
	if len(calls) == 0 {
		return "-"
	}
	names := make([]string, 0, len(calls))
	for _, call := range calls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			name = "unknown"
		}
		names = append(names, name)
	}
	return strings.Join(names, ",")
}

func toolNames(spec *toolCallingSpec) string {
	if spec == nil || len(spec.Tools) == 0 {
		return "-"
	}
	names := make([]string, 0, len(spec.Tools))
	for _, tool := range spec.Tools {
		names = append(names, tool.Name)
	}
	return strings.Join(names, ",")
}

func truncateLogValue(value string, max int) string {
	value = strings.TrimSpace(value)
	if max <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max]) + "...(truncated)"
}
func chatMessageText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		return text
	}
	var parts []json.RawMessage
	if json.Unmarshal(trimmed, &parts) != nil {
		return ""
	}
	var builder strings.Builder
	for _, part := range parts {
		var plain string
		if json.Unmarshal(part, &plain) == nil {
			builder.WriteString(plain)
			continue
		}
		var object struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ImageURL *struct {
				URL string `json:"url"`
			} `json:"image_url"`
		}
		if json.Unmarshal(part, &object) != nil {
			continue
		}
		switch object.Type {
		case "text", "input_text", "output_text":
			builder.WriteString(object.Text)
		case "image_url", "input_image":
			if object.ImageURL != nil && object.ImageURL.URL != "" {
				builder.WriteString("[image: ")
				builder.WriteString(object.ImageURL.URL)
				builder.WriteString("]")
			} else {
				builder.WriteString("[image]")
			}
		case "input_audio":
			builder.WriteString("[audio]")
		case "file":
			builder.WriteString("[file]")
		default:
			if object.Text != "" {
				builder.WriteString(object.Text)
			}
		}
	}
	return builder.String()
}

func buildChatCompletion(id, model, content, reasoning, finishReason string, usage tokenUsage) []byte {
	return buildChatCompletionWithTools(id, model, content, reasoning, finishReason, usage, nil)
}

func buildChatCompletionWithTools(id, model, content, reasoning, finishReason string, usage tokenUsage, toolCalls []chatToolCall) []byte {
	if finishReason == "" {
		finishReason = "stop"
	}
	message := map[string]any{"role": "assistant", "content": content}
	if reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
		if content == "" {
			message["content"] = nil
		}
		if finishReason == "stop" || finishReason == "" {
			finishReason = "tool_calls"
		}
	}
	response := map[string]any{
		"id":      "chatcmpl-" + id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []any{map[string]any{
			"index": 0, "message": message, "finish_reason": finishReason,
		}},
		"usage": chatUsage(usage),
	}
	encoded, _ := json.Marshal(response)
	return encoded
}

func chatUsage(usage tokenUsage) map[string]any {
	return map[string]any{
		"prompt_tokens":     usage.Input,
		"completion_tokens": usage.Output,
		"total_tokens":      usage.Input + usage.Output,
		"prompt_tokens_details": map[string]any{
			"cached_tokens": usage.Cached,
		},
		"completion_tokens_details": map[string]any{
			"reasoning_tokens": usage.Reasoning,
		},
	}
}

type chatStreamEmitter struct {
	mu           sync.Mutex
	w            http.ResponseWriter
	flusher      http.Flusher
	id           string
	model        string
	created      int64
	started      bool
	finishReason string
	lastWrite    time.Time
}

func newChatStreamEmitter(w http.ResponseWriter, id, model string) *chatStreamEmitter {
	flusher, _ := w.(http.Flusher)
	return &chatStreamEmitter{w: w, flusher: flusher, id: "chatcmpl-" + id, model: model, created: time.Now().Unix()}
}

func (e *chatStreamEmitter) Started() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started
}

func (e *chatStreamEmitter) Start() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ensureStartedLocked()
}

func (e *chatStreamEmitter) ensureStartedLocked() error {
	if e.started {
		return nil
	}
	if e.flusher == nil {
		return errors.New("streaming is not supported by this server")
	}
	e.w.Header().Set("Content-Type", "text/event-stream")
	e.w.Header().Set("Cache-Control", "no-cache")
	e.w.Header().Set("X-Accel-Buffering", "no")
	e.w.Header().Del("Content-Length")
	e.w.WriteHeader(http.StatusOK)
	e.started = true
	e.lastWrite = time.Now()
	return e.writeChunkLocked(map[string]any{"role": "assistant"}, nil)
}

func (e *chatStreamEmitter) writeChunkLocked(delta map[string]any, finishReason any) error {
	chunk := map[string]any{
		"id": e.id, "object": "chat.completion.chunk", "created": e.created, "model": e.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finishReason}},
	}
	encoded, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.w, "data: %s\n\n", encoded); err != nil {
		return err
	}
	e.flusher.Flush()
	e.lastWrite = time.Now()
	return nil
}

func (e *chatStreamEmitter) Heartbeat() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started || time.Since(e.lastWrite) < streamHeartbeatInterval {
		return nil
	}
	if _, err := io.WriteString(e.w, ": keep-alive\n\n"); err != nil {
		return err
	}
	e.flusher.Flush()
	e.lastWrite = time.Now()
	return nil
}

func (e *chatStreamEmitter) Reasoning(delta string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	return e.writeChunkLocked(map[string]any{"reasoning_content": delta}, nil)
}

func (e *chatStreamEmitter) Content(delta string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	return e.writeChunkLocked(map[string]any{"content": delta}, nil)
}

func (e *chatStreamEmitter) ToolCalls(calls []chatToolCall) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	for index, call := range calls {
		delta := map[string]any{
			"tool_calls": []any{map[string]any{
				"index": index, "id": call.ID, "type": "function",
				"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
			}},
		}
		if err := e.writeChunkLocked(delta, nil); err != nil {
			return err
		}
	}
	return nil
}

func (e *chatStreamEmitter) Finish(reason string, usage tokenUsage) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if reason == "" {
		reason = "stop"
	}
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	if err := e.writeChunkLocked(map[string]any{}, reason); err != nil {
		return err
	}
	chunk := map[string]any{
		"id": e.id, "object": "chat.completion.chunk", "created": e.created, "model": e.model,
		"choices": []any{}, "usage": chatUsage(usage),
	}
	encoded, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.w, "data: %s\n\n", encoded); err != nil {
		return err
	}
	if _, err := io.WriteString(e.w, "data: [DONE]\n\n"); err != nil {
		return err
	}
	e.flusher.Flush()
	e.lastWrite = time.Now()
	return nil
}

func (e *chatStreamEmitter) WriteError(runErr *capyRunError) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started {
		return nil
	}
	payload, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": runErr.Message, "type": runErr.Code, "param": nil, "code": runErr.Code,
	}})
	_, _ = fmt.Fprintf(e.w, "data: %s\n\n", payload)
	_, _ = io.WriteString(e.w, "data: [DONE]\n\n")
	if e.flusher != nil {
		e.flusher.Flush()
	}
	e.lastWrite = time.Now()
	return nil
}

type responsesStreamEmitter struct {
	mu           sync.Mutex
	w            http.ResponseWriter
	flusher      http.Flusher
	state        *responsesStreamState
	started      bool
	finishReason string
	lastWrite    time.Time
}

func newResponsesStreamEmitter(w http.ResponseWriter, route ModelRoute, context *responsesCompatContext) *responsesStreamEmitter {
	flusher, _ := w.(http.Flusher)
	return &responsesStreamEmitter{
		w: w, flusher: flusher,
		state: &responsesStreamState{context: context, model: route.Requested, responseID: randomID("resp"), tools: map[int]*responsesStreamTool{}},
	}
}

func (e *responsesStreamEmitter) Started() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started
}

func (e *responsesStreamEmitter) Start() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ensureStartedLocked()
}

func (e *responsesStreamEmitter) ensureStartedLocked() error {
	if e.started {
		return nil
	}
	if e.flusher == nil {
		return errors.New("streaming is not supported by this server")
	}
	e.w.Header().Set("Content-Type", "text/event-stream")
	e.w.Header().Set("Cache-Control", "no-cache")
	e.w.Header().Set("X-Accel-Buffering", "no")
	e.w.Header().Del("Content-Length")
	e.w.WriteHeader(http.StatusOK)
	e.started = true
	if err := e.state.start(e.w, e.flusher); err != nil {
		return err
	}
	e.lastWrite = time.Now()
	return nil
}

func (e *responsesStreamEmitter) Heartbeat() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started || time.Since(e.lastWrite) < streamHeartbeatInterval {
		return nil
	}
	if _, err := io.WriteString(e.w, ": keep-alive\n\n"); err != nil {
		return err
	}
	e.flusher.Flush()
	e.lastWrite = time.Now()
	return nil
}

func (e *responsesStreamEmitter) Reasoning(delta string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	if err := e.state.addReasoning(e.w, e.flusher, delta); err != nil {
		return err
	}
	e.lastWrite = time.Now()
	return nil
}

func (e *responsesStreamEmitter) Content(delta string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	if err := e.state.addText(e.w, e.flusher, delta); err != nil {
		return err
	}
	e.lastWrite = time.Now()
	return nil
}

func (e *responsesStreamEmitter) ToolCalls(calls []chatToolCall) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	for _, call := range calls {
		if err := e.state.addCompleteToolCall(e.w, e.flusher, call); err != nil {
			return err
		}
	}
	e.lastWrite = time.Now()
	return nil
}

func (e *responsesStreamEmitter) Finish(reason string, usage tokenUsage) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureStartedLocked(); err != nil {
		return err
	}
	e.state.usage = usage
	e.state.finishReason = reason
	if err := e.state.finish(e.w, e.flusher); err != nil {
		return err
	}
	e.lastWrite = time.Now()
	return nil
}

func (e *responsesStreamEmitter) WriteError(runErr *capyRunError) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started {
		return nil
	}
	responseID := e.state.responseID
	if responseID == "" {
		responseID = randomID("resp")
	}
	_ = e.state.event(e.w, e.flusher, "response.failed", map[string]any{
		"response": map[string]any{
			"id": responseID, "object": "response", "status": "failed",
			"error": map[string]any{"code": runErr.Code, "message": runErr.Message},
		},
	})
	e.lastWrite = time.Now()
	return nil
}

func extractUsage(data []byte) tokenUsage {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return tokenUsage{}
	}
	if raw := envelope["usage"]; raw != nil {
		return parseUsageObject(raw)
	}
	if raw := envelope["response"]; raw != nil {
		var response map[string]json.RawMessage
		if json.Unmarshal(raw, &response) == nil && response["usage"] != nil {
			return parseUsageObject(response["usage"])
		}
	}
	return tokenUsage{}
}

func parseUsageObject(raw json.RawMessage) tokenUsage {
	var usage struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		InputTokens      int64 `json:"input_tokens"`
		OutputTokens     int64 `json:"output_tokens"`
		PromptDetails    struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		InputDetails struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		CompletionDetails struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		OutputDetails struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		return tokenUsage{}
	}
	input := usage.PromptTokens
	if input == 0 {
		input = usage.InputTokens
	}
	output := usage.CompletionTokens
	if output == 0 {
		output = usage.OutputTokens
	}
	cached := usage.PromptDetails.CachedTokens
	if cached == 0 {
		cached = usage.InputDetails.CachedTokens
	}
	reasoning := usage.CompletionDetails.ReasoningTokens
	if reasoning == 0 {
		reasoning = usage.OutputDetails.ReasoningTokens
	}
	return tokenUsage{Input: input, Output: output, Cached: cached, Reasoning: reasoning}
}

func writeOpenAIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{
		"message": message, "type": code, "param": nil, "code": code,
	}})
}

func upstreamFailureMessage(status int, requestID string) string {
	return fmt.Sprintf("status_code=%d,upstream request failed. request_id=%s", status, requestID)
}

func auditHeaders(headers http.Header) map[string][]string {
	if len(headers) == 0 {
		return nil
	}
	sanitized := make(map[string][]string, len(headers))
	for name, values := range headers {
		canonical := http.CanonicalHeaderKey(name)
		if canonical == "" {
			continue
		}
		if isSensitiveAuditHeader(canonical) {
			sanitized[canonical] = []string{"[REDACTED]"}
			continue
		}
		sanitized[canonical] = append([]string(nil), values...)
	}
	return sanitized
}

func isSensitiveAuditHeader(name string) bool {
	lower := strings.ToLower(name)
	if lower == "authorization" || lower == "proxy-authorization" || lower == "cookie" || lower == "set-cookie" {
		return true
	}
	return strings.Contains(lower, "api-key") || strings.Contains(lower, "apikey") ||
		strings.Contains(lower, "token") || strings.Contains(lower, "secret") ||
		strings.Contains(lower, "credential") || strings.Contains(lower, "password") ||
		strings.Contains(lower, "access-key") || strings.Contains(lower, "auth-key") ||
		strings.Contains(lower, "private-key") || strings.Contains(lower, "signature") ||
		strings.HasSuffix(lower, "-sig")
}
