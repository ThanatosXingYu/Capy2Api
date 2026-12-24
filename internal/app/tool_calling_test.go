package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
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
	for _, expected := range []string{"Assistant reasoning: Need weather data", "Assistant encrypted reasoning: enc_abc", "Assistant tool call [call_1]: get_weather", "Tool result [call_1]:"} {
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
	for _, expected := range []string{"Assistant tool call [call_1]: get_weather", "Tool result [call_1]:", `{"temp":22}`} {
		if !strings.Contains(message, expected) {
			t.Fatalf("prompt missing %q:\n%s", expected, message)
		}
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
	if statusByID[first.ID] != "active" {
		t.Fatalf("first account status = %q, want active after quota error", statusByID[first.ID])
	}
	if statusByID[second.ID] != "active" {
		t.Fatalf("second account status = %q, want active", statusByID[second.ID])
	}
}
