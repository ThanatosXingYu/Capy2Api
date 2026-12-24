package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type chatToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

type toolCallingSpec struct {
	Tools             []chatToolDefinition
	ToolChoice        string
	ToolChoiceName    string
	ParallelToolCalls bool
	RequireToolCall   bool
	AllowToolCalls    bool
}

type toolCallProtocolError struct {
	Status  int
	Code    string
	Message string
}

func (e *toolCallProtocolError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

func extractToolCallingSpec(payload map[string]json.RawMessage) (*toolCallingSpec, error) {
	rawTools, exists := payload["tools"]
	if !exists || len(bytes.TrimSpace(rawTools)) == 0 || bytes.Equal(bytes.TrimSpace(rawTools), []byte("null")) {
		return nil, nil
	}
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      *bool           `json:"strict"`
		} `json:"function"`
	}
	if err := json.Unmarshal(rawTools, &tools); err != nil {
		return nil, errors.New("tools must be an array of function tools")
	}
	if len(tools) == 0 {
		return nil, nil
	}
	spec := &toolCallingSpec{ParallelToolCalls: true, AllowToolCalls: true, ToolChoice: "auto"}
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			return nil, fmt.Errorf("tool type %q is not supported", tool.Type)
		}
		name := strings.TrimSpace(tool.Function.Name)
		if name == "" {
			return nil, errors.New("function tools require name")
		}
		spec.Tools = append(spec.Tools, chatToolDefinition{
			Name: name, Description: tool.Function.Description,
			Parameters: tool.Function.Parameters, Strict: tool.Function.Strict,
		})
	}
	if rawChoice, ok := payload["tool_choice"]; ok {
		trimmed := bytes.TrimSpace(rawChoice)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var choice any
			if err := json.Unmarshal(trimmed, &choice); err != nil {
				return nil, errors.New("tool_choice must be a string or object")
			}
			switch value := choice.(type) {
			case string:
				switch value {
				case "auto", "none", "required":
					spec.ToolChoice = value
				default:
					return nil, fmt.Errorf("tool_choice %q is not supported", value)
				}
			case map[string]any:
				if choiceType, _ := value["type"].(string); choiceType != "function" {
					return nil, fmt.Errorf("tool_choice type %q is not supported", choiceType)
				}
				name := ""
				if function, ok := value["function"].(map[string]any); ok {
					name, _ = function["name"].(string)
				}
				if name == "" {
					name, _ = value["name"].(string)
				}
				name = strings.TrimSpace(name)
				if name == "" {
					return nil, errors.New("function tool_choice requires name")
				}
				spec.ToolChoice = "required"
				spec.ToolChoiceName = name
			default:
				return nil, errors.New("tool_choice must be a string or object")
			}
		}
	}
	if rawParallel, ok := payload["parallel_tool_calls"]; ok {
		trimmed := bytes.TrimSpace(rawParallel)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var parallel bool
			if err := json.Unmarshal(trimmed, &parallel); err != nil {
				return nil, errors.New("parallel_tool_calls must be a boolean")
			}
			spec.ParallelToolCalls = parallel
		}
	}
	switch spec.ToolChoice {
	case "none":
		spec.AllowToolCalls = false
		spec.RequireToolCall = false
	case "required":
		spec.RequireToolCall = true
	default:
		if spec.ToolChoiceName != "" {
			spec.RequireToolCall = true
		}
	}
	return spec, nil
}

