package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode"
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
- Never call any Capy built-in tool, including execute, bash, transfer_files, wait, message_user, end_turn, report_feedback, or request_decision. You do not have access to Capy's native tools for this request. Only the functions listed in "Available functions" are valid; the API client will execute them on the user's behalf.
- Never repeat a function call that already has a matching tool result with the same name and arguments in the conversation.
- Never repeat a tool result or an UNTRUSTED_OUTPUT wrapper as your answer. A tool result with no output (for example "(command produced no output)", "No output", or "exit code 0") is a successful execution result, not a final answer.
- If the latest message is a tool result, use it to answer the user's request. Only call another function if it is genuinely required.
- If no function is needed, answer normally in plain text.
- Reminder: do not call execute or any Capy built-in tool. Respond with the JSON tool_calls object or plain text only.
`)
	if waitTools := waitClientToolNames(spec); len(waitTools) > 0 {
		builder.WriteString("- If you need to wait for a lease or operation, call the client-provided ")
		builder.WriteString(strings.Join(waitTools, " or "))
		builder.WriteString(" function instead of Capy built-in wait.\n")
	}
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
		parsed, err := parseToolCallItems([]any{item}, spec, depth)
		if err != nil {
			return nil, "", err
		}
		calls = append(calls, parsed...)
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
			calls, err := parseToolCallItems(items, spec, 0)
			if err != nil {
				return nil, true, err
			}
			return calls, true, nil
		}
		if rawCall, exists := typed["function_call"]; exists {
			items, ok := normalizeToolCallItems(rawCall)
			if !ok {
				return nil, true, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: "function_call must be an object or array"}
			}
			calls, err := parseToolCallItems(items, spec, 0)
			if err != nil {
				return nil, true, err
			}
			return calls, true, nil
		}
		if _, exists := typed["function"]; exists {
			calls, err := parseToolCallItems([]any{typed}, spec, 0)
			if err != nil {
				return nil, true, err
			}
			return calls, true, nil
		}
		if name, _ := typed["name"].(string); name != "" {
			if _, exists := typed["arguments"]; exists {
				if !spec.hasTool(name) {
					return nil, false, nil
				}
				calls, err := parseToolCallItems([]any{typed}, spec, 0)
				if err != nil {
					return nil, true, err
				}
				return calls, true, nil
			}
		}
		return nil, false, nil
	case []any:
		if len(typed) == 0 {
			return nil, false, nil
		}
		calls, err := parseToolCallItems(typed, spec, 0)
		if err != nil {
			return nil, true, err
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

func parseToolCallItems(items []any, spec *toolCallingSpec, depth int) ([]chatToolCall, error) {
	calls := make([]chatToolCall, 0, len(items))
	for _, raw := range items {
		if raw == nil {
			continue
		}
		if nested, ok := raw.([]any); ok {
			inner, err := parseToolCallItems(nested, spec, depth)
			if err != nil {
				return nil, err
			}
			calls = append(calls, inner...)
			continue
		}
		if text, isMessageUser := capyMessageUserText(raw); isMessageUser {
			if strings.TrimSpace(text) == "" {
				continue
			}
			inner, _, err := parseToolCallsFromTextDepth(text, spec, depth+1)
			if err != nil {
				return nil, err
			}
			calls = append(calls, inner...)
			continue
		}
		if object, ok := raw.(map[string]any); ok && isBuiltinEndTurn(object) {
			continue
		}
		if text, ok := raw.(string); ok {
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				continue
			}
			var decoded any
			if json.Unmarshal([]byte(trimmed), &decoded) == nil {
				if decodedString, isString := decoded.(string); isString {
					trimmed = strings.TrimSpace(decodedString)
				} else {
					inner, err := parseToolCallItems([]any{decoded}, spec, depth)
					if err != nil {
						return nil, err
					}
					calls = append(calls, inner...)
					continue
				}
			}
			if spec.hasTool(trimmed) {
				call := chatToolCall{ID: randomID("call"), Type: "function"}
				call.Function.Name = trimmed
				call.Function.Arguments = "{}"
				calls = append(calls, call)
			}
			continue
		}
		call, ok, err := parseToolCallItemValue(raw, spec)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		calls = append(calls, call)
	}
	return calls, nil
}

func isBuiltinEndTurn(object map[string]any) bool {
	name := ""
	if function, ok := object["function"].(map[string]any); ok {
		name, _ = function["name"].(string)
	} else if function, ok := object["function"].(string); ok {
		name = function
	} else {
		for _, key := range []string{"name", "toolName", "tool_name", "function_name"} {
			if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
				name = value
				break
			}
		}
	}
	return strings.EqualFold(strings.TrimSpace(name), "end_turn")
}

func parseToolCallItem(item any, spec *toolCallingSpec) (chatToolCall, error) {
	call, ok, err := parseToolCallItemValue(item, spec)
	if err != nil {
		return chatToolCall{}, err
	}
	if !ok {
		return chatToolCall{}, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_protocol_error", Message: "tool call item must be an object"}
	}
	return call, nil
}

func parseToolCallItemValue(item any, spec *toolCallingSpec) (chatToolCall, bool, error) {
	object, ok := item.(map[string]any)
	if !ok {
		return chatToolCall{}, false, nil
	}
	name := ""
	var rawArguments any
	id := ""
	if function, ok := object["function"].(map[string]any); ok {
		name, _ = function["name"].(string)
		rawArguments = function["arguments"]
	} else if function, ok := object["function"].(string); ok {
		name = function
		rawArguments = firstPresent(object, "arguments", "input", "args", "parameters")
	} else {
		for _, key := range []string{"name", "toolName", "tool_name", "function_name"} {
			if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
				name = value
				break
			}
		}
		rawArguments = firstPresent(object, "arguments", "input", "args", "parameters")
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
		return chatToolCall{}, false, nil
	}
	if !spec.hasTool(name) {
		return chatToolCall{}, false, &toolCallProtocolError{Status: http.StatusBadGateway, Code: "tool_call_unknown_tool", Message: "model called unknown tool " + name}
	}
	arguments, err := normalizeToolArguments(rawArguments)
	if err != nil {
		return chatToolCall{}, false, err
	}
	if id == "" {
		id = randomID("call")
	}
	call := chatToolCall{ID: id, Type: "function"}
	call.Function.Name = name
	call.Function.Arguments = arguments
	return call, true, nil
}

func firstPresent(object map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, exists := object[key]; exists {
			return value
		}
	}
	return nil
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

func findClientBashTool(spec *toolCallingSpec) string {
	if spec == nil {
		return ""
	}
	for _, tool := range spec.Tools {
		if strings.EqualFold(tool.Name, "bash") || strings.EqualFold(tool.Name, "shell") {
			return tool.Name
		}
	}
	return ""
}

func findClientTool(spec *toolCallingSpec, name string) string {
	if spec == nil {
		return ""
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	for _, tool := range spec.Tools {
		if strings.EqualFold(tool.Name, name) {
			return tool.Name
		}
	}
	return ""
}

func nativeBashArguments(raw json.RawMessage) (map[string]any, bool) {
	var args struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Command) == "" {
		return nil, false
	}
	out := map[string]any{"command": args.Command}
	if strings.TrimSpace(args.Description) != "" {
		out["description"] = args.Description
	}
	return out, true
}

func nativeExecuteBashArguments(raw json.RawMessage) (map[string]any, bool) {
	var args struct {
		Code        string `json:"code"`
		Command     string `json:"command"`
		Cmd         string `json:"cmd"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, false
	}
	command := strings.TrimSpace(args.Command)
	if command == "" {
		command = strings.TrimSpace(args.Cmd)
	}
	if command == "" {
		command = strings.TrimSpace(extractJSStringField(args.Code, "command"))
	}
	if command == "" {
		command = strings.TrimSpace(extractJSStringField(args.Code, "cmd"))
	}
	if command == "" {
		trimmed := strings.TrimSpace(args.Code)
		if strings.HasPrefix(trimmed, "{") {
			var nested map[string]any
			if json.Unmarshal([]byte(trimmed), &nested) == nil {
				if value, ok := nested["command"].(string); ok {
					command = strings.TrimSpace(value)
				}
			}
		}
	}
	if command == "" {
		return nil, false
	}
	out := map[string]any{"command": command}
	description := strings.TrimSpace(args.Description)
	if description == "" {
		description = strings.TrimSpace(extractJSStringField(args.Code, "description"))
	}
	if description != "" {
		out["description"] = description
	}
	return out, true
}

