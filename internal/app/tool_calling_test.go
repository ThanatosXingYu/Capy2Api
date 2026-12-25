package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testWeatherTool = `{"type":"function","name":"get_weather","description":"Get weather for a city","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}`

func TestResponsesToolsConversionAndPrompt(t *testing.T) {
	payload := map[string]json.RawMessage{
		"model":               json.RawMessage(`"test-model"`),
		"input":               json.RawMessage(`"What is the weather in Shanghai?"`),
		"tools":               json.RawMessage(`[` + testWeatherTool + `]`),
		"tool_choice":         json.RawMessage(`"auto"`),
		"parallel_tool_calls": json.RawMessage(`true`),
		"store":               json.RawMessage(`false`),
	}
	converted, _, err := responsesRequestToChat(payload)
	if err != nil {
		t.Fatalf("responsesRequestToChat: %v", err)
	}
	var chat map[string]json.RawMessage
	if err := json.Unmarshal(converted, &chat); err != nil {
		t.Fatalf("decode chat payload: %v", err)
	}
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(chat["tools"], &tools); err != nil {
		t.Fatalf("decode tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Type != "function" || tools[0].Function.Name != "get_weather" || len(tools[0].Function.Parameters) == 0 {
		t.Fatalf("unexpected converted tools: %+v", tools)
	}
	spec, err := extractToolCallingSpec(chat)
	if err != nil {
		t.Fatalf("extractToolCallingSpec: %v", err)
	}
	if spec == nil || len(spec.Tools) != 1 || spec.Tools[0].Name != "get_weather" || !spec.ParallelToolCalls || spec.ToolChoice != "auto" {
		t.Fatalf("unexpected tool spec: %+v", spec)
	}
	instructions := buildToolInstructions(spec)
	if !strings.Contains(instructions, "get_weather") || !strings.Contains(instructions, "tool_calls") {
		t.Fatalf("tool instructions missing tool protocol: %s", instructions)
	}
	prompt, err := buildCapyPromptWithTools(chat["messages"], "", instructions)
	if err != nil {
		t.Fatalf("buildCapyPromptWithTools: %v", err)
	}
	if !strings.Contains(prompt, "get_weather") || !strings.Contains(prompt, `"tool_calls"`) {
		t.Fatalf("prompt missing tool instructions: %s", prompt)
	}
}

func TestResponsesFunctionCallHistoryConversion(t *testing.T) {
	input := `[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Weather?"}]},
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"I should call get_weather"}],"content":[{"type":"reasoning_text","text":"Need weather data"}],"encrypted_content":"enc_abc"},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":22}"}
	]`
	var items []any
	if err := json.Unmarshal([]byte(input), &items); err != nil {
		t.Fatalf("decode input: %v", err)
	}
	messages, err := responsesItemsToMessages(items)
	if err != nil {
		t.Fatalf("responsesItemsToMessages: %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("unexpected message count: %d %#v", len(messages), messages)
	}
	reasoning, _ := messages[1].(map[string]any)
	reasoningText, _ := reasoning["reasoning_content"].(string)
	if !strings.Contains(reasoningText, "Need weather data") || !strings.Contains(reasoningText, "I should call get_weather") || reasoning["encrypted_content"] != "enc_abc" {
		t.Fatalf("reasoning not preserved: %#v", reasoning)
	}
	assistant, _ := messages[2].(map[string]any)
	calls, _ := assistant["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("assistant tool_calls missing: %#v", assistant)
	}
	call, _ := calls[0].(map[string]any)
	if call["id"] != "call_1" {
		t.Fatalf("tool call id not preserved: %#v", call)
	}
	toolMessage, _ := messages[3].(map[string]any)
	if toolMessage["role"] != "tool" || toolMessage["tool_call_id"] != "call_1" {
		t.Fatalf("tool result not paired: %#v", toolMessage)
	}
	encoded, _ := json.Marshal(messages)
	prompt, err := buildCapyPrompt(encoded, "")
	if err != nil {
		t.Fatalf("buildCapyPrompt: %v", err)
	}
	for _, expected := range []string{"Assistant reasoning: Need weather data", "Assistant encrypted reasoning: enc_abc", "Assistant tool call [call_1]: get_weather", "Tool result [call_1] (get_weather):"} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("prompt missing %q:\n%s", expected, prompt)
		}
	}
}