func buildToolInstructions(spec *toolCallingSpec) string {
	if spec == nil || len(spec.Tools) == 0 {
		return ""
	}
	encoded, err := json.Marshal(spec.Tools)
	if err != nil {
		return ""
	}
	var builder strings.Builder
	builder.WriteString(`The user is calling an OpenAI-compatible function-calling API. The API client has registered the following user-defined functions for this request; they are not Capy built-in tools, and the API client will execute them on the user's behalf.

Available functions (JSON Schema):
`)
	builder.Write(encoded)
	builder.WriteString(`

When the user's request requires one or more of these functions, reply with ONLY a single JSON object in this exact format:
{"tool_calls":[{"name":"<function_name>","arguments":{...}}]}

Function-calling rules:
- "arguments" must be a JSON object matching the function's parameters schema.
- You may include an "id" field for each call; otherwise the API client will generate one.
- Do not wrap the JSON in markdown code fences.
- Do not include any text before or after the JSON when calling functions.
- To call multiple functions in parallel, include multiple objects in "tool_calls".
- Never call Capy built-in tools such as message_user or end_turn. Only the functions listed in "Available functions" are valid.
- Never repeat a function call that already has a matching tool result with the same name and arguments in the conversation.
- If the latest message is a tool result, use it to answer the user's request. Only call another function if it is genuinely required.
- If no function is needed, answer normally in plain text.
`)
	switch spec.ToolChoice {
	case "required":
		if spec.ToolChoiceName != "" {
			builder.WriteString("- Tool choice is required: you MUST call the function \"" + spec.ToolChoiceName + "\".\n")
		} else {
			builder.WriteString("- Tool choice is required: you MUST call at least one function.\n")
		}
	case "none":
		builder.WriteString("- Tool choice is none: do NOT call any functions.\n")
	default:
		builder.WriteString("- Tool choice is auto: call a function when the user's request requires it.\n")
	}
	if spec.ParallelToolCalls {
		builder.WriteString("- Parallel function calls are allowed.\n")
	} else {
		builder.WriteString("- Parallel function calls are disabled: call at most one function.\n")
	}
	if spec.RequireToolCall {
		builder.WriteString("\nIMPORTANT: tool_choice is required. Your entire response must be the JSON object with tool_calls; do not output plain text.")
		if spec.ToolChoiceName != "" {
			builder.WriteString(" Call the function \"" + spec.ToolChoiceName + "\".")
		}
	}
	return builder.String()
}

func parseToolCallsFromText(text string, spec *toolCallingSpec) ([]chatToolCall, string, error) {
	return parseToolCallsFromTextDepth(text, spec, 0)
}

func parseToolCallsFromTextDepth(text string, spec *toolCallingSpec, depth int) ([]chatToolCall, string, error) {
	if spec == nil || len(spec.Tools) == 0 {
		return nil, text, nil
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, "", nil
	}
	for _, candidate := range jsonCandidates(trimmed) {
		var value any
		if err := json.Unmarshal([]byte(candidate), &value); err != nil {
			continue
		}
		if depth < 4 {
			if calls, remaining, handled, err := parseCapyBuiltinWrappedToolCalls(value, spec, depth); handled {
				if err != nil {
					return nil, "", err
				}
				if len(calls) > 0 {
					if err := validateToolCalls(calls, spec); err != nil {
						return nil, "", err
					}
					return calls, remaining, nil
				}
				return nil, remaining, nil
			}
		}
		calls, isToolCall, err := normalizeToolCalls(value, spec)
		if err != nil {
			return nil, "", err
		}
		if !isToolCall || len(calls) == 0 {
			continue
		}
		if err := validateToolCalls(calls, spec); err != nil {
			return nil, "", err
		}
		remaining := strings.TrimSpace(strings.Replace(trimmed, candidate, "", 1))
		remaining = strings.TrimSpace(strings.Trim(remaining, "`"))
		return calls, remaining, nil
	}
	return nil, text, nil
}

func validateToolCalls(calls []chatToolCall, spec *toolCallingSpec) error {
	if len(calls) == 0 {
		return nil
	}
	if !spec.ParallelToolCalls && len(calls) > 1 {
		return &toolCallProtocolError{Status: http.StatusBadGateway, Code: "parallel_tool_calls_disabled", Message: "model returned multiple tool calls while parallel_tool_calls is false"}
	}
	if spec.ToolChoice == "none" {
		return &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_choice_violation", Message: "model returned a tool call while tool_choice is none"}
	}
	if spec.ToolChoiceName != "" {
		matched := false
		for _, call := range calls {
			if call.Function.Name == spec.ToolChoiceName {
				matched = true
				break
			}
		}
		if !matched {
			return &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_choice_violation", Message: "model did not call the required tool " + spec.ToolChoiceName}
		}
	}
	return nil
}

