package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stressEvent struct {
	event       CapyEvent
	availableAt time.Time
}

type stressJam struct {
	id          string
	createdAt   time.Time
	events      []stressEvent
	active      bool
	interrupted bool
}

type stressEnv struct {
	t       *testing.T
	clerk   *httptest.Server
	api     *httptest.Server
	config  *ConfigManager
	store   *Store
	capy    *CapyClient
	models  *ModelRouter
	proxy   *Proxy
	handler *API

	mu              sync.Mutex
	mode            string
	firstEventDelay time.Duration
	chunkDelay      time.Duration
	toolCallID      string
	toolName        string
	toolArgs        map[string]any
	nativeToolName  string
	nativeToolArgs  map[string]any
	assistantText   string
	jams            map[string]*stressJam
	jamSeq          int
	createCount     int
	interruptCount  int
	activeJams      int
	maxActiveJams   int
	eventsCalls     int
	eventsHang      bool
	eventsHangAfter int
}

func newStressEnv(t *testing.T) *stressEnv {
	t.Helper()
	env := &stressEnv{
		t:               t,
		mode:            "stream_text",
		firstEventDelay: 10 * time.Millisecond,
		chunkDelay:      20 * time.Millisecond,
		toolCallID:      "call_stress",
		toolName:        "get_weather",
		toolArgs:        map[string]any{"city": "Paris"},
		assistantText:   "done",
		jams:            map[string]*stressJam{},
	}

	clerkMux := http.NewServeMux()
	clerkMux.HandleFunc("/v1/client", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "__client=test-cookie" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid session"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"response": map[string]any{
				"sessions": []any{map[string]any{
					"id": "sess_1", "status": "active",
					"user": map[string]any{
						"id": "user_1", "first_name": "Stress", "last_name": "User",
						"email_addresses": []any{map[string]any{"email_address": "stress@example.com"}},
					},
				}},
			},
		})
	})
	clerkMux.HandleFunc("/v1/client/sessions/sess_1/tokens", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"jwt": fakeJWTFor("user_1", time.Now().Add(time.Hour))})
	})
	env.clerk = httptest.NewServer(clerkMux)
	t.Cleanup(env.clerk.Close)

	apiMux := http.NewServeMux()
	apiMux.HandleFunc("/app/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "user_1", "email": "stress@example.com", "firstName": "Stress", "lastName": "User",
			"preferences": map[string]any{"preferredOrgId": "org_1", "timeZone": "Asia/Shanghai"},
		})
	})
	apiMux.HandleFunc("/app/models", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, []any{
			map[string]any{
				"id": testAdsModel, "name": "DeepSeek V4.1 Flash Ads", "provider": "deepseek",
				"efforts": []string{"low", "medium", "high", "max"}, "defaultEffort": "max",
				"limits":  map[string]any{"context": 128000, "output": 8192},
				"pricing": map[string]any{"input": 0, "output": 0, "cacheRead": 0},
				"ads":     true, "optionalAds": false, "unavailable": nil,
			},
			map[string]any{
				"id": "paid/model", "name": "Paid Model", "provider": "openai",
				"efforts": []string{"low", "high"}, "defaultEffort": "low",
				"limits": map[string]any{"context": 64000, "output": 4096},
				"ads":    false, "unavailable": nil,
			},
		})
	})
	apiMux.HandleFunc("/app/orgs/org_1/devices", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, []any{map[string]any{
			"id": "device_1", "machineId": "machine_1", "name": "stress-device",
			"hostname": "stress-host", "os": "linux", "arch": "x64", "connected": true,
		}})
	})
	apiMux.HandleFunc("/app/orgs/org_1/billing", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"customer": true, "paidAllowed": false, "paymentMethod": false,
			"plans": []any{}, "balance": map[string]any{
				"grantedCredits": 0, "usedCredits": 0, "remainingCredits": 0, "unlimited": false,
			},
			"included": []any{},
		})
	})
	apiMux.HandleFunc("/app/orgs/org_1/billing/usage", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"from": "2026-01-01T00:00:00Z", "to": "2026-01-02T00:00:00Z",
			"byRoute": []any{map[string]any{"route": "chat", "credits": 0}},
		})
	})
	apiMux.HandleFunc("/app/orgs/org_1/jams", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad payload"})
			return
		}
		env.mu.Lock()
		env.jamSeq++
		jamID := fmt.Sprintf("jam_stress_%d", env.jamSeq)
		env.createCount++
		jam := &stressJam{id: jamID, createdAt: time.Now().UTC(), active: true}
		env.activeJams++
		if env.activeJams > env.maxActiveJams {
			env.maxActiveJams = env.activeJams
		}
		env.jams[jamID] = jam
		env.mu.Unlock()
		jam.events = env.buildEvents(jamID, payload)
		writeJSON(w, http.StatusOK, map[string]any{"id": jamID, "status": "idle", "runStatus": "idle"})
	})
	apiMux.HandleFunc("/app/orgs/org_1/jams/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/app/orgs/org_1/jams/")
		parts := strings.Split(rest, "/")
		if len(parts) == 0 || parts[0] == "" {
			http.NotFound(w, r)
			return
		}
		jamID := parts[0]
		if len(parts) == 2 && parts[1] == "events" {
			env.handleEvents(w, r, jamID)
			return
		}
		if len(parts) == 2 && parts[1] == "interrupt" {
			env.mu.Lock()
			env.interruptCount++
			if jam := env.jams[jamID]; jam != nil {
				jam.interrupted = true
				if jam.active {
					jam.active = false
					env.activeJams--
				}
			}
			env.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		if len(parts) == 1 {
			env.mu.Lock()
			jam := env.jams[jamID]
			status := "running"
			if jam != nil && env.jamFinishedLocked(jam) {
				status = "idle"
			}
			env.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"id": jamID, "status": status, "runStatus": status})
			return
		}
		http.NotFound(w, r)
	})
	env.api = httptest.NewServer(apiMux)
	t.Cleanup(env.api.Close)

	dir := t.TempDir()
	config, err := NewConfigManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	updated := config.Snapshot().Config
	updated.DataPath = filepath.Join(dir, "data", "capy2api.db")
	updated.CapyAPIBaseURL = env.api.URL
	updated.ClerkAPIBaseURL = env.clerk.URL
	updated.ProxyURL = ""
	updated.RequestTimeoutSecs = 10
	if err := config.Update(updated); err != nil {
		t.Fatalf("config.Update: %v", err)
	}
	store, err := NewStore(updated.DataPath, config)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	env.config = config
	env.store = store
	env.capy = NewCapyClient(config, store)
	env.models = NewModelRouter(store)
	env.proxy = NewProxy(config, store, env.models, env.capy)
	env.handler = NewAPI(store, env.capy, env.models, env.proxy, config)
	env.importAccount()
	return env
}

