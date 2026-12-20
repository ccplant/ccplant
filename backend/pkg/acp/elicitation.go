package acp

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

const ElicitationTimeout = 5 * time.Minute

type ElicitationCapabilities struct {
	Form *struct{} `json:"form,omitempty"`
	URL  *struct{} `json:"url,omitempty"`
}

type ElicitationParams struct {
	SessionID       string          `json:"sessionId"`
	ToolCallID      string          `json:"toolCallId,omitempty"`
	RequestID       json.RawMessage `json:"requestId,omitempty"`
	Mode            string          `json:"mode"`
	Message         string          `json:"message"`
	RequestedSchema json.RawMessage `json:"requestedSchema,omitempty"`
	ElicitationID   string          `json:"elicitationId,omitempty"`
	URL             string          `json:"url,omitempty"`
}

type ElicitationResult struct {
	Action  string                 `json:"action"`
	Content map[string]interface{} `json:"content,omitempty"`
}

type ElicitationRequest struct {
	Params   ElicitationParams
	Context  context.Context
	Deadline time.Time
	Reply    chan<- ElicitationResult
	Schema   *jsonschema.Resolved
}

func (r ElicitationRequest) Validate(result ElicitationResult) bool {
	switch result.Action {
	case "cancel", "decline":
		return result.Content == nil
	case "accept":
		if r.Schema == nil {
			return result.Content == nil
		}
		return result.Content != nil && r.Schema.Validate(result.Content) == nil
	default:
		return false
	}
}

// Restrict the schema to fields the UI can render. Resolve only this local,
// flat schema, never agent-provided references or schema dialects.
func elicitationSchema(raw json.RawMessage) (*jsonschema.Resolved, json.RawMessage) {
	var form struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required,omitempty"`
	}
	if len(raw) > 32<<10 || json.Unmarshal(raw, &form) != nil ||
		form.Type != "object" || form.Properties == nil || len(form.Properties) > 32 {
		return nil, nil
	}
	for _, name := range form.Required {
		if _, ok := form.Properties[name]; !ok {
			return nil, nil
		}
	}
	fieldKeys := []string{"type", "title", "description", "default", "minimum", "maximum",
		"minLength", "maxLength", "pattern", "format", "enum", "oneOf", "minItems", "maxItems"}
	for name, rawField := range form.Properties {
		var field map[string]json.RawMessage
		if json.Unmarshal(rawField, &field) != nil {
			return nil, nil
		}
		switch string(field["type"]) {
		case `"string"`, `"number"`, `"integer"`, `"boolean"`:
		case `"array"`:
			var items map[string]json.RawMessage
			if json.Unmarshal(field["items"], &items) != nil ||
				(string(items["type"]) != `"string"` && len(items["type"]) > 0) {
				return nil, nil
			}
			items = allowedSchemaKeys(items, []string{"type", "enum", "anyOf"})
			if !sanitizeElicitationChoices(items, "anyOf") || (items["enum"] == nil && items["anyOf"] == nil) {
				return nil, nil
			}
			field["items"], _ = json.Marshal(items)
			field["uniqueItems"] = json.RawMessage("true")
		default:
			return nil, nil
		}
		if !sanitizeElicitationChoices(field, "oneOf") {
			return nil, nil
		}
		allowed := allowedSchemaKeys(field, fieldKeys)
		if field["uniqueItems"] != nil {
			allowed["uniqueItems"] = field["uniqueItems"]
			allowed["items"] = field["items"]
		}
		form.Properties[name], _ = json.Marshal(allowed)
	}
	sanitized, _ := json.Marshal(form)
	var schema jsonschema.Schema
	if json.Unmarshal(sanitized, &schema) != nil {
		return nil, nil
	}
	schema.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, nil
	}
	return resolved, sanitized
}

func allowedSchemaKeys(fields map[string]json.RawMessage, keys []string) map[string]json.RawMessage {
	allowed := make(map[string]json.RawMessage, len(keys))
	for _, key := range keys {
		if raw, found := fields[key]; found {
			allowed[key] = raw
		}
	}
	return allowed
}

func sanitizeElicitationChoices(fields map[string]json.RawMessage, key string) bool {
	raw, ok := fields[key]
	if !ok {
		return true
	}
	var choices []map[string]json.RawMessage
	if json.Unmarshal(raw, &choices) != nil || len(choices) == 0 {
		return false
	}
	for i, choice := range choices {
		var value string
		if len(choice["const"]) == 0 || string(choice["const"]) == "null" || json.Unmarshal(choice["const"], &value) != nil {
			return false
		}
		choices[i] = allowedSchemaKeys(choice, []string{"const", "title", "description"})
	}
	fields[key], _ = json.Marshal(choices)
	return true
}

func safeElicitationURL(raw string) bool {
	if len(raw) > 4096 || strings.ContainsAny(raw, "\\\r\n\t") {
		return false
	}
	u, err := url.ParseRequestURI(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func (c *Client) elicit(ctx context.Context, raw json.RawMessage) (interface{}, error) {
	var params ElicitationParams
	if len(raw) > 40<<10 || json.Unmarshal(raw, &params) != nil || params.Message == "" ||
		params.SessionID == "" || params.SessionID != c.SessionID() || len(params.RequestID) != 0 {
		return nil, invalidParamsError("elicitation must belong to the active session")
	}
	var schema *jsonschema.Resolved
	caps := c.clientCapabilities.Elicitation
	switch {
	case params.Mode == "form" && caps != nil && caps.Form != nil:
		schema, params.RequestedSchema = elicitationSchema(params.RequestedSchema)
		if schema == nil {
			return nil, invalidParamsError("unsupported elicitation form schema")
		}
	case params.Mode == "url" && caps != nil && caps.URL != nil:
		if !safeElicitationURL(params.URL) || params.ElicitationID == "" {
			return nil, invalidParamsError("elicitation requires an HTTPS URL and ID")
		}
	default:
		return nil, invalidParamsError("elicitation mode unavailable")
	}
	deadline := time.Now().Add(ElicitationTimeout)
	requestCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	reply := make(chan ElicitationResult, 1)
	request := ElicitationRequest{Params: params, Context: requestCtx, Deadline: deadline, Reply: reply, Schema: schema}
	cancelled := ElicitationResult{Action: "cancel"}
	select {
	case c.elicitations <- request:
	default:
		return cancelled, nil
	}
	select {
	case result := <-reply:
		return result, nil
	case <-requestCtx.Done():
		return cancelled, nil
	}
}

func (c *Client) ElicitationRequests() <-chan ElicitationRequest { return c.elicitations }
func (c *Client) ElicitationCompletions() <-chan string          { return c.elicitationCompleted }
