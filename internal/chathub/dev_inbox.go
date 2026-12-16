package chathub

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	"github.com/google/uuid"
)

// DevInboxClient is the local development ChatHub adapter storing created
// sessions and injected messages in memory so developers and the standalone
// management UI can inspect simulated deliveries without CatsCompany.
type DevInboxClient struct {
	mu       sync.RWMutex
	now      func() time.Time
	sessions []contract.DevSession
	messages []contract.DevMessage
}

var _ Client = (*DevInboxClient)(nil)

// NewDevInboxClient constructs an in-memory local dev ChatHub inbox.
func NewDevInboxClient() *DevInboxClient {
	return &DevInboxClient{
		now: func() time.Time { return time.Now().UTC() },
	}
}

// CreateSession records a simulated session in memory (never retaining raw GrantToken).
func (d *DevInboxClient) CreateSession(_ context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	sess := contract.DevSession{
		SessionID:  "dev_sess_" + uuid.NewString(),
		ArtifactID: req.ArtifactID,
		UserID:     req.UserID,
		Title:      req.Title,
		Prompt:     req.Prompt,
		Metadata:   cloneMap(req.Metadata),
		CreatedAt:  d.now().UTC(),
	}
	d.mu.Lock()
	d.sessions = append(d.sessions, sess)
	d.mu.Unlock()
	return CreateSessionResult{SessionID: sess.SessionID}, nil
}

// InjectMessage records a simulated injected message in memory (never retaining raw GrantToken).
func (d *DevInboxClient) InjectMessage(_ context.Context, req InjectMessageRequest) (InjectMessageResult, error) {
	msg := contract.DevMessage{
		MessageID:  "dev_msg_" + uuid.NewString(),
		SessionID:  req.SessionID,
		ArtifactID: req.ArtifactID,
		UserID:     req.UserID,
		Message:    req.Message,
		Metadata:   cloneMap(req.Metadata),
		CreatedAt:  d.now().UTC(),
	}
	d.mu.Lock()
	d.messages = append(d.messages, msg)
	d.mu.Unlock()
	return InjectMessageResult{
		MessageID: msg.MessageID,
		SessionID: msg.SessionID,
	}, nil
}

// Snapshot returns a copy of recorded sessions and messages, optionally filtered
// by artifactID and/or userID.
func (d *DevInboxClient) Snapshot(artifactID, userID string) contract.DevInboxResponse {
	d.mu.RLock()
	defer d.mu.RUnlock()

	sessions := make([]contract.DevSession, 0, len(d.sessions))
	for _, s := range d.sessions {
		if artifactID != "" && s.ArtifactID != artifactID {
			continue
		}
		if userID != "" && s.UserID != userID {
			continue
		}
		cp := s
		cp.Metadata = cloneMap(s.Metadata)
		sessions = append(sessions, cp)
	}

	messages := make([]contract.DevMessage, 0, len(d.messages))
	for _, m := range d.messages {
		if artifactID != "" && m.ArtifactID != artifactID {
			continue
		}
		if userID != "" && m.UserID != userID {
			continue
		}
		cp := m
		cp.Metadata = cloneMap(m.Metadata)
		messages = append(messages, cp)
	}

	return contract.DevInboxResponse{
		Sessions: sessions,
		Messages: messages,
	}
}

// Clear empties all recorded sessions and messages.
func (d *DevInboxClient) Clear() {
	d.mu.Lock()
	d.sessions = nil
	d.messages = nil
	d.mu.Unlock()
}

func cloneMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}