func (e *stressEnv) importAccount() AccountView {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": "Stress Account", "cookie": "test-cookie"})
	request := httptest.NewRequest(http.MethodPost, "/api/accounts/login-import", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	e.handler.HandleAccountLoginImport(recorder, request)
	if recorder.Code != http.StatusOK {
		e.t.Fatalf("login import status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var view AccountView
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		e.t.Fatalf("decode login import: %v", err)
	}
	if view.Status != "active" || view.OrgID != "org_1" || len(view.Devices) != 1 {
		e.t.Fatalf("unexpected imported account: %+v", view)
	}
	return view
}

func (e *stressEnv) setMode(mode string) {
	e.mu.Lock()
	e.mode = mode
	e.mu.Unlock()
}

func (e *stressEnv) setToolCall(id, name string, args map[string]any) {
	e.mu.Lock()
	e.toolCallID = id
	e.toolName = name
	e.toolArgs = args
	e.mu.Unlock()
}

func (e *stressEnv) setNativeTool(name string, args map[string]any) {
	e.mu.Lock()
	e.nativeToolName = name
	e.nativeToolArgs = args
	e.mu.Unlock()
}

func (e *stressEnv) setAssistantText(text string) {
	e.mu.Lock()
	e.assistantText = text
	e.mu.Unlock()
}

func (e *stressEnv) setEventsHang(hang bool) {
	e.mu.Lock()
	e.eventsHang = hang
	e.mu.Unlock()
}

func (e *stressEnv) setEventsHangAfter(calls int) {
	e.mu.Lock()
	e.eventsHangAfter = calls
	e.mu.Unlock()
}

func (e *stressEnv) setFirstEventDelay(delay time.Duration) {
	e.mu.Lock()
	e.firstEventDelay = delay
	e.mu.Unlock()
}

func (e *stressEnv) jamFinishedLocked(jam *stressJam) bool {
	if jam == nil {
		return true
	}
	if jam.interrupted {
		return true
	}
	if len(jam.events) == 0 {
		return false
	}
	last := jam.events[len(jam.events)-1]
	if !last.availableAt.After(time.Now()) {
		return true
	}
	return false
}

func (e *stressEnv) handleEvents(w http.ResponseWriter, r *http.Request, jamID string) {
	e.mu.Lock()
	e.eventsCalls++
	hang := e.eventsHang || (e.eventsHangAfter > 0 && e.eventsCalls > e.eventsHangAfter)
	e.mu.Unlock()
	if hang {
		<-r.Context().Done()
		return
	}
	after := r.URL.Query().Get("after")
	now := time.Now()
	e.mu.Lock()
	jam := e.jams[jamID]
	if jam == nil {
		e.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	start := 0
	if after != "" {
		for index, item := range jam.events {
			if item.event.ID == after {
				start = index + 1
				break
			}
		}
	}
	items := make([]CapyEvent, 0, len(jam.events))
	for index := start; index < len(jam.events); index++ {
		item := jam.events[index]
		if item.availableAt.After(now) {
			break
		}
		items = append(items, item.event)
	}
	if jam.active && len(items) > 0 && len(jam.events) > 0 && items[len(items)-1].ID == jam.events[len(jam.events)-1].event.ID {
		jam.active = false
		e.activeJams--
	}
	e.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (e *stressEnv) buildEvents(jamID string, _ map[string]any) []stressEvent {
	e.mu.Lock()
	mode := e.mode
	firstDelay := e.firstEventDelay
	chunkDelay := e.chunkDelay
	toolCallID := e.toolCallID
	toolName := e.toolName
	toolArgs := e.toolArgs
	nativeToolName := e.nativeToolName
	nativeToolArgs := e.nativeToolArgs
	assistantText := e.assistantText
	e.mu.Unlock()

	base := time.Now().UTC()
	events := make([]stressEvent, 0, 8)
	add := func(delay time.Duration, kind string, payload map[string]any) {
		index := len(events) + 1
		events = append(events, stressEvent{
			event: CapyEvent{
				ID: fmt.Sprintf("%s_evt_%d", jamID, index), JamID: jamID, Kind: kind, State: "committed",
				Payload: mustStressJSON(payload), CreatedAt: base.Add(delay),
			},
			availableAt: base.Add(delay),
		})
	}
	switch mode {
	case "stream_text":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "thinking", "text": "thinking..."},
		}, "tool_use", 10, 5, 2, 3))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b2", "type": "text", "text": "Hello"},
		}, "tool_use", 0, 0, 0, 0))
		add(firstDelay+2*chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b3", "type": "text", "text": " world"},
		}, "tool_use", 0, 0, 0, 0))
		add(firstDelay+3*chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b4", "type": "tool_use", "toolName": "message_user", "args": map[string]any{"state": "final", "text": "Hello world"}},
			map[string]any{"id": "b5", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "tool_use", 0, 0, 0, 0))
	case "tool_call":
		call := map[string]any{"id": toolCallID, "name": toolName, "arguments": toolArgs}
		text := string(mustStressJSON(map[string]any{"tool_calls": []any{call}}))
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "thinking", "text": "need tool"},
			map[string]any{"id": "b2", "type": "text", "text": text},
		}, "tool_use", 100, 20, 0, 5))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b3", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "tool_use", 0, 0, 0, 0))
	case "tool_call_multi":
		calls := []any{
			map[string]any{"id": toolCallID + "_a", "name": toolName, "arguments": toolArgs},
			map[string]any{"id": toolCallID + "_b", "name": toolName, "arguments": map[string]any{"city": "London"}},
		}
		text := string(mustStressJSON(map[string]any{"tool_calls": calls}))
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "text", "text": text},
		}, "tool_use", 100, 20, 0, 5))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "tool_use", 0, 0, 0, 0))
	case "text_only":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "text", "text": assistantText},
		}, "end_turn", 100, 20, 0, 0))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "end_turn", 0, 0, 0, 0))
	case "hang":
	case "partial_then_hang":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "text", "text": "partial"},
		}, "tool_use", 100, 20, 0, 0))
	case "error":
		add(firstDelay, "error", map[string]any{"code": "upstream_error", "message": "boom", "retryable": false})
	case "empty":
		add(firstDelay, "assistant", stressAssistantPayload([]any{}, "end_turn", 0, 0, 0, 0))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "end_turn", 0, 0, 0, 0))
	case "invalid_tool_json":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "text", "text": `{"tool_calls":[{"name":"get_weather","arguments":"not-json"}]}`},
		}, "tool_use", 100, 20, 0, 0))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "tool_use", 0, 0, 0, 0))
	case "unknown_tool":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "text", "text": `{"tool_calls":[{"name":"missing_tool","arguments":{}}]}`},
		}, "tool_use", 100, 20, 0, 0))
		add(firstDelay+chunkDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
		}, "tool_use", 0, 0, 0, 0))
	case "native_tool":
		name := nativeToolName
		if name == "" {
			name = "read"
		}
		args := nativeToolArgs
		if args == nil {
			args = map[string]any{"path": "/tmp/example.png"}
		}
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "tool_use", "toolName": name, "args": args},
		}, "tool_use", 100, 20, 0, 5))
	case "native_bash":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "tool_use", "toolName": "bash", "args": map[string]any{"command": "echo hello", "description": "test"}},
		}, "tool_use", 100, 20, 0, 5))
	case "native_execute":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "tool_use", "toolName": "execute", "args": map[string]any{"code": `const r = await tools.capy.bash({ command: "echo hello", description: "test" }); return r;`}},
		}, "tool_use", 100, 20, 0, 5))
	case "native_report_feedback":
		add(firstDelay, "assistant", stressAssistantPayload([]any{
			map[string]any{"id": "b1", "type": "tool_use", "toolName": "report_feedback", "args": map[string]any{"title": "x", "body": "x"}},
		}, "tool_use", 100, 20, 0, 5))
	}
	return events
}

