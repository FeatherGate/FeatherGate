package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Typed fields always win, including case-insensitive aliases accepted by
// encoding/json. Only extension values retain their original, opaque JSON.
var (
	messageFields  = []string{"role", "content", "name", "tool_call_id", "tool_calls"}
	callFields     = []string{"id", "type", "function"}
	functionFields = []string{"name", "arguments"}
)

func typedField(key string, fields []string) string {
	for _, name := range fields {
		if strings.EqualFold(key, name) {
			return name
		}
	}
	return ""
}

// Track explicit zero values (especially null content and empty tool lists)
// without a separate map or an extra unmarshal per message.
type messagePresence struct{ content, name, toolCallID, toolCalls bool }

// Decode the opaque fields only after the typed decoder has succeeded.
func decodeExtensions(data []byte, known []string, present *messagePresence) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("message or tool must be an object")
	}
	for key := range fields {
		name := typedField(key, known)
		if name == "" {
			continue
		}
		delete(fields, key)
		if present != nil {
			switch name {
			case "content":
				present.content = true
			case "name":
				present.name = true
			case "tool_call_id":
				present.toolCallID = true
			case "tool_calls":
				present.toolCalls = true
			}
		}
	}
	// Deletion leaves the field table allocated for the whole request.
	// Adapters can still add extensions to an initially empty map.
	if len(fields) == 0 {
		return make(map[string]json.RawMessage), nil
	}
	return fields, nil
}

// Build the final object directly. Never modify the original extension map or
// marshal typed fields to temporary RawMessages before encoding this object.
func extensionFields(extensions map[string]json.RawMessage, known []string) map[string]any {
	fields := make(map[string]any, len(extensions)+len(known))
	for key, value := range extensions {
		if typedField(key, known) == "" {
			fields[key] = value
		}
	}
	return fields
}

func (m *ChatMessage) UnmarshalJSON(data []byte) error {
	type wire ChatMessage
	var v wire
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	// A fresh role and string content require two JSON members. Exactly
	// two colons rule out any extra or duplicate keys. Colons in the text
	// simply send the message through the full extension decoder.
	if _, text := v.Content.(string); text && v.Role != "" && bytes.Count(data, []byte{':'}) == 2 {
		v.present.content = true
		v.Extensions = make(map[string]json.RawMessage)
	} else {
		ext, err := decodeExtensions(data, messageFields, &v.present)
		if err != nil {
			return err
		}
		v.Extensions = ext
	}
	*m = ChatMessage(v)
	return nil
}

func (m *ChatMessage) plainText() (string, bool) {
	text, ok := m.Content.(string)
	return text, ok && len(m.Extensions) == 0 && m.Name == "" && m.ToolCallID == "" && len(m.ToolCalls) == 0 &&
		!m.present.name && !m.present.toolCallID && !m.present.toolCalls
}

func (m ChatMessage) MarshalJSON() ([]byte, error) {
	if text, ok := m.plainText(); ok {
		// Match the map encoder's key order and standard string escaping.
		return json.Marshal(struct {
			Content string `json:"content"`
			Role    string `json:"role"`
		}{text, m.Role})
	}

	fields := extensionFields(m.Extensions, messageFields)
	fields["role"] = m.Role
	if m.Content != nil || m.present.content {
		fields["content"] = m.Content
	}
	if m.Name != "" || m.present.name {
		fields["name"] = m.Name
	}
	if m.ToolCallID != "" || m.present.toolCallID {
		fields["tool_call_id"] = m.ToolCallID
	}
	if len(m.ToolCalls) > 0 || m.present.toolCalls {
		fields["tool_calls"] = m.ToolCalls
	}
	return json.Marshal(fields)
}

func (c *ToolCall) UnmarshalJSON(data []byte) error {
	type wire ToolCall
	var v wire
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	ext, err := decodeExtensions(data, callFields, nil)
	if err != nil {
		return err
	}
	*c = ToolCall(v)
	c.Extensions = ext
	return nil
}
func (c ToolCall) MarshalJSON() ([]byte, error) {
	fields := extensionFields(c.Extensions, callFields)
	fields["id"], fields["type"], fields["function"] = c.ID, c.Type, c.Function
	return json.Marshal(fields)
}

func (f *ToolFunctionCall) UnmarshalJSON(data []byte) error {
	type wire ToolFunctionCall
	var v wire
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	ext, err := decodeExtensions(data, functionFields, nil)
	if err != nil {
		return err
	}
	*f = ToolFunctionCall(v)
	f.Extensions = ext
	return nil
}
func (f ToolFunctionCall) MarshalJSON() ([]byte, error) {
	fields := extensionFields(f.Extensions, functionFields)
	fields["name"], fields["arguments"] = f.Name, f.Arguments
	return json.Marshal(fields)
}

func removeRawMessages(top map[string]json.RawMessage) {
	for key := range top {
		if strings.EqualFold(key, "messages") {
			delete(top, key)
		}
	}
}