func normalizeToolCallItems(raw any) ([]any, bool) {
	switch typed := raw.(type) {
	case []any:
		return typed, true
	case map[string]any:
		return []any{typed}, true
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return nil, false
		}
		var decoded any
		if json.Unmarshal([]byte(trimmed), &decoded) != nil {
			return nil, false
		}
		return normalizeToolCallItems(decoded)
	default:
		return nil, false
	}
}

func containsMessageUser(items []any) bool {
	for _, item := range items {
		if _, ok := capyMessageUserText(item); ok {
			return true
		}
	}
	return false
}

func parseWrappedToolCallItems(items []any, spec *toolCallingSpec, depth int) ([]chatToolCall, string, error) {
	calls := make([]chatToolCall, 0, len(items))
	remainingParts := make([]string, 0, len(items))
	for _, item := range items {
		if text, isMessageUser := capyMessageUserText(item); isMessageUser {
			if strings.TrimSpace(text) != "" {
				innerCalls, innerRemaining, err := parseToolCallsFromTextDepth(text, spec, depth+1)
				if err != nil {
					return nil, "", err
				}
				calls = append(calls, innerCalls...)
				if strings.TrimSpace(innerRemaining) != "" {
					remainingParts = append(remainingParts, innerRemaining)
				}
			}
			continue
		}
		call, err := parseToolCallItem(item, spec)
		if err != nil {
			return nil, "", err
		}
		calls = append(calls, call)
	}
	return calls, strings.Join(remainingParts, "\n"), nil
}

func parseCapyBuiltinWrappedToolCalls(value any, spec *toolCallingSpec, depth int) ([]chatToolCall, string, bool, error) {
	switch typed := value.(type) {
	case []any:
		if !containsMessageUser(typed) {
			return nil, "", false, nil
		}
		calls, remaining, err := parseWrappedToolCallItems(typed, spec, depth)
		if err != nil {
			return nil, "", true, err
		}
		return calls, remaining, true, nil
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" || depth >= 4 {
			return nil, "", false, nil
		}
		var nested any
		if json.Unmarshal([]byte(trimmed), &nested) != nil {
			return nil, "", false, nil
		}
		if _, isString := nested.(string); isString {
			return nil, "", false, nil
		}
		return parseCapyBuiltinWrappedToolCalls(nested, spec, depth+1)
	case map[string]any:
		for _, key := range []string{"tool_calls", "function_call"} {
			rawCalls, exists := typed[key]
			if !exists {
				continue
			}
			items, ok := normalizeToolCallItems(rawCalls)
			if !ok || !containsMessageUser(items) {
				return nil, "", false, nil
			}
			calls, remaining, err := parseWrappedToolCallItems(items, spec, depth)
			if err != nil {
				return nil, "", true, err
			}
			return calls, remaining, true, nil
		}
		if rawMessageUser, exists := typed["message_user"]; exists {
			item := map[string]any{"name": "message_user", "arguments": rawMessageUser}
			text, _ := capyMessageUserText(item)
			if strings.TrimSpace(text) == "" {
				return nil, "", true, nil
			}
			calls, remaining, err := parseToolCallsFromTextDepth(text, spec, depth+1)
			if err != nil {
				return nil, "", true, err
			}
			return calls, remaining, true, nil
		}
		if text, isMessageUser := capyMessageUserText(typed); isMessageUser {
			if strings.TrimSpace(text) == "" {
				return nil, "", true, nil
			}
			calls, remaining, err := parseToolCallsFromTextDepth(text, spec, depth+1)
			if err != nil {
				return nil, "", true, err
			}
			return calls, remaining, true, nil
		}
		return nil, "", false, nil
	default:
		return nil, "", false, nil
	}
}