func stressAssistantPayload(blocks []any, stopReason string, input, output, cache, reasoning int) map[string]any {
	return map[string]any{
		"blocks": blocks, "stopReason": stopReason,
		"usage": map[string]any{
			"inputTokens": input, "outputTokens": output, "cacheReadTokens": cache, "reasoningTokens": reasoning,
		},
	}
}

func mustStressJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

type stressWrite struct {
	at   time.Time
	data string
}

type stressWriter struct {
	mu     sync.Mutex
	header http.Header
	status int
	writes []stressWrite
}

func newStressWriter() *stressWriter {
	return &stressWriter{header: make(http.Header)}
}

func (w *stressWriter) Header() http.Header { return w.header }

func (w *stressWriter) WriteHeader(status int) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = status
	}
	w.mu.Unlock()
}

func (w *stressWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.writes = append(w.writes, stressWrite{at: time.Now(), data: string(data)})
	w.mu.Unlock()
	return len(data), nil
}

func (w *stressWriter) Flush() {}

func (w *stressWriter) Status() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *stressWriter) Body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var builder strings.Builder
	for _, write := range w.writes {
		builder.WriteString(write.data)
	}
	return builder.String()
}

func (w *stressWriter) Writes() []stressWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]stressWrite(nil), w.writes...)
}