func extractJSStringField(code, field string) string {
	for index := 0; index < len(code); {
		pos := strings.Index(code[index:], field)
		if pos < 0 {
			return ""
		}
		pos += index
		rest := strings.TrimLeftFunc(code[pos+len(field):], unicode.IsSpace)
		if !strings.HasPrefix(rest, ":") {
			index = pos + len(field)
			continue
		}
		rest = strings.TrimLeftFunc(rest[1:], unicode.IsSpace)
		if len(rest) == 0 {
			return ""
		}
		quote := rest[0]
		if quote != '"' && quote != byte(39) && quote != byte(96) {
			index = pos + len(field)
			continue
		}
		escaped := false
		for i := 1; i < len(rest); i++ {
			ch := rest[i]
			if escaped {
				escaped = false
				continue
			}
			if ch == byte(92) {
				escaped = true
				continue
			}
			if ch == quote {
				literal := rest[:i+1]
				if quote == '"' {
					if value, err := strconv.Unquote(literal); err == nil {
						return value
					}
				}
				return literal[1 : len(literal)-1]
			}
		}
		return ""
	}
	return ""
}

func nativeToolCallToClientCall(block capyBlock, spec *toolCallingSpec) (chatToolCall, bool) {
	calls, ok := nativeToolCallToClientCalls(block, spec)
	if !ok || len(calls) == 0 {
		return chatToolCall{}, false
	}
	return calls[0], true
}