func TestParseToolCallsFromText(t *testing.T) {
	spec := &toolCallingSpec{
		Tools:             []chatToolDefinition{{Name: "get_weather"}, {Name: "get_time"}},
		ToolChoice:        "auto",
		ParallelToolCalls: true,
		AllowToolCalls:    true,
	}
	cases := []struct {
		name      string
		text      string
		wantCalls int
		wantError string
	}{
		{"pure json", `{"tool_calls":[{"name":"get_weather","arguments":{"city":"Shanghai"}}]}`, 1, ""},
		{"code fence", "```json\n{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\\\"Shanghai\\\"}\"}]}\n```", 1, ""},
		{"openai style", `{"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"}}]}`, 1, ""},
		{"parallel", `{"tool_calls":[{"name":"get_weather","arguments":{"city":"Shanghai"}},{"name":"get_time","arguments":{}}]}`, 2, ""},
		{"message_user wrapper", `{"tool_calls":[{"name":"message_user","arguments":{"state":"final","text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Shanghai\"}}]}"}}]}`, 1, ""},
		{"message_user plain text", `{"tool_calls":[{"name":"message_user","arguments":{"state":"final","text":"Hello"}}]}`, 0, ""},
		{"message_user empty text", `{"tool_calls":[{"name":"message_user","arguments":{"state":"final","text":""}}]}`, 0, ""},
		{"message_user mixed", `{"tool_calls":[{"name":"message_user","arguments":{"state":"final","text":"Calling tool"}},{"name":"get_weather","arguments":{"city":"Shanghai"}}]}`, 1, ""},
		{"message_user function wrapper", `{"tool_calls":[{"type":"function","function":{"name":"message_user","arguments":"{\"state\":\"final\",\"text\":\"{\\\"tool_calls\\\":[{\\\"name\\\":\\\"get_weather\\\",\\\"arguments\\\":{\\\"city\\\":\\\"Shanghai\\\"}}]}\"}"}}]}`, 1, ""},
		{"message_user bare", `{"name":"message_user","arguments":"{\"text\":\"{\\\"tool_calls\\\":[{\\\"name\\\":\\\"get_weather\\\",\\\"arguments\\\":{\\\"city\\\":\\\"Shanghai\\\"}}]}\"}","id":"call_1"}`, 1, ""},
		{"normal text", `The weather is sunny.`, 0, ""},
		{"invalid arguments", `{"tool_calls":[{"name":"get_weather","arguments":"not-json"}]}`, 0, "tool_call_arguments_invalid"},
		{"unknown tool", `{"tool_calls":[{"name":"unknown_tool","arguments":{}}]}`, 0, "tool_call_unknown_tool"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			calls, _, err := parseToolCallsFromText(testCase.text, spec)
			if testCase.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), testCase.wantError) {
					t.Fatalf("error = %v, want %s", err, testCase.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseToolCallsFromText: %v", err)
			}
			if len(calls) != testCase.wantCalls {
				t.Fatalf("calls = %d, want %d: %+v", len(calls), testCase.wantCalls, calls)
			}
			for _, call := range calls {
				if call.ID == "" || call.Function.Name == "" || !json.Valid([]byte(call.Function.Arguments)) {
					t.Fatalf("invalid tool call: %+v", call)
				}
			}
		})
	}
}