func (e *stressEnv) request(ctx context.Context, path, body string) *stressWriter {
	writer := newStressWriter()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	e.proxy.HandleRequest(writer, request, APIKey{ID: "key_stress", Name: "stress"})
	return writer
}

func stressTools(count int) []map[string]any {
	tools := make([]map[string]any, 0, count)
	for index := 0; index < count; index++ {
		name := "get_weather"
		if index > 0 {
			name = fmt.Sprintf("tool_%d", index)
		}
		tools = append(tools, map[string]any{
			"type":        "function",
			"name":        name,
			"description": "stress tool",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"city": map[string]any{"type": "string"},
				},
			},
		})
	}
	return tools
}

func stressResponsesBody(model string, tools []map[string]any, input any, stream bool, toolChoice any) string {
	payload := map[string]any{
		"model":  model,
		"input":  input,
		"tools":  tools,
		"stream": stream,
		"store":  false,
	}
	if toolChoice != nil {
		payload["tool_choice"] = toolChoice
	}
	return string(mustStressJSON(payload))
}

func stressChatBody(model string, stream bool) string {
	return string(mustStressJSON(map[string]any{
		"model":    model,
		"stream":   stream,
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}))
}

func stressCompletedResponse(t *testing.T, streamBody string) map[string]any {
	t.Helper()
	lines := strings.Split(streamBody, "\n")
	for index, line := range lines {
		if strings.TrimSpace(line) != "event: response.completed" {
			continue
		}
		for next := index + 1; next < len(lines); next++ {
			trimmed := strings.TrimSpace(lines[next])
			if !strings.HasPrefix(trimmed, "data: ") {
				continue
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(trimmed, "data: ")), &payload); err != nil {
				t.Fatalf("decode response.completed: %v", err)
			}
			response, _ := payload["response"].(map[string]any)
			return response
		}
	}
	t.Fatalf("missing response.completed in stream:\n%s", streamBody)
	return nil
}

func withStressVars(t *testing.T, noProgress, poll, heartbeatInterval, heartbeatTick time.Duration, maxGlobal, maxPer int, queueWait time.Duration) {
	t.Helper()
	oldNoProgress := capyNoProgressTimeout
	oldPoll := capyPollInterval
	oldHeartbeat := streamHeartbeatInterval
	oldTick := streamHeartbeatTick
	oldMax := maxConcurrentRequests
	oldPer := maxConcurrentPerAccount
	oldQueue := queueTimeout
	capyNoProgressTimeout = noProgress
	capyPollInterval = poll
	streamHeartbeatInterval = heartbeatInterval
	streamHeartbeatTick = heartbeatTick
	maxConcurrentRequests = maxGlobal
	maxConcurrentPerAccount = maxPer
	queueTimeout = queueWait
	t.Cleanup(func() {
		capyNoProgressTimeout = oldNoProgress
		capyPollInterval = oldPoll
		streamHeartbeatInterval = oldHeartbeat
		streamHeartbeatTick = oldTick
		maxConcurrentRequests = oldMax
		maxConcurrentPerAccount = oldPer
		queueTimeout = oldQueue
	})
}