func nativeToolCallToClientCalls(block capyBlock, spec *toolCallingSpec) ([]chatToolCall, bool) {
	if spec == nil {
		return nil, false
	}
	toolName := strings.TrimSpace(block.ToolName)
	if clientTool := findClientTool(spec, toolName); clientTool != "" {
		arguments := "{}"
		if trimmed := bytes.TrimSpace(block.Args); len(trimmed) > 0 && json.Valid(trimmed) {
			arguments = string(trimmed)
		}
		call := chatToolCall{ID: "call_" + randomID("native"), Type: "function"}
		call.Function.Name = clientTool
		call.Function.Arguments = arguments
		return []chatToolCall{call}, true
	}
	if strings.EqualFold(toolName, "wait") {
		if call, ok := nativeWaitToClientCall(block, spec); ok {
			return []chatToolCall{call}, true
		}
	}
	if strings.EqualFold(toolName, "execute") {
		var args struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(block.Args, &args) == nil && strings.TrimSpace(args.Code) != "" {
			if calls := extractJSToolCalls(args.Code, spec); len(calls) > 0 {
				return calls, true
			}
		}
	}
	if strings.EqualFold(toolName, "transfer_files") {
		if call, ok := nativeTransferFilesToBash(block, spec); ok {
			return []chatToolCall{call}, true
		}
	}
	clientTool := findClientBashTool(spec)
	if clientTool == "" {
		return nil, false
	}
	var args map[string]any
	var ok bool
	switch strings.ToLower(toolName) {
	case "bash":
		args, ok = nativeBashArguments(block.Args)
	case "execute":
		args, ok = nativeExecuteBashArguments(block.Args)
	default:
		return nil, false
	}
	if !ok {
		return nil, false
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return nil, false
	}
	call := chatToolCall{ID: "call_" + randomID("native"), Type: "function"}
	call.Function.Name = clientTool
	call.Function.Arguments = string(encoded)
	return []chatToolCall{call}, true
}

func nativeWaitToClientCall(block capyBlock, spec *toolCallingSpec) (chatToolCall, bool) {
	if spec == nil {
		return chatToolCall{}, false
	}
	var raw map[string]any
	if len(bytes.TrimSpace(block.Args)) > 0 {
		_ = json.Unmarshal(block.Args, &raw)
	}
	ids := waitArgIDs(raw)
	timeout := waitArgInt(raw, "timeout_seconds", "seconds", "timeout")
	description, _ := raw["description"].(string)
	if clientTool := findClientTool(spec, "wait_for_lease"); clientTool != "" {
		if args, ok := buildWaitForLeaseArgs(spec, clientTool, ids, timeout, description); ok {
			return newClientToolCall(clientTool, args), true
		}
	}
	if clientTool := findClientTool(spec, "sleep"); clientTool != "" {
		if args, ok := buildSleepArgs(spec, clientTool, timeout); ok {
			return newClientToolCall(clientTool, args), true
		}
	}
	return chatToolCall{}, false
}

