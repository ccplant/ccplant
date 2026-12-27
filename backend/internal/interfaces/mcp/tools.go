package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/takutakahashi/agentapi-proxy/internal/interfaces/controllers"
)

// Tool Input/Output types

// ListSessionsInput represents input for list_sessions tool
type ListSessionsInput struct {
	Status string            `json:"status,omitempty" jsonschema:"Filter by session status"`
	Tags   map[string]string `json:"tags,omitempty" jsonschema:"Filter by tags"`
}

// ListSessionsOutput represents output for list_sessions tool
type ListSessionsOutput struct {
	Sessions []SessionOutput `json:"sessions" jsonschema:"List of sessions"`
}

// SessionOutput represents a session in the output
type SessionOutput struct {
	SessionID string            `json:"session_id" jsonschema:"Session ID"`
	UserID    string            `json:"user_id" jsonschema:"User ID"`
	Status    string            `json:"status" jsonschema:"Session status"`
	StartedAt time.Time         `json:"started_at" jsonschema:"When the session was started"`
	Port      int               `json:"port" jsonschema:"Port number"`
	Tags      map[string]string `json:"tags,omitempty" jsonschema:"Session tags"`
}

// SessionParams exposes only the supported start options.
type SessionParams struct {
	Pool       string `json:"pool,omitempty"`
	AgentType  string `json:"agent_type,omitempty"`
	SessionTTL string `json:"session_ttl,omitempty"`
}

type CreateSessionInput struct {
	Params      *SessionParams    `json:"params,omitempty"`
	Environment map[string]string `json:"environment,omitempty" jsonschema:"Environment variables for the session"`
	Tags        map[string]string `json:"tags,omitempty" jsonschema:"Tags for the session"`
	Repository  string            `json:"repository,omitempty" jsonschema:"Repository to clone (e.g., 'owner/repo' or 'https://github.com/owner/repo')"`
}

// CreateSessionOutput represents output for create_session tool
type CreateSessionOutput struct {
	SessionID string `json:"session_id" jsonschema:"Created session ID"`
}

// GetStatusInput represents input for get_session_status tool
type GetStatusInput struct {
	SessionID string `json:"session_id" jsonschema:"Session ID to get status for"`
}

// GetStatusOutput represents output for get_session_status tool
type GetStatusOutput struct {
	Status string `json:"status" jsonschema:"Session status"`
}

// SendMessageInput represents input for send_message tool
type SendMessageInput struct {
	SessionID string `json:"session_id" jsonschema:"Session ID to send message to"`
	Message   string `json:"message" jsonschema:"Message content to send"`
	Type      string `json:"type,omitempty" jsonschema:"Message type (user)"`
}

// SendMessageOutput represents output for send_message tool
type SendMessageOutput struct {
	MessageID string `json:"message_id" jsonschema:"Sent message ID"`
}

// GetMessagesInput represents input for get_messages tool
type GetMessagesInput struct {
	SessionID string `json:"session_id" jsonschema:"Session ID to get messages from"`
}

// GetMessagesOutput represents output for get_messages tool
type GetMessagesOutput struct {
	Messages []MessageOutput `json:"messages" jsonschema:"List of messages"`
}

// MessageOutput represents a message in the output
type MessageOutput struct {
	Role      string    `json:"role" jsonschema:"Message role"`
	Content   string    `json:"content" jsonschema:"Message content"`
	Timestamp time.Time `json:"timestamp" jsonschema:"Message timestamp"`
}

// DeleteSessionInput represents input for delete_session tool
type DeleteSessionInput struct {
	SessionID string `json:"session_id" jsonschema:"Session ID to delete"`
}

// DeleteSessionOutput represents output for delete_session tool
type DeleteSessionOutput struct {
	Message   string `json:"message" jsonschema:"Success message"`
	SessionID string `json:"session_id" jsonschema:"Deleted session ID"`
}

// Tool Handlers