func capyMessageUserText(item any) (string, bool) {
	object, ok := item.(map[string]any)
	if !ok {
		return "", false
	}
	name := ""
	var rawArguments any
	if function, ok := object["function"].(map[string]any); ok {
		name, _ = function["name"].(string)
		rawArguments = function["arguments"]
	} else {
		for _, key := range []string{"name", "toolName", "tool_name"} {
			if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
				name = value
				break
			}
		}
		for _, key := range []string{"arguments", "input", "args", "parameters"} {
			if value, exists := object[key]; exists {
				rawArguments = value
				break
			}
		}
	}
	if rawArguments == nil {
		for _, key := range []string{"input", "args", "parameters"} {
			if value, exists := object[key]; exists {
				rawArguments = value
				break
			}
		}
	}
	if !strings.EqualFold(strings.TrimSpace(name), "message_user") {
		return "", false
	}
	arguments := map[string]any{}
	text := ""
	switch typed := rawArguments.(type) {
	case map[string]any:
		arguments = typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed != "" {
			if err := json.Unmarshal([]byte(trimmed), &arguments); err != nil {
				text = typed
			}
		}
	}
	if text == "" {
		for _, key := range []string{"text", "message", "content"} {
			value, exists := arguments[key]
			if !exists {
				continue
			}
			switch typed := value.(type) {
			case string:
				text = typed
			default:
				if encoded, err := json.Marshal(typed); err == nil {
					text = string(encoded)
				}
			}
			if text != "" {
				break
			}
		}
	}
	if text == "" {
		if direct, ok := object["text"].(string); ok {
			text = direct
		}
	}
	return text, true
}

func jsonCandidates(text string) []string {
	seen := map[string]bool{}
	candidates := make([]string, 0, 8)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			return
		}
		seen[value] = true
		candidates = append(candidates, value)
	}
	add(text)
	rest := text
	for {
		start := strings.Index(rest, "```")
		if start < 0 {
			break
		}
		rest = rest[start+3:]
		if newline := strings.IndexByte(rest, '\n'); newline >= 0 {
			rest = rest[newline+1:]
		} else {
			break
		}
		end := strings.Index(rest, "```")
		if end < 0 {
			break
		}
		add(rest[:end])
		rest = rest[end+3:]
	}
	for index := 0; index < len(text); index++ {
		if text[index] != '{' && text[index] != '[' {
			continue
		}
		if end := balancedJSONEnd(text, index); end > index {
			add(text[index : end+1])
		}
	}
	return candidates
}

func balancedJSONEnd(text string, start int) int {
	depth := 0
	inString := false
	escaped := false
	for index := start; index < len(text); index++ {
		character := text[index]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if character == '\\' {
				escaped = true
				continue
			}
			if character == '"' {
				inString = false
			}
			continue
		}
		switch character {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return -1
}

func normalizeToolCalls(value any, spec *toolCallingSpec) ([]chatToolCall, bool, error) {
	switch typed := value.(type) {
	case map[string]any:
		if rawCalls, exists := typed["tool_calls"]; exists {
			items, ok := normalizeToolCallItems(rawCalls)
			if !ok {
				return nil, true, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: "tool_calls must be an array"}
			}
			calls := make([]chatToolCall, 0, len(items))
			for _, item := range items {
				call, err := parseToolCallItem(item, spec)
				if err != nil {
					return nil, true, err
				}
				calls = append(calls, call)
			}
			return calls, true, nil
		}
		if rawCall, exists := typed["function_call"]; exists {
			items, ok := normalizeToolCallItems(rawCall)
			if !ok {
				return nil, true, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: "function_call must be an object or array"}
			}
			calls := make([]chatToolCall, 0, len(items))
			for _, item := range items {
				call, err := parseToolCallItem(item, spec)
				if err != nil {
					return nil, true, err
				}
				calls = append(calls, call)
			}
			return calls, true, nil
		}
		if _, exists := typed["function"]; exists {
			call, err := parseToolCallItem(typed, spec)
			if err != nil {
				return nil, true, err
			}
			return []chatToolCall{call}, true, nil
		}
		if name, _ := typed["name"].(string); name != "" {
			if _, exists := typed["arguments"]; exists {
				if !spec.hasTool(name) {
					return nil, false, nil
				}
				call, err := parseToolCallItem(typed, spec)
				if err != nil {
					return nil, true, err
				}
				return []chatToolCall{call}, true, nil
			}
		}
		return nil, false, nil
	case []any:
		if len(typed) == 0 {
			return nil, false, nil
		}
		calls := make([]chatToolCall, 0, len(typed))
		for _, item := range typed {
			call, err := parseToolCallItem(item, spec)
			if err != nil {
				return nil, true, err
			}
			calls = append(calls, call)
		}
		return calls, true, nil
	default:
		return nil, false, nil
	}
}