func TestStressA20StreamingRequests(t *testing.T) {
	withStressVars(t, 2*time.Second, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	env.setMode("stream_text")
	body := stressChatBody(testAdsModel, true)
	for index := 0; index < 20; index++ {
		writer := env.request(context.Background(), "/v1/chat/completions", body)
		if writer.Status() != http.StatusOK {
			t.Fatalf("request %d status = %d body = %s", index, writer.Status(), writer.Body())
		}
		streamBody := writer.Body()
		if !strings.Contains(streamBody, "Hello") || !strings.Contains(streamBody, " world") || !strings.Contains(streamBody, "[DONE]") {
			t.Fatalf("request %d missing stream content:\n%s", index, streamBody)
		}
	}
	stats := env.proxy.Stats()
	if stats.Started != 20 || stats.Completed != 20 || stats.Active != 0 || stats.Queue != 0 {
		t.Fatalf("unexpected stats after A: %+v", stats)
	}
	if len(stats.PerAccount) != 0 {
		t.Fatalf("per-account slots leaked: %+v", stats.PerAccount)
	}
}

func TestStressBConcurrentToolRequests(t *testing.T) {
	withStressVars(t, 5*time.Second, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 4, 2, 5*time.Second)
	env := newStressEnv(t)
	env.setMode("tool_call")
	env.setToolCall("call_batch", "get_weather", map[string]any{"city": "Paris"})
	tools := stressTools(60)
	largeContext := strings.Repeat("context ", 15000)
	input := []any{
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": largeContext}}},
	}
	body := stressResponsesBody(testAdsModel, tools, input, true, "auto")

	stopSampling := make(chan struct{})
	sampled := make(chan LimiterSnapshot, 1)
	go func() {
		maxActive := 0
		maxPerAccount := 0
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSampling:
				sampled <- LimiterSnapshot{Active: maxActive, PerAccount: map[string]int{"max": maxPerAccount}}
				return
			case <-ticker.C:
				snapshot := env.proxy.Stats()
				if snapshot.Active > maxActive {
					maxActive = snapshot.Active
				}
				for _, count := range snapshot.PerAccount {
					if count > maxPerAccount {
						maxPerAccount = count
					}
				}
			}
		}
	}()

	const total = 8
	var wg sync.WaitGroup
	errs := make(chan string, total)
	for index := 0; index < total; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			writer := env.request(context.Background(), "/v1/responses", body)
			if writer.Status() != http.StatusOK {
				errs <- fmt.Sprintf("request %d status = %d body = %s", index, writer.Status(), writer.Body())
				return
			}
			streamBody := writer.Body()
			if !strings.Contains(streamBody, `"call_id":"call_batch"`) || !strings.Contains(streamBody, "event: response.completed") {
				errs <- fmt.Sprintf("request %d missing tool call/completion:\n%s", index, streamBody)
			}
		}(index)
	}
	wg.Wait()
	close(stopSampling)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	peak := <-sampled
	if peak.Active > 4 {
		t.Fatalf("global concurrency exceeded: peak active = %d, want <= 4", peak.Active)
	}
	if peak.PerAccount["max"] > 2 {
		t.Fatalf("per-account concurrency exceeded: peak = %d, want <= 2", peak.PerAccount["max"])
	}
	stats := env.proxy.Stats()
	if stats.Started != total || stats.Completed != total || stats.Active != 0 || stats.Queue != 0 {
		t.Fatalf("unexpected stats after B: %+v", stats)
	}
	if len(stats.PerAccount) != 0 {
		t.Fatalf("per-account slots leaked: %+v", stats.PerAccount)
	}
}