// Only return fields in the MCP output schema. Never relay raw API errors.
func sessionAPI[T any](ctx context.Context, s *MCPServer, method, path string, q url.Values, body any) (*mcp.CallToolResult, T, error) {
	var out T
	result, err := s.resourceRequester.Do(ctx, method, path, q, body)
	if err != nil {
		var api *apiError
		if errors.As(err, &api) && (api.status == http.StatusForbidden || api.status == http.StatusNotFound) {
			return nil, out, fmt.Errorf("session access denied")
		}
		return nil, out, fmt.Errorf("session operation failed")
	}
	data, err := json.Marshal(result)
	if err != nil || json.Unmarshal(data, &out) != nil {
		return nil, out, fmt.Errorf("invalid session response")
	}
	return nil, out, nil
}

func validSessionID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func (s *MCPServer) handleListSessions(ctx context.Context, _ *mcp.CallToolRequest, in ListSessionsInput) (*mcp.CallToolResult, ListSessionsOutput, error) {
	q := url.Values{}
	if in.Status != "" {
		q.Set("status", in.Status)
	}
	for k, v := range in.Tags {
		q.Set("tag."+k, v)
	}
	return sessionAPI[ListSessionsOutput](ctx, s, http.MethodGet, "/search", q, nil)
}

func (s *MCPServer) handleCreateSession(ctx context.Context, _ *mcp.CallToolRequest, in CreateSessionInput) (*mcp.CallToolResult, CreateSessionOutput, error) {
	if in.Repository != "" {
		if in.Tags == nil {
			in.Tags = map[string]string{}
		}
		in.Tags["repository"] = in.Repository
		in.Repository = ""
	}
	return sessionAPI[CreateSessionOutput](ctx, s, http.MethodPost, "/start", nil, in)
}

func (s *MCPServer) handleGetStatus(ctx context.Context, _ *mcp.CallToolRequest, in GetStatusInput) (*mcp.CallToolResult, GetStatusOutput, error) {
	if !validSessionID(in.SessionID) {
		return nil, GetStatusOutput{}, fmt.Errorf("invalid session_id")
	}
	return sessionAPI[GetStatusOutput](ctx, s, http.MethodGet, "/"+in.SessionID+"/status", nil, nil)
}

func (s *MCPServer) handleSendMessage(ctx context.Context, _ *mcp.CallToolRequest, in SendMessageInput) (*mcp.CallToolResult, SendMessageOutput, error) {
	if !validSessionID(in.SessionID) || in.Message == "" || len(in.Message) > 100000 || (in.Type != "" && in.Type != "user") {
		return nil, SendMessageOutput{}, fmt.Errorf("invalid session or user message")
	}
	ctx = controllers.WithMCPMessageTarget(ctx, in.SessionID)
	_, out, err := sessionAPI[SendMessageOutput](ctx, s, http.MethodPost, "/"+in.SessionID+"/message", nil, map[string]string{"content": in.Message, "type": "user"})
	if err == nil && out.MessageID == "" {
		out.MessageID = fmt.Sprintf("msg-%d", time.Now().UnixNano())
	}
	return nil, out, err
}

func (s *MCPServer) handleGetMessages(ctx context.Context, _ *mcp.CallToolRequest, in GetMessagesInput) (*mcp.CallToolResult, GetMessagesOutput, error) {
	if !validSessionID(in.SessionID) {
		return nil, GetMessagesOutput{}, fmt.Errorf("invalid session_id")
	}
	return sessionAPI[GetMessagesOutput](ctx, s, http.MethodGet, "/"+in.SessionID+"/messages", nil, nil)
}

func (s *MCPServer) handleDeleteSession(ctx context.Context, _ *mcp.CallToolRequest, in DeleteSessionInput) (*mcp.CallToolResult, DeleteSessionOutput, error) {
	if !validSessionID(in.SessionID) {
		return nil, DeleteSessionOutput{}, fmt.Errorf("invalid session_id")
	}
	_, _, err := sessionAPI[struct{}](ctx, s, http.MethodDelete, "/sessions/"+in.SessionID, nil, nil)
	if err != nil {
		return nil, DeleteSessionOutput{}, err
	}
	return nil, DeleteSessionOutput{SessionID: in.SessionID, Message: "Session deleted successfully"}, nil
}
