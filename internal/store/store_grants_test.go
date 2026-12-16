package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	_ "modernc.org/sqlite"
)

func TestSQLiteSessionGrantsEncryptedAtRestAndIsolated(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "grants.db")
	key := "test-encryption-key-for-session-grants-v1"

	st, err := store.OpenSQLiteWithOptions(dbPath, store.Options{
		EncryptionKey: key,
	})
	if err != nil {
		t.Fatalf("OpenSQLiteWithOptions: %v", err)
	}

	// Create two Artifacts to verify (artifact_id, user_id) isolation and cascade delete.
	art1, err := st.CreateArtifact(ctx, contract.Artifact{
		ID:         "art_1",
		Slug:       "app-one",
		Title:      "App One",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityPublic,
	})
	if err != nil {
		t.Fatalf("CreateArtifact 1: %v", err)
	}
	art2, err := st.CreateArtifact(ctx, contract.Artifact{
		ID:         "art_2",
		Slug:       "app-two",
		Title:      "App Two",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityPublic,
	})
	if err != nil {
		t.Fatalf("CreateArtifact 2: %v", err)
	}

	rawToken := "catsco-live-grant-token-super-secret-998877"
	rec, created, err := st.UpsertSessionGrant(ctx, store.SessionGrantRecord{
		Grant: contract.SessionGrant{
			ID:                 "grt_alice_1",
			ArtifactID:         art1.ID,
			UserID:             "user-alice",
			Status:             contract.GrantStatusActive,
			TargetSessionID:    "sess_alice_main",
			HarnessLabel:       "Claude Code",
			AllowCreateSession: true,
			BurstLimit:         5,
			HourlyLimit:        60,
			DailyLimit:         300,
		},
		GrantToken: rawToken,
	})
	if err != nil {
		t.Fatalf("UpsertSessionGrant: %v", err)
	}
	if !created {
		t.Fatal("expected created=true for initial upsert")
	}
	if rec.GrantToken != rawToken {
		t.Fatalf("expected decrypted token %q, got %q", rawToken, rec.GrantToken)
	}

	// Verify raw SQLite column does NOT store plaintext token.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })

	var storedCiphertext string
	if err := rawDB.QueryRow(`SELECT grant_token_enc FROM session_grants WHERE id = ?`, rec.Grant.ID).Scan(&storedCiphertext); err != nil {
		t.Fatalf("query raw grant_token_enc: %v", err)
	}
	if strings.Contains(storedCiphertext, rawToken) || storedCiphertext == rawToken {
		t.Fatalf("grant_token_enc contains plaintext token: %q", storedCiphertext)
	}
	if !strings.HasPrefix(storedCiphertext, "enc:v1:") {
		t.Fatalf("expected enc:v1: prefix on encrypted token, got %q", storedCiphertext)
	}

	// Bob on art1 must not match Alice's grant; Alice on art2 must not match art1's grant.
	if _, err := st.GetSessionGrantByArtifactAndUser(ctx, art1.ID, "user-bob"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for bob on art1, got %v", err)
	}
	if _, err := st.GetSessionGrantByArtifactAndUser(ctx, art2.ID, "user-alice"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for alice on art2, got %v", err)
	}

	// Re-open with same key -> decrypts cleanly.
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	stReopened, err := store.OpenSQLiteWithOptions(dbPath, store.Options{EncryptionKey: key})
	if err != nil {
		t.Fatalf("reopen with same key: %v", err)
	}
	t.Cleanup(func() { _ = stReopened.Close() })

	loaded, err := stReopened.GetSessionGrantByArtifactAndUser(ctx, art1.ID, "user-alice")
	if err != nil {
		t.Fatalf("GetSessionGrantByArtifactAndUser after reopen: %v", err)
	}
	if loaded.GrantToken != rawToken {
		t.Fatalf("expected decrypted token %q after reopen, got %q", rawToken, loaded.GrantToken)
	}

	// Re-open with WRONG key -> decryption fails.
	stWrongKey, err := store.OpenSQLiteWithOptions(dbPath, store.Options{EncryptionKey: "completely-different-key"})
	if err != nil {
		t.Fatalf("open with wrong key: %v", err)
	}
	t.Cleanup(func() { _ = stWrongKey.Close() })
	if _, err := stWrongKey.GetSessionGrantByArtifactAndUser(ctx, art1.ID, "user-alice"); err == nil {
		t.Fatal("expected decryption failure with wrong encryption key")
	}

	// Update pause status & quotas without losing grant token.
	loaded.Grant.Status = contract.GrantStatusPaused
	loaded.Grant.HourlyLimit = 120
	loaded.Grant.DailyLimit = 500
	updated, err := stReopened.UpdateSessionGrant(ctx, loaded)
	if err != nil {
		t.Fatalf("UpdateSessionGrant: %v", err)
	}
	if updated.Grant.Status != contract.GrantStatusPaused || updated.Grant.HourlyLimit != 120 || updated.GrantToken != rawToken {
		t.Fatalf("unexpected updated grant: %+v", updated)
	}

	// Injection ledger: idempotency + windowed count.
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := stReopened.RecordGrantInjection(ctx, store.GrantInjection{
		GrantID:        updated.Grant.ID,
		ArtifactID:     art1.ID,
		UserID:         "user-alice",
		Operation:      "inject_message",
		IdempotencyKey: "idem-1",
		ResponseJSON:   `{"message_id":"msg_1"}`,
		CreatedAt:      t0,
	}); err != nil {
		t.Fatalf("RecordGrantInjection 1: %v", err)
	}
	if err := stReopened.RecordGrantInjection(ctx, store.GrantInjection{
		GrantID:        updated.Grant.ID,
		ArtifactID:     art1.ID,
		UserID:         "user-alice",
		Operation:      "inject_message",
		IdempotencyKey: "idem-2",
		ResponseJSON:   `{"message_id":"msg_2"}`,
		CreatedAt:      t0.Add(30 * time.Second),
	}); err != nil {
		t.Fatalf("RecordGrantInjection 2: %v", err)
	}

	gotIdem, err := stReopened.GetGrantInjectionByIdempotencyKey(ctx, updated.Grant.ID, "inject_message", "idem-1")
	if err != nil {
		t.Fatalf("GetGrantInjectionByIdempotencyKey: %v", err)
	}
	if gotIdem.ResponseJSON != `{"message_id":"msg_1"}` {
		t.Fatalf("unexpected idempotent response: %q", gotIdem.ResponseJSON)
	}

	cnt, oldest, err := stReopened.CountGrantInjectionsSince(ctx, updated.Grant.ID, t0.Add(10*time.Second))
	if err != nil {
		t.Fatalf("CountGrantInjectionsSince: %v", err)
	}
	if cnt != 1 || !oldest.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("expected count=1 oldest=+30s, got count=%d oldest=%v", cnt, oldest)
	}

	// Deleting the Artifact cascades and deletes its Session Grants.
	if err := stReopened.DeleteArtifact(ctx, art1.ID); err != nil {
		t.Fatalf("DeleteArtifact: %v", err)
	}
	if _, err := stReopened.GetSessionGrantByID(ctx, updated.Grant.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected cascaded ErrNotFound after artifact deletion, got %v", err)
	}
}