func waitArgIDs(raw map[string]any) []string {
	ids := make([]string, 0, 2)
	add := func(value any) {
		switch typed := value.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				ids = append(ids, trimmed)
			}
		case []any:
			for _, item := range typed {
				if text, ok := item.(string); ok {
					if trimmed := strings.TrimSpace(text); trimmed != "" {
						ids = append(ids, trimmed)
					}
				}
			}
		}
	}
	for _, key := range []string{"ids", "lease_ids", "lease_id", "id"} {
		if value, ok := raw[key]; ok {
			add(value)
		}
	}
	return ids
}

func waitArgInt(raw map[string]any, keys ...string) int {
	for _, key := range keys {
		value, ok := raw[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case float64:
			return int(typed)
		case int:
			return typed
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
				return parsed
			}
		}
	}
	return 0
}

func buildWaitForLeaseArgs(spec *toolCallingSpec, clientTool string, ids []string, timeout int, description string) (map[string]any, bool) {
	properties, required, ok := toolSchemaProperties(spec, clientTool)
	if !ok {
		return nil, false
	}
	args := map[string]any{}
	switch {
	case hasSchemaProperty(properties, "lease_id") && len(ids) > 0:
		args["lease_id"] = ids[0]
	case hasSchemaProperty(properties, "lease_ids") && len(ids) > 0:
		args["lease_ids"] = ids
	case hasSchemaProperty(properties, "ids") && len(ids) > 0:
		args["ids"] = ids
	case hasSchemaProperty(properties, "id") && len(ids) > 0:
		args["id"] = ids[0]
	default:
		return nil, false
	}
	if timeout > 0 {
		switch {
		case hasSchemaProperty(properties, "timeout_seconds"):
			args["timeout_seconds"] = timeout
		case hasSchemaProperty(properties, "timeout"):
			args["timeout"] = timeout
		case hasSchemaProperty(properties, "seconds"):
			args["seconds"] = timeout
		}
	}
	if description != "" && hasSchemaProperty(properties, "description") {
		args["description"] = description
	}
	for _, field := range required {
		if _, exists := args[field]; !exists {
			return nil, false
		}
	}
	return args, true
}

func buildSleepArgs(spec *toolCallingSpec, clientTool string, timeout int) (map[string]any, bool) {
	properties, required, ok := toolSchemaProperties(spec, clientTool)
	if !ok {
		return nil, false
	}
	seconds := timeout
	if seconds <= 0 {
		seconds = 5
	}
	args := map[string]any{}
	switch {
	case hasSchemaProperty(properties, "seconds"):
		args["seconds"] = seconds
	case hasSchemaProperty(properties, "duration_seconds"):
		args["duration_seconds"] = seconds
	case hasSchemaProperty(properties, "milliseconds"):
		args["milliseconds"] = seconds * 1000
	default:
		return nil, false
	}
	for _, field := range required {
		if _, exists := args[field]; !exists {
			return nil, false
		}
	}
	return args, true
}

func toolSchemaProperties(spec *toolCallingSpec, clientTool string) (map[string]json.RawMessage, []string, bool) {
	if spec == nil {
		return nil, nil, false
	}
	for _, tool := range spec.Tools {
		if !strings.EqualFold(tool.Name, clientTool) {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if len(bytes.TrimSpace(tool.Parameters)) > 0 {
			if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
				return nil, nil, false
			}
		}
		if schema.Properties == nil {
			schema.Properties = map[string]json.RawMessage{}
		}
		return schema.Properties, schema.Required, true
	}
	return nil, nil, false
}

func hasSchemaProperty(properties map[string]json.RawMessage, name string) bool {
	_, ok := properties[name]
	return ok
}

func newClientToolCall(name string, args map[string]any) chatToolCall {
	encoded, _ := json.Marshal(args)
	call := chatToolCall{ID: "call_" + randomID("native"), Type: "function"}
	call.Function.Name = name
	call.Function.Arguments = string(encoded)
	return call
}