func TestStressCUpstreamSilenceAndHeartbeat(t *testing.T) {
	withStressVars(t, 350*time.Millisecond, 15*time.Millisecond, 30*time.Millisecond, 15*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	tools := stressTools(1)
	body := stressResponsesBody(testAdsModel, tools, "hello", true, "auto")

	env.setMode("hang")
	writer := env.request(context.Background(), "/v1/responses", body)
	streamBody := writer.Body()
	if !strings.Contains(streamBody, ": keep-alive") {
		t.Fatalf("expected heartbeat comments during silent upstream:\n%s", streamBody)
	}
	if !strings.Contains(streamBody, "event: response.failed") || !strings.Contains(streamBody, `"code":"upstream_timeout"`) {
		t.Fatalf("expected upstream_timeout failure event:\n%s", streamBody)
	}
	if strings.Contains(streamBody, "event: response.completed") {
		t.Fatalf("timeout must not emit response.completed:\n%s", streamBody)
	}
	stats := env.proxy.Stats()
	if stats.UpstreamTimeout != 1 || stats.Active != 0 || stats.Queue != 0 {
		t.Fatalf("unexpected stats after silent timeout: %+v", stats)
	}
	env.mu.Lock()
	interrupts := env.interruptCount
	env.mu.Unlock()
	if interrupts == 0 {
		t.Fatal("silent upstream was not interrupted on timeout")
	}

	env.setMode("partial_then_hang")
	writer = env.request(context.Background(), "/v1/chat/completions", stressChatBody(testAdsModel, true))
	streamBody = writer.Body()
	if !strings.Contains(streamBody, "partial") {
		t.Fatalf("expected partial output before idle timeout:\n%s", streamBody)
	}
	if !strings.Contains(streamBody, `"code":"upstream_idle_timeout"`) {
		t.Fatalf("expected upstream_idle_timeout error event:\n%s", streamBody)
	}
	stats = env.proxy.Stats()
	if stats.UpstreamIdleTimeout != 1 || stats.Active != 0 || stats.Queue != 0 {
		t.Fatalf("unexpected stats after idle timeout: %+v", stats)
	}
}

func TestStressDClientDisconnectCancelsUpstream(t *testing.T) {
	withStressVars(t, 5*time.Second, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	env.setMode("partial_then_hang")
	tools := stressTools(1)
	body := stressResponsesBody(testAdsModel, tools, "hello", true, "auto")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *stressWriter, 1)
	go func() {
		done <- env.request(ctx, "/v1/responses", body)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		stats := env.proxy.Stats()
		if stats.Active > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("request did not become active")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	var writer *stressWriter
	select {
	case writer = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not return after client cancellation")
	}
	if writer.Status() != http.StatusOK {
		t.Fatalf("stream status = %d body = %s", writer.Status(), writer.Body())
	}
	if !strings.Contains(writer.Body(), "event: response.failed") || !strings.Contains(writer.Body(), `"code":"client_disconnected"`) {
		t.Fatalf("expected client_disconnected failure event:\n%s", writer.Body())
	}
	stats := env.proxy.Stats()
	if stats.ClientDisconnected != 1 || stats.Active != 0 || stats.Queue != 0 {
		t.Fatalf("unexpected stats after disconnect: %+v", stats)
	}
	env.mu.Lock()
	interrupts := env.interruptCount
	env.mu.Unlock()
	if interrupts == 0 {
		t.Fatal("upstream was not interrupted after client disconnect")
	}
	// The same account must be usable immediately after the disconnect.
	env.setMode("stream_text")
	writer = env.request(context.Background(), "/v1/chat/completions", stressChatBody(testAdsModel, true))
	if writer.Status() != http.StatusOK || !strings.Contains(writer.Body(), "Hello") {
		t.Fatalf("follow-up request failed: status=%d body=%s", writer.Status(), writer.Body())
	}
	stats = env.proxy.Stats()
	if stats.Completed != 1 || stats.Active != 0 {
		t.Fatalf("unexpected stats after follow-up: %+v", stats)
	}
}

func TestStressEToolRoundsPreserveCallIDs(t *testing.T) {
	withStressVars(t, 2*time.Second, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	tools := stressTools(2)
	for round := 0; round < 20; round++ {
		callID := fmt.Sprintf("call_round_%d", round)
		env.setMode("tool_call")
		env.setToolCall(callID, "get_weather", map[string]any{"city": fmt.Sprintf("City%d", round)})
		input := []any{
			map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Weather?"}}},
			map[string]any{"type": "function_call", "id": "fc_prev", "call_id": fmt.Sprintf("call_prev_%d", round), "name": "get_weather", "arguments": `{"city":"Prev"}`},
			map[string]any{"type": "function_call_output", "call_id": fmt.Sprintf("call_prev_%d", round), "output": `{"temp":20}`},
		}
		body := stressResponsesBody(testAdsModel, tools, input, true, "auto")
		writer := env.request(context.Background(), "/v1/responses", body)
		if writer.Status() != http.StatusOK {
			t.Fatalf("round %d status = %d body = %s", round, writer.Status(), writer.Body())
		}
		streamBody := writer.Body()
		response := stressCompletedResponse(t, streamBody)
		output, _ := response["output"].([]any)
		calls := make([]map[string]any, 0, 1)
		for _, raw := range output {
			item, _ := raw.(map[string]any)
			if item["type"] == "function_call" {
				calls = append(calls, item)
			}
		}
		if len(calls) != 1 {
			t.Fatalf("round %d expected exactly one function_call, got %d:\n%s", round, len(calls), streamBody)
		}
		if calls[0]["call_id"] != callID {
			t.Fatalf("round %d lost call_id %s, got %v:\n%s", round, callID, calls[0]["call_id"], streamBody)
		}
		if strings.Contains(streamBody, `"call_id":"call_prev_`) {
			t.Fatalf("round %d repeated history call_id:\n%s", round, streamBody)
		}
	}
	stats := env.proxy.Stats()
	if stats.Started != 20 || stats.Completed != 20 || stats.Active != 0 {
		t.Fatalf("unexpected stats after E: %+v", stats)
	}

	// Protocol checks: invalid arguments, unknown tool, then required tool_choice without a tool call.
	resetHealth := func() {
		for _, account := range env.store.Accounts() {
			env.proxy.Health().Reset(account.ID)
		}
	}
	resetHealth()
	env.setMode("invalid_tool_json")
	body := stressResponsesBody(testAdsModel, tools, "call the tool", false, "auto")
	writer := env.request(context.Background(), "/v1/responses", body)
	if writer.Status() != http.StatusBadGateway || !strings.Contains(writer.Body(), "tool_call_arguments_invalid") {
		t.Fatalf("invalid arguments status=%d body=%s", writer.Status(), writer.Body())
	}
	resetHealth()
	env.setMode("unknown_tool")
	writer = env.request(context.Background(), "/v1/responses", body)
	if writer.Status() != http.StatusBadGateway || !strings.Contains(writer.Body(), "tool_call_unknown_tool") {
		t.Fatalf("unknown tool status=%d body=%s", writer.Status(), writer.Body())
	}
	resetHealth()
	env.setMode("text_only")
	env.setAssistantText("I cannot call tools.")
	body = stressResponsesBody(testAdsModel, tools, "call the tool", false, "required")
	writer = env.request(context.Background(), "/v1/responses", body)
	if writer.Status() != http.StatusBadRequest || !strings.Contains(writer.Body(), "model_tools_unsupported") {
		t.Fatalf("required tool_choice status=%d body=%s", writer.Status(), writer.Body())
	}
}

func TestNativeToolUseConvertedToClientBash(t *testing.T) {
	withStressVars(t, 2*time.Second, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	tools := []map[string]any{{
		"type": "function", "name": "Bash", "description": "Run a shell command",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command":     map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
			},
			"required": []any{"command"},
		},
	}}
	for _, mode := range []string{"native_bash", "native_execute"} {
		env.setMode(mode)
		body := stressResponsesBody(testAdsModel, tools, "run the command", false, "auto")
		writer := env.request(context.Background(), "/v1/responses", body)
		if writer.Status() != http.StatusOK || !strings.Contains(writer.Body(), `"name":"Bash"`) || !strings.Contains(writer.Body(), "echo hello") {
			t.Fatalf("native %s status=%d body=%s", mode, writer.Status(), writer.Body())
		}
	}
}

func TestStressFSoakStatsConsistent(t *testing.T) {
	withStressVars(t, 120*time.Millisecond, 10*time.Millisecond, 40*time.Millisecond, 15*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	tools := stressTools(1)
	streamBody := stressResponsesBody(testAdsModel, tools, "hello", true, "auto")
	chatBody := stressChatBody(testAdsModel, true)

	const rounds = 60
	for round := 0; round < rounds; round++ {
		switch round % 4 {
		case 0:
			env.setMode("stream_text")
			writer := env.request(context.Background(), "/v1/chat/completions", chatBody)
			if writer.Status() != http.StatusOK {
				t.Fatalf("round %d stream status = %d body = %s", round, writer.Status(), writer.Body())
			}
		case 1:
			env.setMode("tool_call")
			env.setToolCall(fmt.Sprintf("call_soak_%d", round), "get_weather", map[string]any{"city": "Paris"})
			writer := env.request(context.Background(), "/v1/responses", streamBody)
			if writer.Status() != http.StatusOK {
				t.Fatalf("round %d tool status = %d body = %s", round, writer.Status(), writer.Body())
			}
		case 2:
			env.setMode("hang")
			writer := env.request(context.Background(), "/v1/responses", streamBody)
			if writer.Status() != http.StatusOK || !strings.Contains(writer.Body(), "upstream_timeout") {
				t.Fatalf("round %d timeout status = %d body = %s", round, writer.Status(), writer.Body())
			}
		case 3:
			env.setMode("partial_then_hang")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan *stressWriter, 1)
			go func() { done <- env.request(ctx, "/v1/responses", streamBody) }()
			time.Sleep(25 * time.Millisecond)
			cancel()
			select {
			case writer := <-done:
				if !strings.Contains(writer.Body(), "client_disconnected") {
					t.Fatalf("round %d disconnect body = %s", round, writer.Body())
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("round %d disconnect did not finish", round)
			}
		}
	}
	stats := env.proxy.Stats()
	totalOutcomes := stats.Completed + stats.ClientDisconnected + stats.UpstreamTimeout + stats.UpstreamIdleTimeout +
		stats.UpstreamError + stats.QueueTimeout + stats.AccountUnavailable + stats.InsufficientQuota + stats.RelayError
	if stats.Started != rounds || totalOutcomes != stats.Started {
		t.Fatalf("outcome accounting mismatch: started=%d outcomes=%d stats=%+v", stats.Started, totalOutcomes, stats)
	}
	if stats.Active != 0 || stats.Queue != 0 || len(stats.PerAccount) != 0 {
		t.Fatalf("resources leaked after soak: %+v", stats)
	}
	if stats.Completed != rounds/2 || stats.UpstreamTimeout != rounds/4 || stats.ClientDisconnected != rounds/4 {
		t.Fatalf("unexpected soak outcome distribution: %+v", stats)
	}
	env.mu.Lock()
	activeJams := env.activeJams
	env.mu.Unlock()
	if activeJams != 0 {
		t.Fatalf("fake upstream still has %d active jams", activeJams)
	}
}

func TestNativeReadConvertsToClientReadFile(t *testing.T) {
	withStressVars(t, 2*time.Second, 10*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 10, 3, 2*time.Second)
	env := newStressEnv(t)
	pngPath := filepath.Join(t.TempDir(), "screenshot.png")
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0}
	if err := os.WriteFile(pngPath, pngBytes, 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	tools := []map[string]any{{
		"type": "function", "name": "Read", "description": "Read a file",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{"type": "string"},
				"offset":    map[string]any{"type": "number"},
				"limit":     map[string]any{"type": "number"},
			},
			"required": []any{"file_path"},
		},
	}}
	env.setMode("native_tool")
	env.setNativeTool("read", map[string]any{"path": pngPath})
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	body := stressResponsesBody(testAdsModel, tools, "read the screenshot", false, "auto")
	writer := env.request(context.Background(), "/v1/responses", body)
	log.SetOutput(previous)
	if writer.Status() != http.StatusOK {
		t.Fatalf("status=%d body=%s", writer.Status(), writer.Body())
	}
	var response map[string]any
	if err := json.Unmarshal([]byte(writer.Body()), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	output, _ := response["output"].([]any)
	var call map[string]any
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		if item["type"] == "function_call" && item["name"] == "Read" {
			call = item
			break
		}
	}
	if call == nil {
		t.Fatalf("missing Read function_call in response: %s", writer.Body())
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(call["arguments"].(string)), &args); err != nil {
		t.Fatalf("decode Read arguments: %v", err)
	}
	if args["file_path"] != pngPath {
		t.Fatalf("Read arguments = %+v, want file_path %q", args, pngPath)
	}
	if _, exists := args["path"]; exists {
		t.Fatalf("Read arguments leaked native path key: %+v", args)
	}
	data, err := os.ReadFile(args["file_path"].(string))
	if err != nil || !bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("client read PNG failed: err=%v data=%x", err, data)
	}
	logText := logs.String()
	if !strings.Contains(logText, "native_tool_use_converted") || !strings.Contains(logText, "tool=read") ||
		!strings.Contains(logText, "native_keys=path") || !strings.Contains(logText, "client_tools=Read") ||
		!strings.Contains(logText, "client_keys=file_path") || !strings.Contains(logText, "validation=ok") {
		t.Fatalf("native read conversion log missing fields: %s", logText)
	}
	if strings.Contains(logText, pngPath) || strings.Contains(logText, base64.StdEncoding.EncodeToString(pngBytes)) {
		t.Fatalf("native read conversion log leaked file path or content: %s", logText)
	}

	env.setMode("text_only")
	env.setAssistantText("The PNG screenshot was read successfully.")
	followUp := stressResponsesBody(testAdsModel, tools, []any{
		map[string]any{"role": "user", "content": "read the screenshot"},
		map[string]any{"type": "function_call", "call_id": "call_read", "name": "Read", "arguments": string(mustStressJSON(args))},
		map[string]any{"type": "function_call_output", "call_id": "call_read", "output": base64.StdEncoding.EncodeToString(data)},
		map[string]any{"role": "user", "content": "summarize"},
	}, true, "auto")
	writer = env.request(context.Background(), "/v1/responses", followUp)
	if writer.Status() != http.StatusOK || !strings.Contains(writer.Body(), "response.completed") || !strings.Contains(writer.Body(), "The PNG screenshot was read successfully.") {
		t.Fatalf("follow-up status=%d body=%s", writer.Status(), writer.Body())
	}
}