func TestResponsesNonStreamingToolCall(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText(`{"tool_calls":[{"id":"call_1","name":"get_weather","arguments":{"city":"Shanghai"}}]}`)
	body := fmt.Sprintf(`{"model":%q,"input":"What is the weather in Shanghai?","tools":[%s],"tool_choice":"auto","parallel_tool_calls":true,"store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	output, _ := response["output"].([]any)
	var functionCall map[string]any
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		if item["type"] == "function_call" {
			functionCall = item
			break
		}
	}
	if functionCall == nil {
		t.Fatalf("missing function_call output: %+v", output)
	}
	if functionCall["call_id"] != "call_1" || functionCall["name"] != "get_weather" || functionCall["arguments"] != `{"city":"Shanghai"}` {
		t.Fatalf("unexpected function_call: %+v", functionCall)
	}
	payload := env.lastJamPayload()
	message, _ := payload["message"].(string)
	if !strings.Contains(message, "get_weather") || !strings.Contains(message, `"tool_calls"`) {
		t.Fatalf("tools were not forwarded into the Capy prompt: %s", message)
	}
}

func TestResponsesStreamingToolCall(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText(`{"tool_calls":[{"id":"call_1","name":"get_weather","arguments":{"city":"Shanghai"}}]}`)
	body := fmt.Sprintf(`{"model":%q,"input":"What is the weather in Shanghai?","tools":[%s],"tool_choice":"auto","parallel_tool_calls":true,"stream":true,"store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	streamBody := recorder.Body.String()
	for _, expected := range []string{
		"event: response.output_item.added", `"type":"function_call"`,
		"event: response.function_call_arguments.delta", `"delta":"{\"city\":\"Shanghai\"}"`,
		"event: response.output_item.done", "event: response.completed",
		`"call_id":"call_1"`, `"name":"get_weather"`, `"arguments":"{\"city\":\"Shanghai\"}"`,
	} {
		if !strings.Contains(streamBody, expected) {
			t.Fatalf("stream missing %q:\n%s", expected, streamBody)
		}
	}
	if strings.Contains(streamBody, `"delta":"{\"tool_calls\"`) {
		t.Fatalf("tool-call JSON leaked as text delta:\n%s", streamBody)
	}
}

func TestResponsesToolResultRoundTrip(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText("It is sunny in Shanghai.")
	input := `[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Weather?"}]},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":22}"}
	]`
	body := fmt.Sprintf(`{"model":%q,"input":%s,"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, input, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	payload := env.lastJamPayload()
	message, _ := payload["message"].(string)
	for _, expected := range []string{"Assistant tool call [call_1]: get_weather", "Tool result [call_1] (get_weather):", `{"temp":22}`, "Do not repeat a function call"} {
		if !strings.Contains(message, expected) {
			t.Fatalf("prompt missing %q:\n%s", expected, message)
		}
	}
	protocolIndex := strings.LastIndex(message, "Function-calling protocol requested by the user:")
	toolCallIndex := strings.Index(message, "Assistant tool call")
	if protocolIndex < 0 || toolCallIndex < 0 || protocolIndex > toolCallIndex {
		t.Fatalf("tool instructions must be in the system section before tool history: %s", message)
	}
	if !strings.Contains(recorder.Body.String(), "It is sunny in Shanghai.") {
		t.Fatalf("final answer missing: %s", recorder.Body.String())
	}
}

func TestResponsesParallelToolCalls(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText(`{"tool_calls":[{"name":"get_weather","arguments":{"city":"Shanghai"}},{"name":"get_weather","arguments":{"city":"Beijing"}}]}`)
	body := fmt.Sprintf(`{"model":%q,"input":"Compare Shanghai and Beijing weather","tools":[%s],"tool_choice":"auto","parallel_tool_calls":true,"stream":true,"store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	streamBody := recorder.Body.String()
	if strings.Count(streamBody, `"type":"function_call"`) < 2 {
		t.Fatalf("expected two function_call items:\n%s", streamBody)
	}
	if !strings.Contains(streamBody, "Shanghai") || !strings.Contains(streamBody, "Beijing") {
		t.Fatalf("parallel arguments missing:\n%s", streamBody)
	}
}

func TestResponsesToolChoiceRequiredMissingToolCall(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText("I cannot call tools.")
	body := fmt.Sprintf(`{"model":%q,"input":"Call the weather tool","tools":[%s],"tool_choice":"required","store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "model_tools_unsupported") {
		t.Fatalf("missing model_tools_unsupported: %s", recorder.Body.String())
	}
}

func TestResponsesToolCallInvalidArguments(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText(`{"tool_calls":[{"name":"get_weather","arguments":"not-json"}]}`)
	body := fmt.Sprintf(`{"model":%q,"input":"Weather?","tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "tool_call_arguments_invalid") {
		t.Fatalf("missing tool_call_arguments_invalid: %s", recorder.Body.String())
	}
}

func TestResponsesContextLengthError(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setEventMode("context_length")
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "context_length_exceeded") {
		t.Fatalf("missing context_length_exceeded: %s", recorder.Body.String())
	}
}

func TestAccountRotationOnSuspendedAccount(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setSuspendUser1(true)
	env.setAssistantText("HELLO")
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("rotation did not reach the second account: %s", recorder.Body.String())
	}
	statusByID := map[string]string{}
	for _, account := range env.store.Accounts() {
		statusByID[account.ID] = account.Status
	}
	if statusByID[first.ID] != "banned" {
		t.Fatalf("first account status = %q, want banned", statusByID[first.ID])
	}
	if statusByID[second.ID] != "active" {
		t.Fatalf("second account status = %q, want active", statusByID[second.ID])
	}
}

func TestWorkingMessageFallback(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setEventMode("working_only")
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "WORKING") {
		t.Fatalf("working message was not used as fallback: %s", recorder.Body.String())
	}
}

func TestEmptyResponseRetriesNextAccount(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setEmptyUser1(true)
	env.setAssistantText("HELLO")
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("empty response did not retry the second account: %s", recorder.Body.String())
	}
	statusByID := map[string]string{}
	for _, account := range env.store.Accounts() {
		statusByID[account.ID] = account.Status
	}
	if statusByID[first.ID] != "active" {
		t.Fatalf("first account status = %q, want active after empty response", statusByID[first.ID])
	}
	if statusByID[second.ID] != "active" {
		t.Fatalf("second account status = %q, want active", statusByID[second.ID])
	}
}

func TestWorkingMessageToolCallFallback(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setEventMode("working_only")
	env.setAssistantText(`{"tool_calls":[{"name":"get_weather","arguments":{"city":"Shanghai"}}]}`)
	body := fmt.Sprintf(`{"model":%q,"input":"What is the weather in Shanghai?","tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	output, _ := response["output"].([]any)
	found := false
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		if item["type"] == "function_call" && item["name"] == "get_weather" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("working message tool call was not parsed: %s", recorder.Body.String())
	}
}

func TestAccountRotationOnQuotaError(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setQuotaUser1(true)
	env.setAssistantText("HELLO")
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("rotation did not reach the second account: %s", recorder.Body.String())
	}
	statusByID := map[string]string{}
	for _, account := range env.store.Accounts() {
		statusByID[account.ID] = account.Status
	}
	if statusByID[first.ID] != "quota_exhausted" {
		t.Fatalf("first account status = %q, want quota_exhausted after quota error", statusByID[first.ID])
	}
	if statusByID[second.ID] != "active" {
		t.Fatalf("second account status = %q, want active", statusByID[second.ID])
	}
	for _, account := range env.store.Accounts() {
		if account.ID == first.ID && account.Enabled {
			t.Fatalf("quota exhausted account must be disabled: %+v", account)
		}
	}
	before := len(env.jamPayloads)
	recorder = env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("second request failed: %d %s", recorder.Code, recorder.Body.String())
	}
	if len(env.jamPayloads) != before+1 {
		t.Fatalf("second request did not reach exactly one account: before=%d after=%d", before, len(env.jamPayloads))
	}
}

func TestResponsesToolChoiceAutoNotRequired(t *testing.T) {
	payload := map[string]json.RawMessage{
		"model":               json.RawMessage(`"test-model"`),
		"input":               json.RawMessage(`"hi"`),
		"tools":               json.RawMessage(`[` + testWeatherTool + `]`),
		"tool_choice":         json.RawMessage(`"auto"`),
		"parallel_tool_calls": json.RawMessage(`true`),
		"store":               json.RawMessage(`false`),
	}
	converted, _, err := responsesRequestToChat(payload)
	if err != nil {
		t.Fatalf("responsesRequestToChat: %v", err)
	}
	var chat map[string]json.RawMessage
	if err := json.Unmarshal(converted, &chat); err != nil {
		t.Fatalf("decode chat payload: %v", err)
	}
	spec, err := extractToolCallingSpec(chat)
	if err != nil {
		t.Fatalf("extractToolCallingSpec: %v", err)
	}
	if spec == nil || spec.ToolChoice != "auto" || spec.RequireToolCall {
		t.Fatalf("tool_choice auto was changed: %+v", spec)
	}
	instructions := buildToolInstructions(spec)
	if !strings.Contains(instructions, "Tool choice is auto") || strings.Contains(instructions, "tool_choice is required") {
		t.Fatalf("unexpected auto instructions: %s", instructions)
	}
	history := `[
		{"role":"user","content":"Weather?"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"{\"temp\":22}"}
	]`
	prompt, err := buildCapyPromptWithTools(json.RawMessage(history), "", instructions)
	if err != nil {
		t.Fatalf("buildCapyPromptWithTools: %v", err)
	}
	if strings.Contains(prompt, "IMPORTANT: tool_choice is required") {
		t.Fatalf("auto prompt contains required instruction: %s", prompt)
	}
	protocolIndex := strings.Index(prompt, "Function-calling protocol requested by the user:")
	toolResultIndex := strings.Index(prompt, "Tool result [call_1] (get_weather):")
	if protocolIndex < 0 || toolResultIndex < 0 || protocolIndex > toolResultIndex {
		t.Fatalf("tool instructions must precede tool history: %s", prompt)
	}
	if !strings.Contains(prompt, "Do not repeat a function call") {
		t.Fatalf("missing continuation hint: %s", prompt)
	}
}

func TestParseMessageUserTopLevelArray(t *testing.T) {
	spec := &toolCallingSpec{
		Tools:             []chatToolDefinition{{Name: "get_weather"}},
		ToolChoice:        "auto",
		ParallelToolCalls: true,
		AllowToolCalls:    true,
	}
	cases := []struct {
		name      string
		text      string
		wantCalls int
	}{
		{"top-level array", `[{"name":"message_user","arguments":{"state":"working","text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Shanghai\"}}]}"}}]`, 1},
		{"top-level array function wrapper", `[{"type":"function","function":{"name":"message_user","arguments":"{\"text\":\"{\\\"tool_calls\\\":[{\\\"name\\\":\\\"get_weather\\\",\\\"arguments\\\":{\\\"city\\\":\\\"Shanghai\\\"}}]}\"}"}}]`, 1},
		{"message_user key", `{"message_user":{"text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Shanghai\"}}]}"}}`, 1},
		{"tool_use input", `{"type":"tool_use","name":"message_user","input":{"text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Shanghai\"}}]}"}}`, 1},
		{"function_call key", `{"function_call":{"name":"get_weather","arguments":{"city":"Shanghai"}}}`, 1},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			calls, _, err := parseToolCallsFromText(testCase.text, spec)
			if err != nil {
				t.Fatalf("parseToolCallsFromText: %v", err)
			}
			if len(calls) != testCase.wantCalls {
				t.Fatalf("calls = %d, want %d: %+v", len(calls), testCase.wantCalls, calls)
			}
		})
	}
	noneSpec := *spec
	noneSpec.ToolChoice = "none"
	noneSpec.AllowToolCalls = false
	if _, _, err := parseToolCallsFromText(`[{"name":"message_user","arguments":{"text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{}}]}"}}]`, &noneSpec); err == nil || !strings.Contains(err.Error(), "tool_choice_violation") {
		t.Fatalf("tool_choice=none wrapper error = %v, want tool_choice_violation", err)
	}
	parallelOff := *spec
	parallelOff.ParallelToolCalls = false
	if _, _, err := parseToolCallsFromText(`[{"name":"message_user","arguments":{"text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{}},{\"name\":\"get_weather\",\"arguments\":{}}]}"}}]`, &parallelOff); err == nil || !strings.Contains(err.Error(), "parallel_tool_calls_disabled") {
		t.Fatalf("parallel_tool_calls=false wrapper error = %v, want parallel_tool_calls_disabled", err)
	}
}

func TestResponsesToolUnsupportedAccountExcluded(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	env.setAssistantTextForUser("user_1", "I cannot call tools.")
	body := fmt.Sprintf(`{"model":%q,"input":"Call the weather tool","tools":[%s],"tool_choice":"required","store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "model_tools_unsupported") {
		t.Fatalf("first request status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	for _, account := range env.store.Accounts() {
		if account.ID != first.ID {
			continue
		}
		if account.ToolCapable == nil || *account.ToolCapable {
			t.Fatalf("first account should be marked tool-unsupported: %+v", account)
		}
		if account.Status != "active" || !account.Enabled {
			t.Fatalf("tool-unsupported account should stay active for non-tool requests: %+v", account)
		}
	}
	recorder = env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "no_active_tool_capable_account") {
		t.Fatalf("second request status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	env.importAccountWithCookie("test-cookie-2")
	env.setAssistantTextForUser("user_2", `{"tool_calls":[{"name":"get_weather","arguments":{"city":"Shanghai"}}]}`)
	recorder = env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "get_weather") {
		t.Fatalf("third request status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestResponsesRetryPreservesToolHistory(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setQuotaUser1(true)
	env.setAssistantText("It is sunny in Shanghai.")
	input := `[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Weather?"}]},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":22}"}
	]`
	body := fmt.Sprintf(`{"model":%q,"input":%s,"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, input, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "It is sunny in Shanghai.") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	payload := env.lastJamPayload()
	message, _ := payload["message"].(string)
	for _, expected := range []string{"Assistant tool call [call_1]: get_weather", "Tool result [call_1] (get_weather):", `{"temp":22}`} {
		if !strings.Contains(message, expected) {
			t.Fatalf("retry prompt missing %q:\n%s", expected, message)
		}
	}
	statusByID := map[string]string{}
	for _, account := range env.store.Accounts() {
		statusByID[account.ID] = account.Status
	}
	if statusByID[first.ID] != "quota_exhausted" || statusByID[second.ID] != "active" {
		t.Fatalf("unexpected account statuses: %+v", statusByID)
	}
}

func TestResponsesNoProgressTimeout(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setEventMode("hang")
	oldTimeout, oldPoll := capyNoProgressTimeout, capyPollInterval
	capyNoProgressTimeout = 150 * time.Millisecond
	capyPollInterval = 20 * time.Millisecond
	t.Cleanup(func() {
		capyNoProgressTimeout = oldTimeout
		capyPollInterval = oldPoll
	})
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusGatewayTimeout || !strings.Contains(recorder.Body.String(), "upstream_timeout") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestResponsesStreamError(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setEventMode("stream_error")
	oldPoll := capyPollInterval
	capyPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { capyPollInterval = oldPoll })
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "upstream_stream_error") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestResponsesAllAccountsQuotaExhausted(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setQuotaUser1(true)
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	for attempt := 0; attempt < 2; attempt++ {
		recorder := env.proxyRequest("/v1/responses", body)
		if recorder.Code != http.StatusTooManyRequests || !strings.Contains(recorder.Body.String(), "insufficient_quota") {
			t.Fatalf("attempt %d status = %d, body = %s", attempt, recorder.Code, recorder.Body.String())
		}
	}
}

func TestResponsesRateLimitCooldown(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	env.importAccountWithCookie("test-cookie-2")
	env.setRateLimitUser1(true)
	env.setAssistantText("HELLO")
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var firstAfter AccountView
	for _, account := range env.store.Accounts() {
		if account.ID == first.ID {
			firstAfter = account
		}
	}
	if firstAfter.CooldownUntil == nil || !firstAfter.CooldownUntil.After(time.Now()) {
		t.Fatalf("first account should be in cooldown: %+v", firstAfter)
	}
	if firstAfter.Status != "active" || !firstAfter.Enabled {
		t.Fatalf("rate limited account should stay active and enabled: %+v", firstAfter)
	}
	before := firstAfter.RequestCount
	recorder = env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "HELLO") {
		t.Fatalf("second status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	for _, account := range env.store.Accounts() {
		if account.ID == first.ID && account.RequestCount != before {
			t.Fatalf("cooldown account was used again: before=%d after=%d", before, account.RequestCount)
		}
	}
}

func TestResponsesRetryPreservesToolHistoryOnSuspendedAccount(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setSuspendUser1(true)
	env.setAssistantText("It is sunny in Shanghai.")
	input := `[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Weather?"}]},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":22}"}
	]`
	body := fmt.Sprintf(`{"model":%q,"input":%s,"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, input, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "It is sunny in Shanghai.") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	payload := env.lastJamPayload()
	message, _ := payload["message"].(string)
	for _, expected := range []string{"Assistant tool call [call_1]: get_weather", "Tool result [call_1] (get_weather):", `{"temp":22}`} {
		if !strings.Contains(message, expected) {
			t.Fatalf("retry prompt missing %q:\n%s", expected, message)
		}
	}
	statusByID := map[string]string{}
	for _, account := range env.store.Accounts() {
		statusByID[account.ID] = account.Status
	}
	if statusByID[first.ID] != "banned" || statusByID[second.ID] != "active" {
		t.Fatalf("unexpected account statuses: %+v", statusByID)
	}
}

func TestAllAccountsEmptyResponse(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setEmptyUser1(true)
	body := fmt.Sprintf(`{"model":%q,"input":"hi","store":false}`, testAdsModel)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "empty_upstream_response") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestResponsesPaymentRequiredMarksQuotaExhausted(t *testing.T) {
	env := newFakeCapyEnv(t)
	first := env.importAccountWithCookie("test-cookie")
	second := env.importAccountWithCookie("test-cookie-2")
	env.setPaymentRequiredUser1(true)
	env.setAssistantText("It is sunny in Shanghai.")
	input := `[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Weather?"}]},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Shanghai\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":22}"}
	]`
	body := fmt.Sprintf(`{"model":%q,"input":%s,"tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, input, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "It is sunny in Shanghai.") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	payload := env.lastJamPayload()
	message, _ := payload["message"].(string)
	for _, expected := range []string{"Assistant tool call [call_1]: get_weather", "Tool result [call_1] (get_weather):", `{"temp":22}`} {
		if !strings.Contains(message, expected) {
			t.Fatalf("retry prompt missing %q:\n%s", expected, message)
		}
	}
	statusByID := map[string]string{}
	enabledByID := map[string]bool{}
	for _, account := range env.store.Accounts() {
		statusByID[account.ID] = account.Status
		enabledByID[account.ID] = account.Enabled
	}
	if statusByID[first.ID] != "quota_exhausted" || enabledByID[first.ID] {
		t.Fatalf("first account = status %q enabled %v, want quota_exhausted and disabled", statusByID[first.ID], enabledByID[first.ID])
	}
	if statusByID[second.ID] != "active" || !enabledByID[second.ID] {
		t.Fatalf("second account = status %q enabled %v, want active and enabled", statusByID[second.ID], enabledByID[second.ID])
	}
}

func TestResponsesMessageUserTopLevelArray(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText(`[{"name":"message_user","arguments":{"state":"working","text":"{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Shanghai\"}}]}"}}]`)
	body := fmt.Sprintf(`{"model":%q,"input":"Weather?","tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "tool_call_unknown_tool") {
		t.Fatalf("message_user wrapper was treated as unknown tool: %s", recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `"name":"get_weather"`) {
		t.Fatalf("message_user wrapper did not unwrap get_weather: %s", recorder.Body.String())
	}
}

func TestUnknownToolLogsRawResponse(t *testing.T) {
	env := newFakeCapyEnv(t)
	env.importAccount()
	env.setAssistantText(`{"tool_calls":[{"name":"unknown_tool","arguments":{}}]}`)
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	body := fmt.Sprintf(`{"model":%q,"input":"Weather?","tools":[%s],"tool_choice":"auto","store":false}`, testAdsModel, testWeatherTool)
	recorder := env.proxyRequest("/v1/responses", body)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "tool_call_unknown_tool") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	logText := logs.String()
	if !strings.Contains(logText, "tool_call_unknown_tool") || !strings.Contains(logText, "raw_upstream_response=") || !strings.Contains(logText, "unknown_tool") {
		t.Fatalf("unknown tool log missing raw response: %s", logText)
	}
}

func TestNativeToolArgumentsConvertToClientSchema(t *testing.T) {
	spec := &toolCallingSpec{Tools: []chatToolDefinition{
		{Name: "Read", Parameters: json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"},"offset":{"type":"number"},"limit":{"type":"number"}},"required":["file_path"]}`)},
		{Name: "Write", Parameters: json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"},"content":{"type":"string"}},"required":["file_path","content"]}`)},
		{Name: "Edit", Parameters: json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["file_path","old_string","new_string"]}`)},
		{Name: "Bash", Parameters: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"description":{"type":"string"}},"required":["command"]}`)},
	}}
	cases := []struct {
		name     string
		block    capyBlock
		wantTool string
		wantArgs map[string]any
	}{
		{
			name:     "read path to file_path",
			block:    capyBlock{ToolName: "read", Args: json.RawMessage(`{"path":"/app/data/tasks/92/i70080/screenshot.png","offset":10,"limit":20}`)},
			wantTool: "Read",
			wantArgs: map[string]any{"file_path": "/app/data/tasks/92/i70080/screenshot.png", "offset": float64(10), "limit": float64(20)},
		},
		{
			name:     "read file_path passthrough",
			block:    capyBlock{ToolName: "read", Args: json.RawMessage(`{"file_path":"/tmp/example.png"}`)},
			wantTool: "Read",
			wantArgs: map[string]any{"file_path": "/tmp/example.png"},
		},
		{
			name:     "write path to file_path",
			block:    capyBlock{ToolName: "write", Args: json.RawMessage(`{"path":"/tmp/out.txt","content":"hello"}`)},
			wantTool: "Write",
			wantArgs: map[string]any{"file_path": "/tmp/out.txt", "content": "hello"},
		},
		{
			name:     "edit old_text new_text",
			block:    capyBlock{ToolName: "edit", Args: json.RawMessage(`{"path":"/tmp/out.txt","old_text":"hello","new_text":"world","replace_all":true}`)},
			wantTool: "Edit",
			wantArgs: map[string]any{"file_path": "/tmp/out.txt", "old_string": "hello", "new_string": "world", "replace_all": true},
		},
		{
			name:     "bash command",
			block:    capyBlock{ToolName: "bash", Args: json.RawMessage(`{"command":"echo hi","description":"test"}`)},
			wantTool: "Bash",
			wantArgs: map[string]any{"command": "echo hi", "description": "test"},
		},
		{
			name:     "bash cmd alias",
			block:    capyBlock{ToolName: "bash", Args: json.RawMessage(`{"cmd":"echo hi"}`)},
			wantTool: "Bash",
			wantArgs: map[string]any{"command": "echo hi"},
		},
	}
	for _, testCase := range cases {
		calls, ok := nativeToolCallToClientCalls(testCase.block, spec)
		if !ok || len(calls) != 1 || calls[0].Function.Name != testCase.wantTool {
			t.Fatalf("%s: calls=%+v ok=%v", testCase.name, calls, ok)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &got); err != nil {
			t.Fatalf("%s: decode args: %v", testCase.name, err)
		}
		if !reflect.DeepEqual(got, testCase.wantArgs) {
			t.Fatalf("%s: args=%+v want=%+v", testCase.name, got, testCase.wantArgs)
		}
	}

	conversion, handled, convErr := convertNativeToolCall(capyBlock{ToolName: "read", Args: json.RawMessage(`{"foo":"bar"}`)}, spec)
	if !handled || convErr == nil || len(conversion.Calls) != 0 {
		t.Fatalf("invalid read conversion = %+v handled=%v err=%v", conversion, handled, convErr)
	}
	if !strings.Contains(convErr.Error(), `missing required property "file_path"`) || !strings.Contains(convErr.Error(), "foo") {
		t.Fatalf("unexpected conversion error: %v", convErr)
	}
	if strings.Contains(convErr.Error(), "bar") {
		t.Fatalf("conversion error leaked argument value: %v", convErr)
	}
}

func TestNativeExecuteJSToolCallsConvertToClientSchema(t *testing.T) {
	spec := &toolCallingSpec{Tools: []chatToolDefinition{
		{Name: "Read", Parameters: json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}`)},
		{Name: "Bash", Parameters: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`)},
	}}
	code := `const a = await tools.read({ path: "/app/data/tasks/92/i70080/screenshot.png" });
const b = await tools.capy.bash({ cmd: "echo hello" });
return { a, b };`
	block := capyBlock{ToolName: "execute", Args: json.RawMessage(mustStressJSON(map[string]any{"code": code}))}
	calls, ok := nativeToolCallToClientCalls(block, spec)
	if !ok || len(calls) != 2 {
		t.Fatalf("calls = %+v, ok = %v, want 2 converted calls", calls, ok)
	}
	if calls[0].Function.Name != "Read" || !strings.Contains(calls[0].Function.Arguments, `"file_path":"/app/data/tasks/92/i70080/screenshot.png"`) {
		t.Fatalf("read call = %+v", calls[0])
	}
	if calls[1].Function.Name != "Bash" || !strings.Contains(calls[1].Function.Arguments, `"command":"echo hello"`) {
		t.Fatalf("bash call = %+v", calls[1])
	}
}