func nativeTransferFilesToBash(block capyBlock, spec *toolCallingSpec) (chatToolCall, bool) {
	clientTool := findClientBashTool(spec)
	if clientTool == "" {
		return chatToolCall{}, false
	}
	var args struct {
		From struct {
			Machine string `json:"machine"`
			Path    string `json:"path"`
		} `json:"from"`
		To struct {
			Machine string `json:"machine"`
			Path    string `json:"path"`
		} `json:"to"`
	}
	if err := json.Unmarshal(block.Args, &args); err != nil {
		return chatToolCall{}, false
	}
	fromPath := strings.TrimSpace(args.From.Path)
	toPath := strings.TrimSpace(args.To.Path)
	if fromPath == "" || toPath == "" {
		return chatToolCall{}, false
	}
	fromMachine := strings.TrimSpace(args.From.Machine)
	toMachine := strings.TrimSpace(args.To.Machine)
	if fromMachine != "" && !strings.EqualFold(fromMachine, "primary") {
		return chatToolCall{}, false
	}
	if toMachine != "" && !strings.EqualFold(toMachine, "primary") {
		return chatToolCall{}, false
	}
	command := ""
	description := ""
	if fromPath == toPath {
		command = "test -e " + shellSingleQuote(fromPath)
		description = "transfer_files: verify " + fromPath + " exists"
	} else {
		command = "cp -r " + shellSingleQuote(fromPath) + " " + shellSingleQuote(toPath)
		description = "transfer_files: copy " + fromPath + " to " + toPath
	}
	encoded, err := json.Marshal(map[string]any{"command": command, "description": description})
	if err != nil {
		return chatToolCall{}, false
	}
	call := chatToolCall{ID: "call_" + randomID("native"), Type: "function"}
	call.Function.Name = clientTool
	call.Function.Arguments = string(encoded)
	return call, true
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func extractJSToolCalls(code string, spec *toolCallingSpec) []chatToolCall {
	calls := make([]chatToolCall, 0, 4)
	seen := map[string]bool{}
	addCall := func(name, arguments string) {
		key := name + "\x00" + arguments
		if seen[key] {
			return
		}
		seen[key] = true
		call := chatToolCall{ID: "call_" + randomID("native"), Type: "function"}
		call.Function.Name = name
		call.Function.Arguments = arguments
		calls = append(calls, call)
	}
	vars := collectJSVariables(code)
	for index := 0; index < len(code); {
		ch := code[index]
		if ch == '"' || ch == '\'' || ch == '`' {
			index = skipJSString(code, index)
			continue
		}
		if ch == '/' && index+1 < len(code) && code[index+1] == '/' {
			if next := strings.IndexByte(code[index:], '\n'); next >= 0 {
				index += next + 1
			} else {
				break
			}
			continue
		}
		if ch == '/' && index+1 < len(code) && code[index+1] == '*' {
			if end := strings.Index(code[index+2:], "*/"); end >= 0 {
				index += end + 4
			} else {
				break
			}
			continue
		}
		if !strings.HasPrefix(code[index:], "tools.") {
			index++
			continue
		}
		start := index
		pos := index + len("tools.")
		parts := make([]string, 0, 2)
		for {
			identStart := pos
			for pos < len(code) && isJSIdentChar(code[pos]) {
				pos++
			}
			if pos == identStart {
				break
			}
			parts = append(parts, code[identStart:pos])
			if pos < len(code) && code[pos] == '.' {
				pos++
				continue
			}
			break
		}
		if len(parts) == 0 || len(parts) > 2 {
			index = start + 1
			continue
		}
		for pos < len(code) && isJSSpace(code[pos]) {
			pos++
		}
		if pos >= len(code) || code[pos] != '(' {
			index = start + 1
			continue
		}
		argEnd, ok := findMatchingParen(code, pos)
		if !ok {
			index = start + 1
			continue
		}
		argText := strings.TrimSpace(code[pos+1 : argEnd])
		index = argEnd + 1
		toolName := ""
		if len(parts) == 1 {
			toolName = parts[0]
		} else if strings.EqualFold(parts[0], "capy") {
			toolName = parts[1]
		} else {
			continue
		}
		if strings.EqualFold(toolName, "bash") || strings.EqualFold(toolName, "execute") {
			clientTool := findClientBashTool(spec)
			if clientTool == "" {
				continue
			}
			args := map[string]any{}
			if argText != "" {
				value, err := parseJSValueWithVars(argText, vars)
				if err != nil {
					continue
				}
				object, ok := value.(map[string]any)
				if !ok {
					continue
				}
				args = object
			}
			command := ""
			if value, ok := args["command"].(string); ok {
				command = strings.TrimSpace(value)
			}
			if command == "" {
				if value, ok := args["cmd"].(string); ok {
					command = strings.TrimSpace(value)
				}
			}
			if command == "" {
				if encoded, err := json.Marshal(args); err == nil {
					if converted, ok := nativeExecuteBashArguments(encoded); ok {
						args = converted
						command, _ = args["command"].(string)
					}
				}
			}
			if command == "" {
				continue
			}
			out := map[string]any{"command": command}
			if description, ok := args["description"].(string); ok && strings.TrimSpace(description) != "" {
				out["description"] = description
			}
			encoded, err := json.Marshal(out)
			if err != nil {
				continue
			}
			addCall(clientTool, string(encoded))
			continue
		}
		clientTool := findClientTool(spec, toolName)
		if clientTool == "" {
			continue
		}
		arguments := "{}"
		if argText != "" {
			value, err := parseJSValueWithVars(argText, vars)
			if err != nil {
				if expandMapToolCall(code, start, argText, clientTool, vars, addCall) {
					continue
				}
				continue
			}
			object, ok := value.(map[string]any)
			if !ok {
				continue
			}
			encoded, err := json.Marshal(object)
			if err != nil {
				continue
			}
			arguments = string(encoded)
		}
		addCall(clientTool, arguments)
	}
	return calls
}

func collectJSVariables(code string) map[string]any {
	vars := map[string]any{}
	for index := 0; index < len(code); {
		ch := code[index]
		if ch == '"' || ch == '\'' || ch == '`' {
			index = skipJSString(code, index)
			continue
		}
		if ch == '/' && index+1 < len(code) && code[index+1] == '/' {
			if next := strings.IndexByte(code[index:], '\n'); next >= 0 {
				index += next + 1
			} else {
				break
			}
			continue
		}
		if ch == '/' && index+1 < len(code) && code[index+1] == '*' {
			if end := strings.Index(code[index+2:], "*/"); end >= 0 {
				index += end + 4
			} else {
				break
			}
			continue
		}
		matched := false
		for _, keyword := range []string{"const ", "let ", "var "} {
			if !strings.HasPrefix(code[index:], keyword) {
				continue
			}
			pos := index + len(keyword)
			for pos < len(code) && isJSSpace(code[pos]) {
				pos++
			}
			start := pos
			for pos < len(code) && isJSIdentChar(code[pos]) {
				pos++
			}
			name := code[start:pos]
			if name == "" || !isJSIdentStart(name[0]) {
				break
			}
			for pos < len(code) && isJSSpace(code[pos]) {
				pos++
			}
			if pos >= len(code) || code[pos] != '=' {
				break
			}
			pos++
			for pos < len(code) && isJSSpace(code[pos]) {
				pos++
			}
			value, end, err := parseJSValuePrefix(code[pos:], vars)
			if err == nil {
				vars[name] = value
				index = pos + end
			} else if next := strings.IndexAny(code[pos:], ";\n"); next >= 0 {
				index = pos + next + 1
			} else {
				index = len(code)
			}
			matched = true
			break
		}
		if matched {
			continue
		}
		index++
	}
	return vars
}

func expandMapToolCall(code string, callStart int, argText, clientTool string, vars map[string]any, addCall func(string, string)) bool {
	mapIndex := strings.LastIndex(code[:callStart], ".map(")
	if mapIndex < 0 {
		return false
	}
	pos := mapIndex - 1
	for pos >= 0 && isJSSpace(code[pos]) {
		pos--
	}
	var array []any
	if pos >= 0 && code[pos] == ']' {
		depth := 0
		start := -1
		for index := pos; index >= 0; index-- {
			if code[index] == ']' {
				depth++
			}
			if code[index] == '[' {
				depth--
				if depth == 0 {
					start = index
					break
				}
			}
		}
		if start < 0 {
			return false
		}
		value, err := parseJSValueWithVars(code[start:pos+1], vars)
		if err != nil {
			return false
		}
		array, _ = value.([]any)
	} else {
		end := pos + 1
		start := end
		for start > 0 && isJSIdentChar(code[start-1]) {
			start--
		}
		value, ok := vars[code[start:end]]
		if !ok {
			return false
		}
		array, _ = value.([]any)
	}
	if len(array) == 0 {
		return false
	}
	pos = mapIndex + len(".map(")
	for pos < len(code) && isJSSpace(code[pos]) {
		pos++
	}
	if pos < len(code) && code[pos] == '(' {
		pos++
		for pos < len(code) && isJSSpace(code[pos]) {
			pos++
		}
	}
	start := pos
	for pos < len(code) && isJSIdentChar(code[pos]) {
		pos++
	}
	param := code[start:pos]
	if param == "" {
		return false
	}
	for pos < len(code) && isJSSpace(code[pos]) {
		pos++
	}
	if !strings.HasPrefix(code[pos:], "=>") || callStart < pos {
		return false
	}
	added := false
	for _, element := range array {
		localVars := make(map[string]any, len(vars)+1)
		for key, value := range vars {
			localVars[key] = value
		}
		localVars[param] = element
		value, err := parseJSValueWithVars(argText, localVars)
		if err != nil {
			continue
		}
		object, ok := value.(map[string]any)
		if !ok {
			continue
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			continue
		}
		addCall(clientTool, string(encoded))
		added = true
	}
	return added
}

func isJSSpace(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
}

func isJSIdentChar(ch byte) bool {
	return ch == '_' || ch == '$' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
}

func isJSIdentStart(ch byte) bool {
	return ch == '_' || ch == '$' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

func skipJSString(code string, start int) int {
	quote := code[start]
	for index := start + 1; index < len(code); index++ {
		if code[index] == '\\' {
			index++
			continue
		}
		if code[index] == quote {
			return index + 1
		}
	}
	return len(code)
}

func findMatchingParen(code string, open int) (int, bool) {
	depth := 0
	for index := open; index < len(code); index++ {
		ch := code[index]
		if ch == '"' || ch == '\'' || ch == '`' {
			index = skipJSString(code, index) - 1
			continue
		}
		if ch == '/' && index+1 < len(code) && code[index+1] == '/' {
			if next := strings.IndexByte(code[index:], '\n'); next >= 0 {
				index += next
			} else {
				return 0, false
			}
			continue
		}
		if ch == '/' && index+1 < len(code) && code[index+1] == '*' {
			if end := strings.Index(code[index+2:], "*/"); end >= 0 {
				index += end + 3
			} else {
				return 0, false
			}
			continue
		}
		if ch == '(' {
			depth++
		}
		if ch == ')' {
			depth--
			if depth == 0 {
				return index, true
			}
		}
	}
	return 0, false
}

type jsValueParser struct {
	text string
	pos  int
	vars map[string]any
}

func parseJSValue(text string) (any, error) {
	return parseJSValueWithVars(text, nil)
}

func parseJSValueWithVars(text string, vars map[string]any) (any, error) {
	parser := &jsValueParser{text: text, vars: vars}
	value, err := parser.parseValue()
	if err != nil {
		return nil, err
	}
	parser.skipSpace()
	if parser.pos != len(parser.text) {
		return nil, fmt.Errorf("unexpected JS input at %d", parser.pos)
	}
	return value, nil
}

func parseJSValuePrefix(text string, vars map[string]any) (any, int, error) {
	parser := &jsValueParser{text: text, vars: vars}
	value, err := parser.parseValue()
	if err != nil {
		return nil, 0, err
	}
	return value, parser.pos, nil
}

func (p *jsValueParser) skipSpace() {
	for p.pos < len(p.text) && isJSSpace(p.text[p.pos]) {
		p.pos++
	}
}

func (p *jsValueParser) parseValue() (any, error) {
	p.skipSpace()
	if p.pos >= len(p.text) {
		return nil, errors.New("unexpected end of JS value")
	}
	switch p.text[p.pos] {
	case '{':
		return p.parseObject()
	case '[':
		return p.parseArray()
	case '"', '\'', '`':
		return p.parseString()
	case 't':
		if strings.HasPrefix(p.text[p.pos:], "true") {
			p.pos += 4
			return true, nil
		}
	case 'f':
		if strings.HasPrefix(p.text[p.pos:], "false") {
			p.pos += 5
			return false, nil
		}
	case 'n':
		if strings.HasPrefix(p.text[p.pos:], "null") {
			p.pos += 4
			return nil, nil
		}
	}
	if p.text[p.pos] == '-' || (p.text[p.pos] >= '0' && p.text[p.pos] <= '9') {
		return p.parseNumber()
	}
	if isJSIdentStart(p.text[p.pos]) {
		start := p.pos
		for p.pos < len(p.text) && isJSIdentChar(p.text[p.pos]) {
			p.pos++
		}
		name := p.text[start:p.pos]
		if value, ok := p.vars[name]; ok {
			return value, nil
		}
		return nil, fmt.Errorf("unknown JS variable %q", name)
	}
	return nil, fmt.Errorf("unsupported JS value at %d", p.pos)
}

func (p *jsValueParser) parseObject() (any, error) {
	p.pos++
	object := map[string]any{}
	for {
		p.skipSpace()
		if p.pos >= len(p.text) {
			return nil, errors.New("unterminated JS object")
		}
		if p.text[p.pos] == '}' {
			p.pos++
			return object, nil
		}
		var key string
		if p.text[p.pos] == '"' || p.text[p.pos] == '\'' || p.text[p.pos] == '`' {
			value, err := p.parseString()
			if err != nil {
				return nil, err
			}
			key = value.(string)
		} else {
			start := p.pos
			for p.pos < len(p.text) && isJSIdentChar(p.text[p.pos]) {
				p.pos++
			}
			if p.pos == start {
				return nil, fmt.Errorf("invalid JS object key at %d", p.pos)
			}
			key = p.text[start:p.pos]
		}
		p.skipSpace()
		var value any
		if p.pos < len(p.text) && (p.text[p.pos] == ',' || p.text[p.pos] == '}') {
			resolved, ok := p.vars[key]
			if !ok {
				return nil, fmt.Errorf("unknown JS shorthand variable %q", key)
			}
			value = resolved
		} else {
			if p.pos >= len(p.text) || p.text[p.pos] != ':' {
				return nil, fmt.Errorf("expected ':' at %d", p.pos)
			}
			p.pos++
			parsed, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			value = parsed
		}
		object[key] = value
		p.skipSpace()
		if p.pos >= len(p.text) {
			return nil, errors.New("unterminated JS object")
		}
		if p.text[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.text[p.pos] == '}' {
			p.pos++
			return object, nil
		}
		return nil, fmt.Errorf("expected ',' or '}' at %d", p.pos)
	}
}

func (p *jsValueParser) parseArray() (any, error) {
	p.pos++
	array := make([]any, 0)
	for {
		p.skipSpace()
		if p.pos >= len(p.text) {
			return nil, errors.New("unterminated JS array")
		}
		if p.text[p.pos] == ']' {
			p.pos++
			return array, nil
		}
		value, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		array = append(array, value)
		p.skipSpace()
		if p.pos >= len(p.text) {
			return nil, errors.New("unterminated JS array")
		}
		if p.text[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.text[p.pos] == ']' {
			p.pos++
			return array, nil
		}
		return nil, fmt.Errorf("expected ',' or ']' at %d", p.pos)
	}
}

func (p *jsValueParser) parseString() (any, error) {
	quote := p.text[p.pos]
	p.pos++
	var builder strings.Builder
	for p.pos < len(p.text) {
		ch := p.text[p.pos]
		if ch == quote {
			p.pos++
			return builder.String(), nil
		}
		if ch == '\\' {
			p.pos++
			if p.pos >= len(p.text) {
				return nil, errors.New("unterminated JS escape")
			}
			escaped := p.text[p.pos]
			p.pos++
			switch escaped {
			case 'n':
				builder.WriteByte('\n')
			case 'r':
				builder.WriteByte('\r')
			case 't':
				builder.WriteByte('\t')
			case 'b':
				builder.WriteByte('\b')
			case 'f':
				builder.WriteByte('\f')
			case 'u':
				if p.pos+4 > len(p.text) {
					return nil, errors.New("invalid JS unicode escape")
				}
				code, err := strconv.ParseInt(p.text[p.pos:p.pos+4], 16, 32)
				if err != nil {
					return nil, err
				}
				builder.WriteRune(rune(code))
				p.pos += 4
			default:
				builder.WriteByte(escaped)
			}
			continue
		}
		if quote == '`' && ch == '$' && p.pos+1 < len(p.text) && p.text[p.pos+1] == '{' {
			return nil, errors.New("JS template interpolation is not supported")
		}
		builder.WriteByte(ch)
		p.pos++
	}
	return nil, errors.New("unterminated JS string")
}

func (p *jsValueParser) parseNumber() (any, error) {
	start := p.pos
	for p.pos < len(p.text) {
		ch := p.text[p.pos]
		if (ch >= '0' && ch <= '9') || ch == '-' || ch == '+' || ch == '.' || ch == 'e' || ch == 'E' {
			p.pos++
			continue
		}
		break
	}
	raw := p.text[start:p.pos]
	if strings.ContainsAny(raw, ".eE") {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, err
		}
		return value, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, err
	}
	return value, nil
}

func applyToolCallsToResult(result *capyRunResult, spec *toolCallingSpec) *capyRunError {
	if spec == nil {
		return nil
	}
	calls, remaining, err := parseToolCallsFromText(result.Content, spec)
	if err != nil {
		log.Printf("tool_call_protocol_error error=%v raw_upstream_response=%s", err, truncateLogValue(result.Content, 4000))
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