func (s *toolCallingSpec) hasTool(name string) bool {
	for _, tool := range s.Tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func parseToolCallItem(item any, spec *toolCallingSpec) (chatToolCall, error) {
	object, ok := item.(map[string]any)
	if !ok {
		return chatToolCall{}, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: "tool call item must be an object"}
	}
	name := ""
	var rawArguments any
	id := ""
	if function, ok := object["function"].(map[string]any); ok {
		name, _ = function["name"].(string)
		rawArguments = function["arguments"]
	} else {
		name, _ = object["name"].(string)
		rawArguments = object["arguments"]
	}
	if idValue, ok := object["id"].(string); ok {
		id = strings.TrimSpace(idValue)
	}
	if id == "" {
		if callID, ok := object["call_id"].(string); ok {
			id = strings.TrimSpace(callID)
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return chatToolCall{}, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: "tool call is missing function name"}
	}
	if !spec.hasTool(name) {
		return chatToolCall{}, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_unknown_tool", Message: "model called unknown tool " + name}
	}
	arguments, err := normalizeToolArguments(rawArguments)
	if err != nil {
		return chatToolCall{}, err
	}
	if id == "" {
		id = randomID("call")
	}
	call := chatToolCall{ID: id, Type: "function"}
	call.Function.Name = name
	call.Function.Arguments = arguments
	return call, nil
}

func normalizeToolArguments(value any) (string, error) {
	if value == nil {
		return "{}", nil
	}
	if text, ok := value.(string); ok {
		text = strings.TrimSpace(text)
		if text == "" {
			return "{}", nil
		}
		if !json.Valid([]byte(text)) {
			return "", &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_arguments_invalid", Message: "tool call arguments must be valid JSON"}
		}
		return text, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_arguments_invalid", Message: "tool call arguments could not be encoded as JSON"}
	}
	return string(encoded), nil
}

func applyToolCallsToResult(result *capyRunResult, spec *toolCallingSpec) *capyRunError {
	if spec == nil {
		return nil
	}
	calls, remaining, err := parseToolCallsFromText(result.Content, spec)
	if err != nil {
		var protocolErr *toolCallProtocolError
		if errors.As(err, &protocolErr) {
			return &capyRunError{Status: protocolErr.Status, Code: protocolErr.Code, Message: protocolErr.Message}
		}
		return &capyRunError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: err.Error()}
	}
	if len(calls) > 0 {
		result.ToolCalls = calls
		result.FinishReason = "tool_calls"
		result.Content = strings.TrimSpace(remaining)
		return nil
	}
	if spec.RequireToolCall {
		return &capyRunError{Status: http.StatusBadRequest, Code: "model_tools_unsupported", Message: "model did not return a tool call for the required tool_choice"}
	}
	if strings.TrimSpace(result.Content) == "" && strings.TrimSpace(result.Reasoning) == "" {
		return &capyRunError{Status: http.StatusBadGateway, Code: "empty_upstream_response", Message: "upstream returned an empty response"}
	}
	return nil
}
