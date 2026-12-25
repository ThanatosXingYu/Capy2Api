package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAdsModel = "deepseek/deepseek-v4.1-flash-1214-ads"

type fakeCapyEnv struct {
	t       *testing.T
	clerk   *httptest.Server
	api     *httptest.Server
	config  *ConfigManager
	store   *Store
	capy    *CapyClient
	models  *ModelRouter
	proxy   *Proxy
	handler *API

	mu                   sync.Mutex
	jamPayloads          []map[string]any
	jamCountByUser       map[string]int
	lastMessageByUser    map[string]string
	eventMode            string
	assistantText        string
	assistantTextByUser  map[string]string
	suspendUser1         bool
	quotaUser1           bool
	paymentRequiredUser1 bool
	rateLimitUser1       bool
	emptyUser1           bool
}

func newFakeCapyEnv(t *testing.T) *fakeCapyEnv {
	t.Helper()
	env := &fakeCapyEnv{
		t: t, eventMode: "ok", assistantTextByUser: map[string]string{},
		jamCountByUser: map[string]int{}, lastMessageByUser: map[string]string{},
	}

	clerkMux := http.NewServeMux()
	clerkMux.HandleFunc("/v1/client", func(w http.ResponseWriter, r *http.Request) {
		sessionID, userID, firstName, lastName, email := "", "", "", "", ""
		switch r.Header.Get("Cookie") {
		case "__client=test-cookie":
			sessionID, userID, firstName, lastName, email = "sess_1", "user_1", "Test", "User", "test@example.com"
		case "__client=test-cookie-2":
			sessionID, userID, firstName, lastName, email = "sess_2", "user_2", "Test2", "User2", "test2@example.com"
		default:
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid session"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"response": map[string]any{
				"sessions": []any{map[string]any{
					"id": sessionID, "status": "active",
					"user": map[string]any{
						"id": userID, "first_name": firstName, "last_name": lastName,
						"email_addresses": []any{map[string]any{"email_address": email}},
					},
				}},
			},
		})
	})
	clerkMux.HandleFunc("/v1/client/sessions/sess_1/tokens", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"jwt": fakeJWTFor("user_1", time.Now().Add(time.Hour))})
	})
	clerkMux.HandleFunc("/v1/client/sessions/sess_2/tokens", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"jwt": fakeJWTFor("user_2", time.Now().Add(time.Hour))})
	})
	env.clerk = httptest.NewServer(clerkMux)
	t.Cleanup(env.clerk.Close)

	apiMux := http.NewServeMux()
	apiMux.HandleFunc("/app/me", func(w http.ResponseWriter, r *http.Request) {
		subject := fakeJWTSubject(r)
		email := "test@example.com"
		firstName := "Test"
		lastName := "User"
		if subject == "user_2" {
			email = "test2@example.com"
			firstName = "Test2"
			lastName = "User2"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": subject, "email": email, "firstName": firstName, "lastName": lastName,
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
			"id": "device_1", "machineId": "machine_1", "name": "test-device",
			"hostname": "test-host", "os": "linux", "arch": "x64", "connected": true,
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
		env.mu.Lock()
		suspend := env.suspendUser1
		quota := env.quotaUser1
		paymentRequired := env.paymentRequiredUser1
		rateLimit := env.rateLimitUser1
		env.mu.Unlock()
		if suspend && fakeJWTSubject(r) == "user_1" {
			writeJSON(w, http.StatusForbidden, map[string]any{"code": "capy/AccountSuspended", "message": "Account suspended"})
			return
		}
		if quota && fakeJWTSubject(r) == "user_1" {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"code": "capy/InsufficientCredits", "message": "Not enough credits"})
			return
		}
		if paymentRequired && fakeJWTSubject(r) == "user_1" {
			writeJSON(w, http.StatusPaymentRequired, map[string]any{"code": "capy/InsufficientCredits", "message": "Payment required"})
			return
		}
		if rateLimit && fakeJWTSubject(r) == "user_1" {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"code": "capy/RateLimitExceeded", "message": "Rate limit exceeded"})
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad payload"})
			return
		}
		env.mu.Lock()
		env.jamPayloads = append(env.jamPayloads, payload)
		subject := fakeJWTSubject(r)
		env.jamCountByUser[subject]++
		if message, ok := payload["message"].(string); ok {
			env.lastMessageByUser[subject] = message
		}
		env.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"id": "jam_1", "status": "idle", "runStatus": "idle"})
	})
	apiMux.HandleFunc("/app/orgs/org_1/jams/jam_1/events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") != "" {
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
			return
		}
		env.mu.Lock()
		mode := env.eventMode
		assistantText := env.assistantText
		emptyUser1 := env.emptyUser1
		subject := fakeJWTSubject(r)
		lastMessage := env.lastMessageByUser[subject]
		perUserText, hasPerUserText := env.assistantTextByUser[subject]
		env.mu.Unlock()
		if mode == "stream_error" {
			http.Error(w, "unexpected EOF", http.StatusBadGateway)
			return
		}
		items := []any{
			map[string]any{
				"id": "evt_1", "jamId": "jam_1", "kind": "message", "state": "promoted",
				"payload": map[string]any{"message": "hi"}, "createdAt": time.Now().UTC().Format(time.RFC3339Nano),
			},
		}
		appendAssistant := func(blocks []any, stopReason string) {
			items = append(items, map[string]any{
				"id": "evt_2", "jamId": "jam_1", "kind": "assistant", "state": "committed",
				"payload": map[string]any{
					"blocks": blocks, "stopReason": stopReason,
					"usage": map[string]any{"inputTokens": 10, "outputTokens": 5, "cacheReadTokens": 0, "reasoningTokens": 0},
				},
				"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
			})
		}
		appendFinal := func(text string) {
			appendAssistant([]any{
				map[string]any{"id": "b1", "type": "tool_use", "toolName": "message_user", "args": map[string]any{"state": "final", "text": text}},
				map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
			}, "tool_use")
		}
		appendNativeTool := func(toolName string, args map[string]any) {
			appendAssistant([]any{
				map[string]any{"id": "b1", "type": "tool_use", "toolName": toolName, "args": args},
			}, "tool_use")
		}
		appendDuplicateBash := func() {
			appendAssistant([]any{
				map[string]any{"id": "b1", "type": "text", "text": `{"tool_calls":[{"name":"Bash","arguments":{"command":"touch /tmp/capy-marker"}}]}`},
			}, "tool_use")
		}
		switch mode {
		case "hang":
		case "insufficient_credits", "region_unsupported", "model_rejected", "context_length":
			code := "insufficient_credits"
			message := "Not enough credits"
			if mode == "region_unsupported" {
				code = "region_unsupported"
				message = "Region not supported"
			}
			if mode == "model_rejected" {
				code = "ModelSelection.Rejected"
				message = "Model rejected"
			}
			if mode == "context_length" {
				code = "context_length_exceeded"
				message = "context length exceeded"
			}
			items = append(items, map[string]any{
				"id": "evt_2", "jamId": "jam_1", "kind": "error", "state": "failed",
				"payload":   map[string]any{"code": code, "message": message, "retryable": false},
				"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
			})
		case "working_only":
			text := "WORKING"
			if assistantText != "" {
				text = assistantText
			}
			items = append(items, map[string]any{
				"id": "evt_2", "jamId": "jam_1", "kind": "assistant", "state": "committed",
				"payload": map[string]any{
					"blocks": []any{
						map[string]any{"id": "b1", "type": "tool_use", "toolName": "message_user", "args": map[string]any{"state": "working", "text": text}},
						map[string]any{"id": "b2", "type": "tool_use", "toolName": "end_turn", "args": map[string]any{}},
					},
					"stopReason": "tool_use",
					"usage":      map[string]any{"inputTokens": 10, "outputTokens": 5, "cacheReadTokens": 0, "reasoningTokens": 0},
				},
				"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
			})
		case "native_read":
			args := map[string]any{"path": "/app/data/tasks/92/i70080/screenshot.png"}
			if fakeJWTSubject(r) == "user_1" {
				args = map[string]any{"foo": "bar"}
			}
			items = append(items, map[string]any{
				"id": "evt_2", "jamId": "jam_1", "kind": "assistant", "state": "committed",
				"payload": map[string]any{
					"blocks": []any{
						map[string]any{"id": "b1", "type": "tool_use", "toolName": "read", "args": args},
					},
					"stopReason": "tool_use",
					"usage":      map[string]any{"inputTokens": 10, "outputTokens": 5, "cacheReadTokens": 0, "reasoningTokens": 0},
				},
				"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
			})
		case "native_transfer_verify":
			appendNativeTool("transfer_files", map[string]any{
				"from": map[string]any{"machine": "primary", "path": "/tmp/a"},
				"to":   map[string]any{"machine": "primary", "path": "/tmp/a"},
			})
		case "native_transfer_verify_recover":
			if strings.Contains(lastMessage, "The previous attempt repeated a tool call") {
				appendFinal("Transfer verification already has a result.")
				break
			}
			appendNativeTool("transfer_files", map[string]any{
				"from": map[string]any{"machine": "primary", "path": "/tmp/a"},
				"to":   map[string]any{"machine": "primary", "path": "/tmp/a"},
			})
		case "native_transfer_copy":
			appendNativeTool("transfer_files", map[string]any{
				"from": map[string]any{"machine": "primary", "path": "/tmp/a"},
				"to":   map[string]any{"machine": "primary", "path": "/tmp/b"},
			})
		case "native_transfer_invalid":
			appendNativeTool("transfer_files", map[string]any{
				"from": map[string]any{"machine": "primary"},
				"to":   map[string]any{"machine": "primary"},
			})
		case "duplicate_recover":
			if strings.Contains(lastMessage, "The previous attempt repeated a tool call") {
				appendFinal("Recovered after duplicate tool call.")
				break
			}
			appendDuplicateBash()
		case "duplicate_always":
			appendDuplicateBash()
		case "duplicate_bad_user1":
			if subject == "user_1" {
				appendDuplicateBash()
				break
			}
			appendFinal("Healthy account completed the request.")
		case "native_request_decision_recover":
			if strings.Contains(lastMessage, "The previous attempt called Capy built-in tool request_decision") {
				appendFinal("Recovered without calling request_decision.")
				break
			}
			appendNativeTool("request_decision", map[string]any{"key": "x", "title": "x", "context": "x"})
		case "native_report_feedback":
			appendNativeTool("report_feedback", map[string]any{"title": "x", "body": "x"})
		case "native_execute":
			appendNativeTool("execute", map[string]any{"code": `return "noop"`, "description": "No-op placeholder"})
		case "native_execute_recover":
			if strings.Contains(lastMessage, "The previous attempt called Capy native tool execute") {
				appendFinal("Recovered without calling execute.")
				break
			}
			appendNativeTool("execute", map[string]any{"code": `return "noop"`, "description": "No-op placeholder"})
		case "end_turn_text":
			text := "Normal end_turn answer."
			if assistantText != "" {
				text = assistantText
			}
			appendAssistant([]any{
				map[string]any{"id": "b1", "type": "text", "text": text},
			}, "end_turn")
		case "tool_use_without_calls":
			appendAssistant([]any{
				map[string]any{"id": "b1", "type": "text", "text": "I will use a tool."},
			}, "tool_use")
		case "tool_use_without_calls_recover":
			if strings.Contains(lastMessage, "stopped for tool use but did not return any tool call") {
				appendAssistant([]any{
					map[string]any{"id": "b1", "type": "text", "text": "Recovered with a normal answer."},
				}, "end_turn")
				break
			}
			appendAssistant([]any{
				map[string]any{"id": "b1", "type": "text", "text": "I will use a tool."},
			}, "tool_use")
		case "model_unavailable_bad_user1":
			if subject == "user_1" {
				items = append(items, map[string]any{
					"id": "evt_2", "jamId": "jam_1", "kind": "error", "state": "failed",
					"payload":   map[string]any{"code": "model_unavailable", "message": "Model unavailable", "retryable": true},
					"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
				})
				break
			}
			appendFinal("Healthy account completed the request.")
		case "device_offline_bad_user1":
			if subject == "user_1" {
				items = append(items, map[string]any{
					"id": "evt_2", "jamId": "jam_1", "kind": "error", "state": "failed",
					"payload":   map[string]any{"code": "device_offline", "message": "device is offline", "retryable": true},
					"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
				})
				break
			}
			appendFinal("Healthy account completed the request.")
		case "native_wait":
			if fakeJWTSubject(r) == "user_1" {
				items = append(items, map[string]any{
					"id": "evt_2", "jamId": "jam_1", "kind": "assistant", "state": "committed",
					"payload": map[string]any{
						"blocks": []any{
							map[string]any{"id": "b1", "type": "tool_use", "toolName": "wait", "args": map[string]any{"ids": []any{"op:lease"}, "timeout_seconds": 5}},
						},
						"stopReason": "tool_use",
						"usage":      map[string]any{"inputTokens": 10, "outputTokens": 5, "cacheReadTokens": 0, "reasoningTokens": 0},
					},
					"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
				})
				break
			}
			fallthrough
		default:
			if emptyUser1 && fakeJWTSubject(r) == "user_1" {
				items = append(items, map[string]any{
					"id": "evt_2", "jamId": "jam_1", "kind": "assistant", "state": "committed",
					"payload": map[string]any{
						"blocks": []any{}, "stopReason": "end_turn",
						"usage": map[string]any{"inputTokens": 0, "outputTokens": 0, "cacheReadTokens": 0, "reasoningTokens": 0},
					},
					"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
				})
				break
			}
			text := "HELLO"
			if assistantText != "" {
				text = assistantText
			}
			if hasPerUserText {
				text = perUserText
			}
			items = append(items, map[string]any{
				"id": "evt_2", "jamId": "jam_1", "kind": "assistant", "state": "committed",
				"payload": map[string]any{
					"blocks": []any{
						map[string]any{"id": "b1", "type": "thinking", "text": "thinking..."},
						map[string]any{"id": "b2", "type": "tool_use", "toolName": "message_user", "args": map[string]any{"state": "final", "text": text}},
					},
					"stopReason": "tool_use",
					"usage": map[string]any{
						"inputTokens": 10, "outputTokens": 5, "cacheReadTokens": 2, "reasoningTokens": 3,
					},
				},
				"createdAt": time.Now().UTC().Add(time.Millisecond).Format(time.RFC3339Nano),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	})
	apiMux.HandleFunc("/app/orgs/org_1/jams/jam_1", func(w http.ResponseWriter, r *http.Request) {
		env.mu.Lock()
		mode := env.eventMode
		env.mu.Unlock()
		if mode == "hang" {
			writeJSON(w, http.StatusOK, map[string]any{"id": "jam_1", "status": "running", "runStatus": "running"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": "jam_1", "status": "idle", "runStatus": "idle"})
	})
	apiMux.HandleFunc("/app/orgs/org_1/jams/jam_1/interrupt", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{})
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
	return env
}

func fakeJWT(expiresAt time.Time) string {
	return fakeJWTFor("user_1", expiresAt)
}

func fakeJWTFor(subject string, expiresAt time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]any{"exp": expiresAt.Unix(), "sub": subject})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func fakeJWTSubject(request *http.Request) string {
	header := strings.TrimSpace(request.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(header[7:]), ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Subject string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Subject
}

func (e *fakeCapyEnv) setEventMode(mode string) {
	e.mu.Lock()
	e.eventMode = mode
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setAssistantText(text string) {
	e.mu.Lock()
	e.assistantText = text
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setAssistantTextForUser(userID, text string) {
	e.mu.Lock()
	e.assistantTextByUser[userID] = text
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setSuspendUser1(suspend bool) {
	e.mu.Lock()
	e.suspendUser1 = suspend
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setQuotaUser1(quota bool) {
	e.mu.Lock()
	e.quotaUser1 = quota
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setRateLimitUser1(rateLimit bool) {
	e.mu.Lock()
	e.rateLimitUser1 = rateLimit
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setPaymentRequiredUser1(paymentRequired bool) {
	e.mu.Lock()
	e.paymentRequiredUser1 = paymentRequired
	e.mu.Unlock()
}

func (e *fakeCapyEnv) setEmptyUser1(empty bool) {
	e.mu.Lock()
	e.emptyUser1 = empty
	e.mu.Unlock()
}

func (e *fakeCapyEnv) lastJamPayload() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.jamPayloads) == 0 {
		return nil
	}
	return e.jamPayloads[len(e.jamPayloads)-1]
}

func (e *fakeCapyEnv) importAccount() AccountView {
	return e.importAccountWithCookie("test-cookie")
}

func (e *fakeCapyEnv) importAccountWithCookie(cookie string) AccountView {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": "Test Account", "cookie": cookie})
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
	if view.Status != "active" || view.OrgID != "org_1" || len(view.Models) != 2 || len(view.Devices) != 1 {
		e.t.Fatalf("unexpected imported account: %+v", view)
	}
	return view
}

func (e *fakeCapyEnv) proxyRequest(path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	recorder := httptest.NewRecorder()
	e.proxy.HandleRequest(recorder, request, APIKey{ID: "key_1", Name: "test-key"})
	return recorder
}

func TestConfigDefaultsUseCapyAndPort9487(t *testing.T) {
	dir := t.TempDir()
	config, err := NewConfigManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	snapshot := config.Snapshot()
	if snapshot.ListenAddress != ":9487" {
		t.Fatalf("listen address = %q, want :9487", snapshot.ListenAddress)
	}
	if snapshot.CapyAPIBaseURL != "https://api.capy.ai" || snapshot.ClerkAPIBaseURL != "https://clerk.capy.ai" {
		t.Fatalf("unexpected Capy endpoints: %q %q", snapshot.CapyAPIBaseURL, snapshot.ClerkAPIBaseURL)
	}
	if len(snapshot.CapyClientID) < 16 || len(snapshot.CapyClientID) > 64 {
		t.Fatalf("capy client id = %q", snapshot.CapyClientID)
	}
	if !strings.Contains(snapshot.SystemPrompt, "Capy") || !strings.Contains(snapshot.SystemPrompt, "{model}") {
		t.Fatalf("unexpected system prompt: %q", snapshot.SystemPrompt)
	}
	if snapshot.ProxyURL != "" || snapshot.CloudOnly {
		t.Fatalf("unexpected proxy/cloud defaults: %q %v", snapshot.ProxyURL, snapshot.CloudOnly)
	}
	if snapshot.AdminPassword != "" {
		t.Fatalf("default admin password should be empty: %q", snapshot.AdminPassword)
	}
	if !devicePoolEnabled(snapshot.Config) || snapshot.DevicePoolSize != 3 || snapshot.DeviceImage != defaultDeviceImage {
		t.Fatalf("unexpected device pool defaults: %+v", snapshot.Config)
	}
	updated := snapshot.Config
	updated.ProxyURL = "not a url"
	if err := config.Update(updated); err == nil {
		t.Fatal("invalid proxy_url was accepted")
	}
	updated.ProxyURL = "http://127.0.0.1:7897"
	updated.CapyClientID = "short"
	if err := config.Update(updated); err == nil {
		t.Fatal("short capy_client_id was accepted")
	}
}

func TestStoreEncryptsCapyCredentialsAndHashesAPIKeys(t *testing.T) {
	env := newFakeCapyEnv(t)
	view, err := env.store.ImportAccountCredentials(Account{
		Name: "Encrypted", Enabled: true, User: UserInfo{ID: "user_enc", Email: "enc@example.com"},
	}, "secret-client-cookie", "secret-session-id")
	if err != nil {
		t.Fatalf("ImportAccountCredentials: %v", err)
	}
	account, cookie, session, err := env.store.Account(view.ID)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account.User.ID != "user_enc" || cookie != "secret-client-cookie" || session != "secret-session-id" {
		t.Fatalf("unexpected decrypted credentials: %+v %q %q", account.User, cookie, session)
	}
	keyView, secret, err := env.store.CreateAPIKeyWithRouting("key", nil, nil, 0, 0, RouteStrategyFill)
	if err != nil {
		t.Fatalf("CreateAPIKeyWithRouting: %v", err)
	}
	if _, ok := env.store.AuthenticateAPIKey(secret); !ok {
		t.Fatal("API key secret did not authenticate")
	}
	if keyView.Prefix == "" || keyView.Prefix == secret {
		t.Fatalf("unexpected API key prefix: %q", keyView.Prefix)
	}
	keys := env.store.APIKeys()
	if len(keys) != 1 || keys[0].Secret != secret {
		t.Fatalf("API key secret was not stored for re-copy: %+v", keys)
	}
	if err := env.store.SetAccountLoginPassword(view.ID, "login-secret"); err != nil {
		t.Fatalf("SetAccountLoginPassword: %v", err)
	}
	if password, err := env.store.AccountLoginPassword(view.ID); err != nil || password != "login-secret" {
		t.Fatalf("AccountLoginPassword = %q, %v", password, err)
	}
	if err := env.store.SetAccountProxy(view.ID, "http://127.0.0.1:8888"); err != nil {
		t.Fatalf("SetAccountProxy: %v", err)
	}
	if proxy, err := env.store.AccountProxy(view.ID); err != nil || proxy != "http://127.0.0.1:8888" {
		t.Fatalf("AccountProxy = %q, %v", proxy, err)
	}
	if override := proxyFromContext(withProxyOverride(context.Background(), "http://127.0.0.1:9999")); override != "http://127.0.0.1:9999" {
		t.Fatalf("proxy override = %q", override)
	}
	if _, err := normalizeProxyURL("ftp://127.0.0.1:21"); err == nil {
		t.Fatal("invalid proxy scheme was accepted")
	}
	data, err := os.ReadFile(env.config.Snapshot().DataPath)
	if err != nil {
		t.Fatalf("read database: %v", err)
	}
	for _, forbidden := range []string{"secret-client-cookie", "secret-session-id", secret, "login-secret", "127.0.0.1:8888"} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatalf("database contains plaintext secret %q", forbidden)
		}
	}
}

func TestAdminPasswordFirstTimeSetup(t *testing.T) {
	env := newFakeCapyEnv(t)
	if snapshot := env.config.Snapshot(); snapshot.AdminPassword != "" {
		t.Fatalf("default admin password should be empty: %q", snapshot.AdminPassword)
	}
	auth := NewAdminAuth(env.config)
	statusRecorder := httptest.NewRecorder()
	auth.HandleStatus(statusRecorder, httptest.NewRequest(http.MethodGet, "/api/auth/status", nil))
	if statusRecorder.Code != http.StatusOK || !strings.Contains(statusRecorder.Body.String(), `"setup_required":true`) {
		t.Fatalf("unexpected initial auth status: %d %s", statusRecorder.Code, statusRecorder.Body.String())
	}
	loginRecorder := httptest.NewRecorder()
	auth.HandleLogin(loginRecorder, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"password":"capy2api"}`)))
	if loginRecorder.Code != http.StatusConflict {
		t.Fatalf("login before setup status = %d, want 409", loginRecorder.Code)
	}
	setupRecorder := httptest.NewRecorder()
	auth.HandleSetup(setupRecorder, httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(`{"password":"new-secret-123"}`)))
	if setupRecorder.Code != http.StatusOK {
		t.Fatalf("setup status = %d, body = %s", setupRecorder.Code, setupRecorder.Body.String())
	}
	stored := env.config.Snapshot().AdminPassword
	if stored == "" || stored == "new-secret-123" || !adminPasswordMatches(stored, "new-secret-123") {
		t.Fatalf("admin password was not hashed after setup")
	}
	if adminPasswordMatches(stored, "capy2api") {
		t.Fatal("old default password still matches")
	}
	cookies := setupRecorder.Result().Cookies()
	authRequest := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
	for _, cookie := range cookies {
		authRequest.AddCookie(cookie)
	}
	authenticatedRecorder := httptest.NewRecorder()
	auth.HandleStatus(authenticatedRecorder, authRequest)
	if !strings.Contains(authenticatedRecorder.Body.String(), `"authenticated":true`) || !strings.Contains(authenticatedRecorder.Body.String(), `"setup_required":false`) {
		t.Fatalf("unexpected post-setup auth status: %s", authenticatedRecorder.Body.String())
	}
	secondSetup := httptest.NewRecorder()
	auth.HandleSetup(secondSetup, httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(`{"password":"another-secret"}`)))
	if secondSetup.Code != http.StatusConflict {
		t.Fatalf("second setup status = %d, want 409", secondSetup.Code)
	}
	loginRecorder = httptest.NewRecorder()
	auth.HandleLogin(loginRecorder, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"password":"new-secret-123"}`)))
	if loginRecorder.Code != http.StatusOK {
		t.Fatalf("login after setup status = %d, body = %s", loginRecorder.Code, loginRecorder.Body.String())
	}
}

func TestAdminSessionPersistsAcrossRestart(t *testing.T) {
	env := newFakeCapyEnv(t)
	auth := NewAdminAuth(env.config, env.store)
	setupRecorder := httptest.NewRecorder()
	auth.HandleSetup(setupRecorder, httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(`{"password":"persist-secret-123"}`)))
	if setupRecorder.Code != http.StatusOK {
		t.Fatalf("setup status = %d, body = %s", setupRecorder.Code, setupRecorder.Body.String())
	}
	cookies := setupRecorder.Result().Cookies()
	if len(cookies) == 0 || cookies[0].MaxAge != int((24*time.Hour).Seconds()) {
		t.Fatalf("unexpected session cookie: %+v", cookies)
	}
	restarted := NewAdminAuth(env.config, env.store)
	statusRequest := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
	for _, cookie := range cookies {
		statusRequest.AddCookie(cookie)
	}
	statusRecorder := httptest.NewRecorder()
	restarted.HandleStatus(statusRecorder, statusRequest)
	if !strings.Contains(statusRecorder.Body.String(), `"authenticated":true`) {
		t.Fatalf("session did not survive restart: %s", statusRecorder.Body.String())
	}
	logoutRecorder := httptest.NewRecorder()
	logoutRequest := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	for _, cookie := range cookies {
		logoutRequest.AddCookie(cookie)
	}
	restarted.HandleLogout(logoutRecorder, logoutRequest)
	afterLogout := NewAdminAuth(env.config, env.store)
	afterRequest := httptest.NewRequest(http.MethodGet, "/api/auth/status", nil)
	for _, cookie := range cookies {
		afterRequest.AddCookie(cookie)
	}
	afterRecorder := httptest.NewRecorder()
	afterLogout.HandleStatus(afterRecorder, afterRequest)
	if !strings.Contains(afterRecorder.Body.String(), `"authenticated":false`) {
		t.Fatalf("logout did not revoke persisted session: %s", afterRecorder.Body.String())
	}
}

func TestDeleteBannedAccountsOnly(t *testing.T) {
	env := newFakeCapyEnv(t)
	views := make([]AccountView, 0, 4)
	for _, status := range []string{"active", "banned", "suspended", "error"} {
		view, err := env.store.ImportAccountCredentials(Account{
			Name: status, Enabled: true, Status: status, User: UserInfo{ID: "user_" + status, Email: status + "@example.com"},
		}, "cookie-"+status, "")
		if err != nil {
			t.Fatalf("import %s: %v", status, err)
		}
		views = append(views, view)
	}
	for index, status := range []string{"active", "banned", "suspended", "error"} {
		_, _ = env.store.UpdateAccount(views[index].ID, func(account *Account) error {
			account.Status = status
			if status == "error" {
				account.LastError = "boom"
			}
			return nil
		})
	}
	recorder := httptest.NewRecorder()
	env.handler.HandleBannedAccountsDelete(recorder, httptest.NewRequest(http.MethodDelete, "/api/accounts/banned", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("delete banned status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if got := env.store.Accounts(); len(got) != 2 {
		t.Fatalf("remaining accounts = %d, want 2", len(got))
	}
	for _, account := range env.store.Accounts() {
		if account.Status == "banned" || account.Status == "suspended" {
			t.Fatalf("banned account was not deleted: %+v", account)
		}
	}
}

func TestLoginImportSyncAndAccountLifecycle(t *testing.T) {
	env := newFakeCapyEnv(t)
	view := env.importAccount()
	if view.User.Email != "test@example.com" || view.User.Name != "Test User" {
		t.Fatalf("unexpected user: %+v", view.User)
	}
	if view.Billing == nil || view.Billing.Balance == nil || view.Usage == nil || len(view.Usage.ByRoute) != 1 {
		t.Fatalf("billing/usage not synced: %+v", view)
	}

	badRequest := httptest.NewRequest(http.MethodPost, "/api/accounts/login-import", strings.NewReader(`{"cookie":"bad-cookie"}`))
	badRecorder := httptest.NewRecorder()
	env.handler.HandleAccountLoginImport(badRecorder, badRequest)
	if badRecorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid login import status = %d, body = %s", badRecorder.Code, badRecorder.Body.String())
	}

	updateRequest := httptest.NewRequest(http.MethodPatch, "/api/accounts/"+view.ID, strings.NewReader(`{"enabled":false,"note":"paused note"}`))
	updateRequest.SetPathValue("id", view.ID)
	updateRecorder := httptest.NewRecorder()
	env.handler.HandleAccountUpdate(updateRecorder, updateRequest)
	if updateRecorder.Code != http.StatusOK {
		t.Fatalf("update status = %d, body = %s", updateRecorder.Code, updateRecorder.Body.String())
	}
	var updated AccountView
	_ = json.Unmarshal(updateRecorder.Body.Bytes(), &updated)
	if updated.Enabled || updated.Status != "paused" || updated.Note != "paused note" {
		t.Fatalf("unexpected updated account: %+v", updated)
	}

	syncRequest := httptest.NewRequest(http.MethodPost, "/api/accounts/"+view.ID+"/sync", nil)
	syncRequest.SetPathValue("id", view.ID)
	syncRecorder := httptest.NewRecorder()
	env.handler.HandleAccountSync(syncRecorder, syncRequest)
	if syncRecorder.Code != http.StatusOK {
		t.Fatalf("sync status = %d, body = %s", syncRecorder.Code, syncRecorder.Body.String())
	}

	exportRequest := httptest.NewRequest(http.MethodGet, "/api/accounts/export", nil)
	exportRecorder := httptest.NewRecorder()
	env.handler.HandleAccountCredentialExport(exportRecorder, exportRequest)
	if exportRecorder.Code != http.StatusOK {
		t.Fatalf("export status = %d", exportRecorder.Code)
	}
	var bundle accountCredentialBundle
	if err := json.Unmarshal(exportRecorder.Body.Bytes(), &bundle); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if bundle.Version != 2 || len(bundle.Accounts) != 1 || bundle.Accounts[0].Credentials.ClientCookie != "test-cookie" {
		t.Fatalf("unexpected export bundle: %+v", bundle)
	}
	importBody, _ := json.Marshal(bundle)
	importRequest := httptest.NewRequest(http.MethodPost, "/api/accounts/import", bytes.NewReader(importBody))
	importRecorder := httptest.NewRecorder()
	env.handler.HandleAccountCredentialImport(importRecorder, importRequest)
	if importRecorder.Code != http.StatusOK {
		t.Fatalf("import status = %d, body = %s", importRecorder.Code, importRecorder.Body.String())
	}
	var importResult accountCredentialImportResponse
	_ = json.Unmarshal(importRecorder.Body.Bytes(), &importResult)
	if importResult.Imported != 1 || len(importResult.Errors) != 0 || len(env.store.Accounts()) != 1 {
		t.Fatalf("unexpected import result: %+v accounts=%d", importResult, len(env.store.Accounts()))
	}

	_, _ = env.store.UpdateAccount(view.ID, func(account *Account) error {
		account.Status = "error"
		account.LastError = "boom"
		return nil
	})
	deleteRequest := httptest.NewRequest(http.MethodDelete, "/api/accounts/errors", nil)
	deleteRecorder := httptest.NewRecorder()
	env.handler.HandleErrorAccountsDelete(deleteRecorder, deleteRequest)
	if deleteRecorder.Code != http.StatusOK || len(env.store.Accounts()) != 0 {
		t.Fatalf("delete error accounts failed: %d %s", deleteRecorder.Code, deleteRecorder.Body.String())
	}
}

func TestHandleInactiveAccountsDelete(t *testing.T) {
	env := newFakeCapyEnv(t)
	importAccount := func(email string) AccountView {
		view, err := env.store.ImportAccountCredentials(Account{
			Name: email, Enabled: true, User: UserInfo{ID: "user_" + email, Email: email},
		}, "cookie-"+email, "")
		if err != nil {
			t.Fatalf("import %s: %v", email, err)
		}
		if _, err := env.store.UpdateAccount(view.ID, func(account *Account) error {
			account.Status = "active"
			account.OrgID = "org_1"
			return nil
		}); err != nil {
			t.Fatalf("update %s: %v", email, err)
		}
		return view
	}
	active := importAccount("active@example.com")
	paused := importAccount("paused@example.com")
	errorAccount := importAccount("error@example.com")
	if _, err := env.store.UpdateAccount(paused.ID, func(account *Account) error {
		account.Enabled = false
		account.Status = "active"
		return nil
	}); err != nil {
		t.Fatalf("pause account: %v", err)
	}
	if _, err := env.store.UpdateAccount(errorAccount.ID, func(account *Account) error {
		account.Status = "error"
		account.LastError = "boom"
		return nil
	}); err != nil {
		t.Fatalf("error account: %v", err)
	}
	badRequest := httptest.NewRequest(http.MethodDelete, "/api/accounts/cleanup", nil)
	badRecorder := httptest.NewRecorder()
	env.handler.HandleInactiveAccountsDelete(badRecorder, badRequest)
	if badRecorder.Code != http.StatusBadRequest {
		t.Fatalf("cleanup without selection status = %d, want 400", badRecorder.Code)
	}
	pausedRequest := httptest.NewRequest(http.MethodDelete, "/api/accounts/cleanup?paused=1", nil)
	pausedRecorder := httptest.NewRecorder()
	env.handler.HandleInactiveAccountsDelete(pausedRecorder, pausedRequest)
	if pausedRecorder.Code != http.StatusOK {
		t.Fatalf("cleanup paused status = %d, body = %s", pausedRecorder.Code, pausedRecorder.Body.String())
	}
	remaining := map[string]bool{}
	for _, account := range env.store.Accounts() {
		remaining[account.ID] = true
	}
	if remaining[paused.ID] || !remaining[active.ID] || !remaining[errorAccount.ID] {
		t.Fatalf("cleanup paused remaining = %v", remaining)
	}
	errorRequest := httptest.NewRequest(http.MethodDelete, "/api/accounts/cleanup?error=1", nil)
	errorRecorder := httptest.NewRecorder()
	env.handler.HandleInactiveAccountsDelete(errorRecorder, errorRequest)
	if errorRecorder.Code != http.StatusOK {
		t.Fatalf("cleanup error status = %d, body = %s", errorRecorder.Code, errorRecorder.Body.String())
	}
	remaining = map[string]bool{}
	for _, account := range env.store.Accounts() {
		remaining[account.ID] = true
	}
	if remaining[errorAccount.ID] || !remaining[active.ID] || len(remaining) != 1 {
		t.Fatalf("cleanup error remaining = %v", remaining)
	}
}

func TestProxyChatCompletionsNonStreamingAndStreaming(t *testing.T) {
	env := newFakeCapyEnv(t)
	account := env.importAccount()

	recorder := env.proxyRequest("/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, testAdsModel))
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var completion struct {
		Object  string `json:"object"`
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			TotalTokens      int64 `json:"total_tokens"`
			PromptDetails    struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CompletionDetails struct {
				ReasoningTokens int64 `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &completion); err != nil {
		t.Fatalf("decode chat completion: %v", err)
	}
	if completion.Object != "chat.completion" || len(completion.Choices) != 1 {
		t.Fatalf("unexpected completion: %+v", completion)
	}
	if completion.Choices[0].Message.Content != "HELLO" || completion.Choices[0].Message.ReasoningContent != "thinking..." {
		t.Fatalf("unexpected message: %+v", completion.Choices[0].Message)
	}
	if completion.Choices[0].FinishReason != "stop" {
		t.Fatalf("finish reason = %q", completion.Choices[0].FinishReason)
	}
	if completion.Usage.PromptTokens != 10 || completion.Usage.CompletionTokens != 5 || completion.Usage.TotalTokens != 15 {
		t.Fatalf("unexpected usage: %+v", completion.Usage)
	}
	if completion.Usage.PromptDetails.CachedTokens != 2 || completion.Usage.CompletionDetails.ReasoningTokens != 3 {
		t.Fatalf("unexpected usage details: %+v", completion.Usage)
	}
	payload := env.lastJamPayload()
	if payload == nil {
		t.Fatal("jam payload was not captured")
	}
	if payload["message"] != "hi" {
		t.Fatalf("jam message = %v", payload["message"])
	}
	model, _ := payload["model"].(map[string]any)
	if model["modelId"] != testAdsModel || model["reasoningMode"] != "max" {
		t.Fatalf("unexpected jam model: %+v", model)
	}
	device, _ := payload["device"].(map[string]any)
	if device["deviceId"] != "device_1" {
		t.Fatalf("unexpected jam device: %+v", device)
	}
	workspace, _ := device["workspace"].(map[string]any)
	if workspace["kind"] != "worktree" {
		t.Fatalf("unexpected jam workspace: %+v", workspace)
	}

	records := env.store.UsageRecords()
	if len(records) != 1 || records[0].Status != http.StatusOK || records[0].Model != testAdsModel || records[0].AccountID != account.ID {
		t.Fatalf("unexpected usage records: %+v", records)
	}
	if records[0].InputTokens != 10 || records[0].OutputTokens != 5 || records[0].CachedTokens != 2 || records[0].ReasoningTokens != 3 {
		t.Fatalf("unexpected recorded tokens: %+v", records[0])
	}

	streamRecorder := env.proxyRequest("/v1/chat/completions", fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, testAdsModel))
	if streamRecorder.Code != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", streamRecorder.Code, streamRecorder.Body.String())
	}
	if contentType := streamRecorder.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		t.Fatalf("stream content type = %q", contentType)
	}
	streamBody := streamRecorder.Body.String()
	for _, expected := range []string{`"reasoning_content":"thinking..."`, `"content":"HELLO"`, `"finish_reason":"stop"`, `"usage":`, "data: [DONE]"} {
		if !strings.Contains(streamBody, expected) {
			t.Fatalf("stream body missing %q:\n%s", expected, streamBody)
		}
	}
}

func TestProxyResponsesAndErrorMapping(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()

	recorder := env.proxyRequest("/v1/responses", fmt.Sprintf(`{"model":%q,"input":"hi"}`, testAdsModel))
	if recorder.Code != http.StatusOK {
		t.Fatalf("responses status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get(responsesFallbackHeader); got != "chat-completions" {
		t.Fatalf("responses compat header = %q", got)
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode responses: %v", err)
	}
	if response["object"] != "response" || response["status"] != "completed" {
		t.Fatalf("unexpected responses envelope: %+v", response)
	}
	output, _ := response["output"].([]any)
	var message map[string]any
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		if item["type"] == "message" {
			message = item
			break
		}
	}
	if message == nil {
		t.Fatalf("unexpected responses output: %+v", output)
	}
	content, _ := message["content"].([]any)
	part, _ := content[0].(map[string]any)
	if part["text"] != "HELLO" {
		t.Fatalf("unexpected responses text: %+v", part)
	}

	streamRecorder := env.proxyRequest("/v1/responses", fmt.Sprintf(`{"model":%q,"input":"hi","stream":true}`, testAdsModel))
	if streamRecorder.Code != http.StatusOK {
		t.Fatalf("responses stream status = %d, body = %s", streamRecorder.Code, streamRecorder.Body.String())
	}
	streamBody := streamRecorder.Body.String()
	for _, expected := range []string{"event: response.created", "event: response.output_text.delta", `"delta":"HELLO"`, "event: response.completed"} {
		if !strings.Contains(streamBody, expected) {
			t.Fatalf("responses stream missing %q:\n%s", expected, streamBody)
		}
	}

	cases := []struct {
		mode   string
		status int
		code   string
	}{
		{"insufficient_credits", http.StatusTooManyRequests, "insufficient_quota"},
		{"region_unsupported", http.StatusForbidden, "region_unsupported"},
		{"model_rejected", http.StatusBadRequest, "model_not_found"},
	}
	for _, testCase := range cases {
		for _, account := range env.store.Accounts() {
			_, _ = env.store.UpdateAccount(account.ID, func(stored *Account) error {
				stored.Enabled = true
				stored.Status = "active"
				stored.LastError = ""
				return nil
			})
		}
		env.setEventMode(testCase.mode)
		errorRecorder := env.proxyRequest("/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, testAdsModel))
		if errorRecorder.Code != testCase.status {
			t.Fatalf("%s status = %d, want %d, body = %s", testCase.mode, errorRecorder.Code, testCase.status, errorRecorder.Body.String())
		}
		var errorBody struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(errorRecorder.Body.Bytes(), &errorBody)
		if errorBody.Error.Code != testCase.code {
			t.Fatalf("%s error code = %q, want %q", testCase.mode, errorBody.Error.Code, testCase.code)
		}
		if testCase.mode == "insufficient_credits" {
			for _, account := range env.store.Accounts() {
				if account.Status != "quota_exhausted" || account.Enabled {
					t.Fatalf("insufficient_credits account = %+v, want quota_exhausted and disabled", account)
				}
			}
		}
	}

	env.setEventMode("ok")
	unsupported := env.proxyRequest("/v1/completions", `{"model":"x","prompt":"hi"}`)
	if unsupported.Code != http.StatusBadRequest || !strings.Contains(unsupported.Body.String(), "unsupported_endpoint") {
		t.Fatalf("unsupported endpoint response: %d %s", unsupported.Code, unsupported.Body.String())
	}
}

func TestProxyModelsAndSettingsHandlers(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()

	modelsRecorder := httptest.NewRecorder()
	env.proxy.HandleModels(modelsRecorder, httptest.NewRequest(http.MethodGet, "/v1/models", nil), APIKey{ID: "key_1"})
	if modelsRecorder.Code != http.StatusOK {
		t.Fatalf("models status = %d", modelsRecorder.Code)
	}
	var modelsResponse struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(modelsRecorder.Body.Bytes(), &modelsResponse)
	if len(modelsResponse.Data) != 1 || modelsResponse.Data[0].ID != testAdsModel {
		t.Fatalf("unexpected /v1/models data: %+v", modelsResponse.Data)
	}

	catalogRecorder := httptest.NewRecorder()
	env.handler.HandleModels(catalogRecorder, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	var catalog struct {
		Data []ModelView `json:"data"`
	}
	_ = json.Unmarshal(catalogRecorder.Body.Bytes(), &catalog)
	if len(catalog.Data) != 2 || catalog.Data[0].ContextWindow == 0 || len(catalog.Data[0].Efforts) == 0 {
		t.Fatalf("unexpected catalog: %+v", catalog.Data)
	}
	if !catalog.Data[0].Free || !catalog.Data[0].Enabled || catalog.Data[0].Upstream != testAdsModel {
		t.Fatalf("free model should be enabled and listed first: %+v", catalog.Data)
	}
	if catalog.Data[1].Free || catalog.Data[1].Enabled {
		t.Fatalf("paid model should be disabled by default: %+v", catalog.Data)
	}

	settingsRecorder := httptest.NewRecorder()
	handleGetSettings(env.config)(settingsRecorder, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if settingsRecorder.Code != http.StatusOK || !strings.Contains(settingsRecorder.Body.String(), `"capy_api_base_url"`) {
		t.Fatalf("get settings: %d %s", settingsRecorder.Code, settingsRecorder.Body.String())
	}
	updateRequest := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"proxy_url":"http://127.0.0.1:7897","cloud_only":true,"capy_device_id":"device_1","request_timeout_seconds":30}`))
	updateRecorder := httptest.NewRecorder()
	handleUpdateSettings(env.config)(updateRecorder, updateRequest)
	if updateRecorder.Code != http.StatusOK {
		t.Fatalf("update settings: %d %s", updateRecorder.Code, updateRecorder.Body.String())
	}
	snapshot := env.config.Snapshot()
	if snapshot.ProxyURL != "http://127.0.0.1:7897" || !snapshot.CloudOnly || snapshot.CapyDeviceID != "device_1" || snapshot.RequestTimeoutSecs != 30 {
		t.Fatalf("settings not updated: %+v", snapshot.Config)
	}
}

func TestDashboardAuditAndModelSettings(t *testing.T) {
	env := newFakeCapyEnv(t)
	account := env.importAccount()
	keyView, _, err := env.store.CreateAPIKeyWithRouting("key", nil, nil, 0, 0, RouteStrategyFill)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	if err := env.store.RecordUsage(UsageRecord{
		ID: "req_1", Timestamp: time.Now().UTC(), Method: http.MethodPost, Path: "/v1/chat/completions",
		Model: testAdsModel, UpstreamModel: testAdsModel, AccountID: account.ID, APIKeyID: keyView.ID,
		Status: http.StatusOK, LatencyMS: 100, InputTokens: 10, OutputTokens: 5,
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	dashboardRecorder := httptest.NewRecorder()
	env.handler.HandleDashboard(dashboardRecorder, httptest.NewRequest(http.MethodGet, "/api/dashboard?range=24h", nil))
	if dashboardRecorder.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d", dashboardRecorder.Code)
	}
	var dashboard dashboardResponse
	_ = json.Unmarshal(dashboardRecorder.Body.Bytes(), &dashboard)
	if dashboard.Summary.Requests != 1 || dashboard.Summary.TotalTokens != 15 || dashboard.Summary.ActiveAccounts != 1 || dashboard.Summary.ActiveKeys != 1 {
		t.Fatalf("unexpected dashboard summary: %+v", dashboard.Summary)
	}
	auditRecorder := httptest.NewRecorder()
	env.handler.HandleAudits(auditRecorder, httptest.NewRequest(http.MethodGet, "/api/audit?q=HELLO", nil))
	if auditRecorder.Code != http.StatusOK {
		t.Fatalf("audit status = %d", auditRecorder.Code)
	}
	auditRecorder = httptest.NewRecorder()
	env.handler.HandleAudits(auditRecorder, httptest.NewRequest(http.MethodGet, "/api/audit?q=Test", nil))
	var auditList auditListResponse
	_ = json.Unmarshal(auditRecorder.Body.Bytes(), &auditList)
	if auditList.Total != 1 || auditList.Items[0].AccountName != "Test Account" || auditList.Items[0].KeyName != "key" {
		t.Fatalf("unexpected audit list: %+v", auditList)
	}

	settingRequest := httptest.NewRequest(http.MethodPut, "/api/models/settings", strings.NewReader(fmt.Sprintf(`{"upstream":%q,"alias":"ads-alias","enabled":true}`, testAdsModel)))
	settingRecorder := httptest.NewRecorder()
	env.handler.HandleModelSetting(settingRecorder, settingRequest)
	if settingRecorder.Code != http.StatusOK {
		t.Fatalf("model setting status = %d, body = %s", settingRecorder.Code, settingRecorder.Body.String())
	}
	catalog := env.models.Catalog()
	found := false
	for _, model := range catalog {
		if model.Upstream == testAdsModel && model.Alias == "ads-alias" {
			found = true
		}
	}
	if !found {
		t.Fatalf("model alias not applied: %+v", catalog)
	}
	deleteRequest := httptest.NewRequest(http.MethodDelete, "/api/models/settings", strings.NewReader(fmt.Sprintf(`{"upstream":%q}`, testAdsModel)))
	deleteRecorder := httptest.NewRecorder()
	env.handler.HandleDeleteModel(deleteRecorder, deleteRequest)
	if deleteRecorder.Code != http.StatusNoContent {
		t.Fatalf("delete model setting status = %d", deleteRecorder.Code)
	}
}

func TestResponsesCompatAndReleaseHelpers(t *testing.T) {
	payload := map[string]json.RawMessage{
		"model": json.RawMessage(`"test-model"`),
		"input": json.RawMessage(`"hello"`),
	}
	converted, context, err := responsesRequestToChat(payload)
	if err != nil {
		t.Fatalf("responsesRequestToChat: %v", err)
	}
	if context == nil || !strings.Contains(string(converted), `"messages"`) {
		t.Fatalf("unexpected conversion: %s", converted)
	}
	if !semanticVersionLess("1.2.3", "1.2.4") || semanticVersionLess("1.2.4", "1.2.3") || semanticVersionLess("1.2.3", "1.2.3") {
		t.Fatal("semantic version comparison failed")
	}
	if got := releaseAPIURL("https://github.com/ThanatosXingYu/Capy2Api"); got != "https://api.github.com/repos/ThanatosXingYu/Capy2Api/releases/latest" {
		t.Fatalf("releaseAPIURL = %q", got)
	}
	if got := releaseAPIURL("https://example.com/repo"); got != "" {
		t.Fatalf("releaseAPIURL non-github = %q", got)
	}
}

func TestTransientSyncErrorKeepsAccountActive(t *testing.T) {
	env := newFakeCapyEnv(t)
	view := env.importAccount()
	applyAccountSyncError(env.store, view.ID, fmt.Errorf("proxyconnect tcp: dial tcp 127.0.0.1:7897: connect: connection refused"))
	account, _, _, err := env.store.Account(view.ID)
	if err != nil {
		t.Fatalf("account: %v", err)
	}
	if account.Status != "active" || !account.Enabled {
		t.Fatalf("transient sync error changed account state: status=%q enabled=%v", account.Status, account.Enabled)
	}
	if !strings.Contains(account.LastError, "connection refused") {
		t.Fatalf("transient sync error was not recorded: %q", account.LastError)
	}
	if _, err := env.store.UpdateAccount(view.ID, func(stored *Account) error {
		stored.Status = "syncing"
		return nil
	}); err != nil {
		t.Fatalf("set syncing: %v", err)
	}
	applyAccountSyncError(env.store, view.ID, fmt.Errorf("proxyconnect tcp: dial tcp 127.0.0.1:7897: connect: connection refused"))
	account, _, _, err = env.store.Account(view.ID)
	if err != nil {
		t.Fatalf("account after syncing transient error: %v", err)
	}
	if account.Status != "active" {
		t.Fatalf("syncing account stayed %q after transient error, want active", account.Status)
	}
	applyAccountSyncError(env.store, view.ID, &capyAPIError{Status: http.StatusForbidden, Code: "capy/AccountSuspended", Message: "Account suspended"})
	account, _, _, err = env.store.Account(view.ID)
	if err != nil {
		t.Fatalf("account after suspended: %v", err)
	}
	if account.Status != "banned" {
		t.Fatalf("suspended sync error status = %q, want banned", account.Status)
	}
}
