package chathub

import (
	"context"
	"fmt"
)

// CreateSessionRequest describes a request to create a visible task session on
// behalf of a Visitor using their Session Grant token.
type CreateSessionRequest struct {
	GrantToken string
	ArtifactID string
	UserID     string
	Title      string
	Prompt     string
	Metadata   map[string]any
}

// CreateSessionResult is the upstream ChatHub response for CreateSession.
type CreateSessionResult struct {
	SessionID string `json:"session_id"`
}

// InjectMessageRequest describes a request to inject a visible message into a
// Visitor's granted Agent session.
type InjectMessageRequest struct {
	GrantToken string
	ArtifactID string
	UserID     string
	SessionID  string
	Message    string
	Metadata   map[string]any
}

// InjectMessageResult is the upstream ChatHub response for InjectMessage.
type InjectMessageResult struct {
	MessageID string `json:"message_id"`
	SessionID string `json:"session_id,omitempty"`
}

// HubError represents an upstream ChatHub HTTP failure without exposing raw grant tokens.
type HubError struct {
	StatusCode int
	Message    string
}

func (e *HubError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("chathub status %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("chathub status %d", e.StatusCode)
}

// Client is the external integration seam for delivering authorized Session Grant
// session creation and message injections to CatsCompany (or the local dev inbox).
type Client interface {
	CreateSession(ctx context.Context, req CreateSessionRequest) (CreateSessionResult, error)
	InjectMessage(ctx context.Context, req InjectMessageRequest) (InjectMessageResult, error)
}
