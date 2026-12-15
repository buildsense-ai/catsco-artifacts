package chathub_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
)

func TestDevInboxClientRecordsSessionsAndMessagesWithoutLeakingToken(t *testing.T) {
	inbox := chathub.NewDevInboxClient()
	ctx := context.Background()

	sess, err := inbox.CreateSession(ctx, chathub.CreateSessionRequest{
		GrantToken: "super-secret-grant-token-1",
		ArtifactID: "art_1",
		UserID:     "user-alice",
		Title:      "Daily Summary",
		Prompt:     "Summarize today's notes",
		Metadata:   map[string]any{"source": "button"},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.SessionID == "" {
		t.Fatal("expected generated session_id")
	}

	msg, err := inbox.InjectMessage(ctx, chathub.InjectMessageRequest{
		GrantToken: "super-secret-grant-token-1",
		ArtifactID: "art_1",
		UserID:     "user-alice",
		SessionID:  sess.SessionID,
		Message:    "Please review item #42",
		Metadata:   map[string]any{"item_id": 42},
	})
	if err != nil {
		t.Fatalf("InjectMessage: %v", err)
	}
	if msg.MessageID == "" {
		t.Fatal("expected generated message_id")
	}
	if msg.SessionID != sess.SessionID {
		t.Fatalf("expected session_id %q, got %q", sess.SessionID, msg.SessionID)
	}

	// Second user / artifact for filter verification.
	_, err = inbox.InjectMessage(ctx, chathub.InjectMessageRequest{
		GrantToken: "super-secret-grant-token-2",
		ArtifactID: "art_2",
		UserID:     "user-bob",
		SessionID:  "sess_bob",
		Message:    "Bob ping",
	})
	if err != nil {
		t.Fatalf("InjectMessage bob: %v", err)
	}

	all := inbox.Snapshot("", "")
	if len(all.Sessions) != 1 || len(all.Messages) != 2 {
		t.Fatalf("expected 1 session and 2 messages, got %+v", all)
	}

	raw, err := json.Marshal(all)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(raw), "super-secret-grant-token") {
		t.Fatalf("snapshot leaked raw grant token: %s", string(raw))
	}

	aliceOnly := inbox.Snapshot("art_1", "user-alice")
	if len(aliceOnly.Sessions) != 1 || len(aliceOnly.Messages) != 1 {
		t.Fatalf("expected filtered 1 session and 1 message, got %+v", aliceOnly)
	}
	if aliceOnly.Messages[0].Message != "Please review item #42" {
		t.Fatalf("unexpected message content: %+v", aliceOnly.Messages[0])
	}
}

func TestHTTPClientCallsUpstreamChatHubAndRedactsTokenOnError(t *testing.T) {
	var (
		gotAuth    string
		gotPath    string
		gotPayload map[string]any
		failMode   bool
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotPayload = nil
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)

		if failMode {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream hub unavailable"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/sessions/create":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "hub_sess_99"})
		case "/sessions/inject":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]string{"message_id": "hub_msg_77", "session_id": "hub_sess_99"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	client := chathub.NewHTTPClient(upstream.URL, upstream.Client())
	ctx := context.Background()

	sess, err := client.CreateSession(ctx, chathub.CreateSessionRequest{
		GrantToken: "opaque-hub-token-xyz",
		ArtifactID: "art_abc",
		UserID:     "user-alice",
		Title:      "Task Run",
		Prompt:     "Start analysis",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.SessionID != "hub_sess_99" {
		t.Fatalf("expected hub_sess_99, got %q", sess.SessionID)
	}
	if gotAuth != "Bearer opaque-hub-token-xyz" {
		t.Fatalf("expected Bearer grant token header, got %q", gotAuth)
	}
	if gotPath != "/sessions/create" {
		t.Fatalf("expected /sessions/create, got %q", gotPath)
	}
	if gotPayload["artifact_id"] != "art_abc" || gotPayload["user_id"] != "user-alice" {
		t.Fatalf("unexpected create payload: %+v", gotPayload)
	}

	msg, err := client.InjectMessage(ctx, chathub.InjectMessageRequest{
		GrantToken: "opaque-hub-token-xyz",
		ArtifactID: "art_abc",
		UserID:     "user-alice",
		SessionID:  "hub_sess_99",
		Message:    "New update",
	})
	if err != nil {
		t.Fatalf("InjectMessage: %v", err)
	}
	if msg.MessageID != "hub_msg_77" || msg.SessionID != "hub_sess_99" {
		t.Fatalf("unexpected inject result: %+v", msg)
	}
	if gotPath != "/sessions/inject" || gotPayload["message"] != "New update" {
		t.Fatalf("unexpected inject request: path=%q payload=%+v", gotPath, gotPayload)
	}

	failMode = true
	_, err = client.InjectMessage(ctx, chathub.InjectMessageRequest{
		GrantToken: "opaque-hub-token-xyz",
		ArtifactID: "art_abc",
		UserID:     "user-alice",
		Message:    "Should fail",
	})
	if err == nil {
		t.Fatal("expected error when upstream returns 502")
	}
	if strings.Contains(err.Error(), "opaque-hub-token-xyz") {
		t.Fatalf("error message leaked grant token: %v", err)
	}
}
