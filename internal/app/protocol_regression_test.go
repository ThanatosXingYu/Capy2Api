package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"
)

func bashToolMap() map[string]any {
	return map[string]any{
		"type": "function", "name": "Bash", "description": "Run a shell command",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string"},
			},
			"required": []any{"command"},
		},
	}
}

func readToolMap() map[string]any {
	return map[string]any{
		"type": "function", "name": "Read", "description": "Read a file",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file_path": map[string]any{"type": "string"},
			},
			"required": []any{"file_path"},
		},
	}
}

func responseFunctionCalls(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode response: %v body=%s", err, string(body))
	}
	output, _ := response["output"].([]any)
	calls := make([]map[string]any, 0, len(output))
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		if item["type"] == "function_call" {
			calls = append(calls, item)
		}
	}
	return calls
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &logs
}

func TestNativeTransferFilesVerifyCopyAndInvalid(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	tools := []map[string]any{bashToolMap()}

	env.setEventMode("native_transfer_verify")
	recorder := env.proxyRequest("/v1/responses", stressResponsesBody(testAdsModel, tools, "verify /tmp/a", false, "auto"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("verify status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	calls := responseFunctionCalls(t, recorder.Body.Bytes())
	if len(calls) != 1 || calls[0]["name"] != "Bash" {
		t.Fatalf("verify calls = %+v", calls)
	}
	var verifyArgs map[string]any
	if err := json.Unmarshal([]byte(calls[0]["arguments"].(string)), &verifyArgs); err != nil {
		t.Fatalf("verify args: %v", err)
	}
	verifyCommand, _ := verifyArgs["command"].(string)
	if strings.HasPrefix(verifyCommand, "test -e ") || !strings.Contains(verifyCommand, "echo 'exists: /tmp/a'") || !strings.Contains(verifyCommand, "echo 'not exists: /tmp/a'") {
		t.Fatalf("verify command = %q, want explicit exists/not exists output", verifyCommand)
	}

	env.setEventMode("native_transfer_copy")
	recorder = env.proxyRequest("/v1/responses", stressResponsesBody(testAdsModel, tools, "copy /tmp/a to /tmp/b", false, "auto"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("copy status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	calls = responseFunctionCalls(t, recorder.Body.Bytes())
	if len(calls) != 1 || calls[0]["name"] != "Bash" {
		t.Fatalf("copy calls = %+v", calls)
	}
	var copyArgs map[string]any
	if err := json.Unmarshal([]byte(calls[0]["arguments"].(string)), &copyArgs); err != nil {
		t.Fatalf("copy args: %v", err)
	}
	copyCommand, _ := copyArgs["command"].(string)
	if !strings.Contains(copyCommand, "cp -r") || !strings.Contains(copyCommand, "echo 'copied:") {
		t.Fatalf("copy command = %q", copyCommand)
	}

	env.setEventMode("native_transfer_invalid")
	recorder = env.proxyRequest("/v1/responses", stressResponsesBody(testAdsModel, tools, "transfer", false, "auto"))
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "native_tool_arguments_invalid") {
		t.Fatalf("invalid status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "from.path and to.path") {
		t.Fatalf("invalid transfer_files error missing detail: %s", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) {
		t.Fatalf("invalid transfer_files must not send Bash to client: %s", recorder.Body.String())
	}
	account := env.store.Accounts()[0]
	snapshot := env.proxy.Health().AccountSnapshot(account.ID)
	if snapshot.Failure != 1 {
		t.Fatalf("invalid conversion retries should record one failure per request: %+v", snapshot)
	}
}

func TestNativeTransferFilesVerifyNoTestELoop50(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("native_transfer_verify_recover")
	tools := []map[string]any{bashToolMap()}
	command := `if [ -e '/tmp/a'; then echo 'exists: /tmp/a'; else echo 'not exists: /tmp/a'; fi`
	priorArgs := string(mustStressJSON(map[string]any{"command": command}))
	input := []any{
		map[string]any{"role": "user", "content": "verify /tmp/a"},
		map[string]any{"type": "function_call", "call_id": "call_1", "name": "Bash", "arguments": priorArgs},
		map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "exists: /tmp/a"},
		map[string]any{"role": "user", "content": "continue"},
	}
	body := stressResponsesBody(testAdsModel, tools, input, false, "auto")
	for index := 0; index < 50; index++ {
		recorder := env.proxyRequest("/v1/responses", body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("round %d status = %d, body = %s", index, recorder.Code, recorder.Body.String())
		}
		responseBody := recorder.Body.String()
		if !strings.Contains(responseBody, "Transfer verification already has a result.") {
			t.Fatalf("round %d did not recover from duplicate transfer_files: %s", index, responseBody)
		}
		if strings.Contains(responseBody, `"type":"function_call"`) || strings.Contains(responseBody, "test -e") {
			t.Fatalf("round %d sent repeated Bash/test -e to client: %s", index, responseBody)
		}
	}
}

func TestDuplicateToolCallRecoversWithout502(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("duplicate_recover")
	body := fmt.Sprintf(`{"model":%q,"input":[{"role":"user","content":"Run touch"},{"type":"function_call","call_id":"call_1","name":"Bash","arguments":"{\"command\":\"touch /tmp/capy-marker\"}"},{"type":"function_call_output","call_id":"call_1","output":"done"},{"role":"user","content":"Now answer."}],"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testBashTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "Recovered after duplicate tool call.") {
		t.Fatalf("duplicate recovery missing final text: %s", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) || strings.Contains(recorder.Body.String(), "duplicate_tool_call") {
		t.Fatalf("duplicate recovery must not resend Bash or return protocol error: %s", recorder.Body.String())
	}
	env.mu.Lock()
	payloads := append([]map[string]any(nil), env.jamPayloads...)
	env.mu.Unlock()
	if len(payloads) < 2 {
		t.Fatalf("expected continuation retry, got %d jam attempts", len(payloads))
	}
	secondMessage, _ := payloads[1]["message"].(string)
	if !strings.Contains(secondMessage, "already has result: done") || !strings.Contains(secondMessage, "Do not call the same tool") {
		t.Fatalf("retry prompt did not include existing result:\n%s", secondMessage)
	}
}

func TestDuplicateToolCallFinalNot502(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("duplicate_always")
	logs := captureLogs(t)
	body := fmt.Sprintf(`{"model":%q,"input":[{"role":"user","content":"Run touch"},{"type":"function_call","call_id":"call_1","name":"Bash","arguments":"{\"command\":\"touch /tmp/capy-marker\"}"},{"type":"function_call_output","call_id":"call_1","output":"done"},{"role":"user","content":"Now answer."}],"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testBashTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "duplicate_tool_call") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) {
		t.Fatalf("duplicate final must not send Bash to client: %s", recorder.Body.String())
	}
	account := env.store.Accounts()[0]
	snapshot := env.proxy.Health().AccountSnapshot(account.ID)
	if snapshot.Failure == 0 || snapshot.ProtocolError == 0 {
		t.Fatalf("duplicate protocol errors should count toward health: %+v", snapshot)
	}
	if !strings.Contains(logs.String(), "duplicate_tool_call_final") {
		t.Fatalf("missing duplicate_tool_call_final log: %s", logs.String())
	}
}

func TestDuplicateBadAccountIsolatedAcross50Requests(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setEventMode("duplicate_bad_user1")
	body := fmt.Sprintf(`{"model":%q,"input":[{"role":"user","content":"Run touch"},{"type":"function_call","call_id":"call_1","name":"Bash","arguments":"{\"command\":\"touch /tmp/capy-marker\"}"},{"type":"function_call_output","call_id":"call_1","output":"done"},{"role":"user","content":"Now answer."}],"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testBashTool)
	for index := 0; index < 50; index++ {
		recorder := env.proxyRequest("/v1/responses", body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("round %d status = %d, body = %s", index, recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), "Healthy account completed the request.") {
			t.Fatalf("round %d did not use healthy account: %s", index, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), `"type":"function_call"`) {
			t.Fatalf("round %d leaked duplicate Bash call: %s", index, recorder.Body.String())
		}
	}
	firstHealth := env.proxy.Health().AccountSnapshot(first.ID)
	secondHealth := env.proxy.Health().AccountSnapshot(second.ID)
	if firstHealth.Failure == 0 || firstHealth.ProtocolError == 0 {
		t.Fatalf("bad account should record protocol failures: %+v", firstHealth)
	}
	if secondHealth.Success < 50 {
		t.Fatalf("healthy account should serve the batch: %+v", secondHealth)
	}
	env.mu.Lock()
	firstJams := env.jamCountByUser["user_1"]
	secondJams := env.jamCountByUser["user_2"]
	env.mu.Unlock()
	if firstJams > 2 || secondJams < 48 {
		t.Fatalf("bad account was not isolated: user_1 jams=%d user_2 jams=%d", firstJams, secondJams)
	}
	routes, err := env.models.ResolveCandidatesWithStrategy(testAdsModel, APIKey{ID: "key_router"}, RouteStrategyRoundRobin)
	if err != nil {
		t.Fatalf("ResolveCandidatesWithStrategy: %v", err)
	}
	if len(routes) == 0 || routes[0].Account.ID != second.ID {
		t.Fatalf("router did not prefer healthy account: %+v", routes)
	}
}

func TestBuiltinRequestDecisionRecoverable(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("native_request_decision_recover")
	logs := captureLogs(t)
	body := stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "decide", false, "auto")
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Recovered without calling request_decision.") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) {
		t.Fatalf("built-in request_decision leaked to client: %s", recorder.Body.String())
	}
	logText := logs.String()
	if !strings.Contains(logText, "native_tool_use_rejected") || !strings.Contains(logText, "tool=request_decision") {
		t.Fatalf("missing built-in rejection log: %s", logText)
	}
	if strings.Contains(logText, "native_tool_use_ignored") || strings.Contains(logText, "request was completed without calling it") {
		t.Fatalf("unexpected ignored/fake completion log: %s", logText)
	}
}

func TestBuiltinReportFeedbackUnrecoverable(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("native_report_feedback")
	logs := captureLogs(t)
	body := stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "feedback", false, "auto")
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "model_called_builtin_tool") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "was not executed") {
		t.Fatalf("built-in rejection should state it was not executed: %s", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) || strings.Contains(recorder.Body.String(), "request was completed without calling it") {
		t.Fatalf("built-in report_feedback leaked or faked completion: %s", recorder.Body.String())
	}
	if !strings.Contains(logs.String(), "native_tool_use_rejected") || !strings.Contains(logs.String(), "tool=report_feedback") {
		t.Fatalf("missing built-in rejection log: %s", logs.String())
	}
}

func TestBuiltinExecuteUnprovidedAndRecoverable(t *testing.T) {
	unprovided := newFakeCapyEnv(t)
	unprovided.importAccountWithCookie("test-cookie")
	unprovided.setEventMode("native_execute")
	body := stressResponsesBody(testAdsModel, []map[string]any{readToolMap()}, "execute", false, "auto")
	recorder := unprovided.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "model_called_builtin_tool") {
		t.Fatalf("unprovided execute status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) || strings.Contains(recorder.Body.String(), "request was completed without calling it") {
		t.Fatalf("unprovided execute leaked or faked completion: %s", recorder.Body.String())
	}

	recoverable := newFakeCapyEnv(t)
	recoverable.importAccountWithCookie("test-cookie")
	recoverable.setEventMode("native_execute_recover")
	logs := captureLogs(t)
	body = stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "execute", false, "auto")
	recorder = recoverable.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Recovered without calling execute.") {
		t.Fatalf("recoverable execute status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"type":"function_call"`) || strings.Contains(recorder.Body.String(), `"type":"function_call"`) {
		t.Fatalf("recoverable execute leaked a tool call: %s", recorder.Body.String())
	}
	if !strings.Contains(logs.String(), "native_tool_arguments_invalid") || !strings.Contains(logs.String(), "tool=execute") || !strings.Contains(logs.String(), "reason=conversion_failed") {
		t.Fatalf("missing execute conversion failure log: %s", logs.String())
	}
}

func TestToolUseWithoutToolCallsNotSilent(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("tool_use_without_calls")
	logs := captureLogs(t)
	body := stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "use a tool", false, "auto")
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "tool_use_without_tool_calls") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `"status":"completed"`) {
		t.Fatalf("tool_use without tool_calls must not complete silently: %s", recorder.Body.String())
	}
	if !strings.Contains(logs.String(), "tool_use_without_tool_calls") {
		t.Fatalf("missing tool_use_without_tool_calls log: %s", logs.String())
	}
}

func TestToolUseWithoutToolCallsRecoverable(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("tool_use_without_calls_recover")
	body := stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "use a tool", false, "auto")
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Recovered with a normal answer.") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	env.mu.Lock()
	attempts := len(env.jamPayloads)
	env.mu.Unlock()
	if attempts < 2 {
		t.Fatalf("expected tool_use retry, got %d jam attempts", attempts)
	}
}

func TestNormalEndTurnTextUnaffected(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	env.setEventMode("end_turn_text")
	body := stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "answer", false, "auto")
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Normal end_turn answer.") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "tool_use_without_tool_calls") {
		t.Fatalf("normal end_turn answer was treated as protocol error: %s", recorder.Body.String())
	}
}

func TestNoProgressTimeoutConfigurable(t *testing.T) {
	oldTimeout := capyNoProgressTimeout
	capyNoProgressTimeout = 180 * time.Second
	t.Cleanup(func() { capyNoProgressTimeout = oldTimeout })

	env := newFakeCapyEnv(t)
	env.importAccountWithCookie("test-cookie")
	if got := env.proxy.noProgressTimeout(); got != 180*time.Second {
		t.Fatalf("default noProgressTimeout = %s, want 180s", got)
	}
	updated := env.config.Snapshot().Config
	updated.NoProgressTimeoutSecs = 10
	if err := env.config.Update(updated); err != nil {
		t.Fatalf("config.Update: %v", err)
	}
	if got := env.proxy.noProgressTimeout(); got != 10*time.Second {
		t.Fatalf("configured noProgressTimeout = %s, want 10s", got)
	}
	invalid := env.config.Snapshot().Config
	invalid.NoProgressTimeoutSecs = 5
	if err := env.config.Update(invalid); err == nil {
		t.Fatal("no_progress_timeout_seconds below 10 should be rejected")
	}

	t.Setenv("CAPY2API_NO_PROGRESS_TIMEOUT_MS", "2500")
	capyNoProgressTimeout = 180 * time.Second
	applyConcurrencyEnv()
	if capyNoProgressTimeout != 2500*time.Millisecond {
		t.Fatalf("env no-progress timeout = %s, want 2.5s", capyNoProgressTimeout)
	}
}

func TestAccountHealthPercentilesAndIsolationCodes(t *testing.T) {
	withAccountHealthVars(t, 3, 1, 4, true, 2, 2, 40*time.Millisecond, 200*time.Millisecond)
	tracker := NewAccountHealthTracker()
	for _, latency := range []float64{100, 200, 300, 400, 500} {
		tracker.RecordSuccess("acc_1", 10, latency)
	}
	for _, code := range []string{"device_offline", "upstream_timeout", "upstream_idle_timeout", "model_unavailable", "duplicate_tool_call"} {
		tracker.RecordFailure("acc_1", code, 0, 1000)
	}
	snapshot := tracker.AccountSnapshot("acc_1")
	if snapshot.Success != 5 || snapshot.Failure != 5 || snapshot.ErrorRate != 0.5 {
		t.Fatalf("unexpected health counts: %+v", snapshot)
	}
	if snapshot.P99LatencyMS != 1000 || snapshot.MaxLatencyMS != 1000 {
		t.Fatalf("unexpected latency percentiles: %+v", snapshot)
	}
	if snapshot.ConsecutiveFailures != 5 || snapshot.ConsecutiveProtocolErrors != 1 || snapshot.Timeout != 3 {
		t.Fatalf("unexpected consecutive counters: %+v", snapshot)
	}
	if tracker.Allow("acc_1") {
		t.Fatal("repeated protocol/model/timeout failures should isolate account")
	}
	for _, code := range []string{"duplicate_tool_call", "invalid_tool_continuation", "model_unavailable", "device_offline", "tool_use_without_tool_calls", "native_tool_arguments_invalid", "model_called_builtin_tool"} {
		if !isAccountHealthFailureCode(code) {
			t.Fatalf("%s should count toward account health", code)
		}
	}
}

func TestDuplicateProtocolErrorCoolsAndSwitchesAccount(t *testing.T) {
	withAccountHealthVars(t, 3, 1, 4, true, 2, 2, time.Minute, time.Minute)
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.proxy.Health().RecordFailure(first.ID, "duplicate_tool_call", 0, 100)
	env.proxy.Health().RecordFailure(first.ID, "duplicate_tool_call", 0, 100)
	if env.proxy.Health().Allow(first.ID) {
		t.Fatal("account with consecutive duplicate protocol errors should be isolated")
	}
	routes, err := env.models.ResolveCandidates(testAdsModel, APIKey{ID: "key_router"})
	if err != nil {
		t.Fatalf("ResolveCandidates: %v", err)
	}
	if len(routes) != 1 || routes[0].Account.ID != second.ID {
		t.Fatalf("routes = %+v, want only healthy account %s", routes, second.ID)
	}
}

func TestModelAndDeviceErrorsIsolateBadAccountAcross50Requests(t *testing.T) {
	for _, mode := range []string{"model_unavailable_bad_user1", "device_offline_bad_user1"} {
		t.Run(mode, func(t *testing.T) {
			env := newFakeCapyEnv(t)
			first := env.importAccountWithCookie("test-cookie")
			second := env.importAccountWithCookie("test-cookie-2")
			env.setEventMode(mode)
			body := stressResponsesBody(testAdsModel, []map[string]any{bashToolMap()}, "hello", false, "auto")
			for index := 0; index < 50; index++ {
				recorder := env.proxyRequest("/v1/responses", body)
				if recorder.Code != http.StatusOK {
					t.Fatalf("round %d status = %d, body = %s", index, recorder.Code, recorder.Body.String())
				}
				if !strings.Contains(recorder.Body.String(), "Healthy account completed the request.") {
					t.Fatalf("round %d did not use healthy account: %s", index, recorder.Body.String())
				}
			}
			firstHealth := env.proxy.Health().AccountSnapshot(first.ID)
			secondHealth := env.proxy.Health().AccountSnapshot(second.ID)
			if firstHealth.Failure == 0 {
				t.Fatalf("bad account should record failure: %+v", firstHealth)
			}
			if secondHealth.Success < 50 {
				t.Fatalf("healthy account should serve the batch: %+v", secondHealth)
			}
			env.mu.Lock()
			firstJams := env.jamCountByUser["user_1"]
			secondJams := env.jamCountByUser["user_2"]
			env.mu.Unlock()
			if firstJams > 2 || secondJams < 48 {
				t.Fatalf("bad account was not isolated: user_1 jams=%d user_2 jams=%d", firstJams, secondJams)
			}
		})
	}
}

func TestDuplicateReadOnlyTransferFilesVerifyReturnsExistingResult(t *testing.T) {
	env := newFakeCapyEnv(t)
	account := env.importAccountWithCookie("test-cookie")
	env.setEventMode("native_transfer_verify")
	tools := []map[string]any{bashToolMap()}
	command := `if [ -e '/tmp/a'; then echo 'exists: /tmp/a'; else echo 'not exists: /tmp/a'; fi`
	priorArgs := string(mustStressJSON(map[string]any{"command": command}))
	input := []any{
		map[string]any{"role": "user", "content": "verify /tmp/a"},
		map[string]any{"type": "function_call", "call_id": "call_1", "name": "Bash", "arguments": priorArgs},
		map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "exists: /tmp/a"},
		map[string]any{"role": "user", "content": "continue"},
	}
	body := stressResponsesBody(testAdsModel, tools, input, false, "auto")
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	responseBody := recorder.Body.String()
	if !strings.Contains(responseBody, "exists: /tmp/a") {
		t.Fatalf("read-only duplicate final missing existing result: %s", responseBody)
	}
	if strings.Contains(responseBody, `"type":"function_call"`) || strings.Contains(responseBody, "test -e") {
		t.Fatalf("read-only duplicate final must not resend Bash: %s", responseBody)
	}
	snapshot := env.proxy.Health().AccountSnapshot(account.ID)
	if snapshot.Failure != 0 || snapshot.ProtocolError != 0 {
		t.Fatalf("read-only duplicate should not count as account failure: %+v", snapshot)
	}
}

func TestNativeExecutePlainCodeMapsToBash(t *testing.T) {
	spec := &toolCallingSpec{Tools: []chatToolDefinition{{
		Name:       "Bash",
		Parameters: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"description":{"type":"string"}},"required":["command"]}`),
	}}}
	block := capyBlock{ToolName: "execute", Args: json.RawMessage(`{"code":"ls -la /tmp","description":"list /tmp"}`)}
	call, ok := nativeToolCallToClientCall(block, spec)
	if !ok || call.Function.Name != "Bash" {
		t.Fatalf("execute plain code conversion = %+v, ok=%v", call, ok)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		t.Fatalf("decode args: %v", err)
	}
	if args["command"] != "ls -la /tmp" || args["description"] != "list /tmp" {
		t.Fatalf("execute plain code args = %+v", args)
	}
}
