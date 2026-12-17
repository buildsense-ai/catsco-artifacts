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

func TestSQLiteSessionGrantModeMigrationAndPersistence(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	key := "migration-test-encryption-key-v1"
	rawToken := "legacy-v1-grant-token-secret"

	// Produce a valid encrypted grant_token_enc value using the public store seam
	// so our simulated V1 database has a genuine encrypted row without touching internals.
	seedPath := filepath.Join(tmpDir, "seed.db")
	seedStore, err := store.OpenSQLiteWithOptions(seedPath, store.Options{EncryptionKey: key})
	if err != nil {
		t.Fatalf("open seed store: %v", err)
	}
	if _, err := seedStore.CreateArtifact(ctx, contract.Artifact{
		ID:         "art_seed",
		Slug:       "seed-app",
		Title:      "Seed",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityPublic,
	}); err != nil {
		t.Fatalf("seed artifact: %v", err)
	}
	if _, _, err := seedStore.UpsertSessionGrant(ctx, store.SessionGrantRecord{
		Grant: contract.SessionGrant{
			ID:                 "grt_seed",
			ArtifactID:         "art_seed",
			UserID:             "user-alice",
			Status:             contract.GrantStatusActive,
			TargetSessionID:    "sess_legacy",
			HarnessLabel:       "Legacy Harness",
			AllowCreateSession: true,
			BurstLimit:         5,
			HourlyLimit:        60,
			DailyLimit:         300,
		},
		GrantToken: rawToken,
	}); err != nil {
		t.Fatalf("seed grant: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	seedRaw, err := sql.Open("sqlite", seedPath)
	if err != nil {
		t.Fatalf("open seed raw: %v", err)
	}
	var encToken string
	if err := seedRaw.QueryRow(`SELECT grant_token_enc FROM session_grants WHERE id = 'grt_seed'`).Scan(&encToken); err != nil {
		t.Fatalf("read seed ciphertext: %v", err)
	}
	_ = seedRaw.Close()

	// Create a legacy V1 SQLite DB whose session_grants table has NO mode column.
	legacyPath := filepath.Join(tmpDir, "legacy-v1.db")
	legacyDB, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	legacyV1Schema := `
CREATE TABLE artifacts (
	id TEXT PRIMARY KEY,
	slug TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	owner_id TEXT NOT NULL,
	visibility TEXT NOT NULL,
	mode TEXT NOT NULL DEFAULT '',
	live_release_id TEXT NOT NULL DEFAULT '',
	always_on INTEGER NOT NULL DEFAULT 0,
	forked_from_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE session_grants (
	id TEXT PRIMARY KEY,
	artifact_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	grant_token_enc TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'active',
	target_session_id TEXT NOT NULL DEFAULT '',
	harness_label TEXT NOT NULL DEFAULT '',
	allow_create_session INTEGER NOT NULL DEFAULT 1,
	burst_limit INTEGER NOT NULL DEFAULT 5,
	hourly_limit INTEGER NOT NULL DEFAULT 60,
	daily_limit INTEGER NOT NULL DEFAULT 300,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY(artifact_id) REFERENCES artifacts(id) ON DELETE CASCADE,
	UNIQUE(artifact_id, user_id)
);`
	if _, err := legacyDB.Exec(legacyV1Schema); err != nil {
		t.Fatalf("create legacy v1 schema: %v", err)
	}
	if _, err := legacyDB.Exec(`
		INSERT INTO artifacts (id, slug, title, owner_id, visibility, created_at, updated_at)
		VALUES ('art_legacy', 'legacy-app', 'Legacy App', 'user-alice', 'public', ?, ?)`, now, now); err != nil {
		t.Fatalf("insert legacy artifact: %v", err)
	}
	if _, err := legacyDB.Exec(`
		INSERT INTO session_grants (
			id, artifact_id, user_id, grant_token_enc, status,
			target_session_id, harness_label, allow_create_session,
			burst_limit, hourly_limit, daily_limit, created_at, updated_at
		) VALUES ('grt_legacy', 'art_legacy', 'user-alice', ?, 'active', 'sess_legacy', 'Legacy Harness', 1, 5, 60, 300, ?, ?)`,
		encToken, now, now); err != nil {
		t.Fatalf("insert legacy grant: %v", err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	// Opening with current OpenSQLiteWithOptions must migrate cleanly and backfill mode='pinned_session'.
	migrated, err := store.OpenSQLiteWithOptions(legacyPath, store.Options{EncryptionKey: key})
	if err != nil {
		t.Fatalf("OpenSQLiteWithOptions on legacy V1 DB: %v", err)
	}
	gotByID, err := migrated.GetSessionGrantByID(ctx, "grt_legacy")
	if err != nil {
		t.Fatalf("GetSessionGrantByID after migration: %v", err)
	}
	if gotByID.Grant.Mode != contract.GrantModePinnedSession {
		t.Fatalf("expected legacy grant mode to default to pinned_session, got %q", gotByID.Grant.Mode)
	}
	if gotByID.GrantToken != rawToken {
		t.Fatalf("expected decrypted token %q after migration, got %q", rawToken, gotByID.GrantToken)
	}

	gotByUser, err := migrated.GetSessionGrantByArtifactAndUser(ctx, "art_legacy", "user-alice")
	if err != nil {
		t.Fatalf("GetSessionGrantByArtifactAndUser after migration: %v", err)
	}
	if gotByUser.Grant.Mode != contract.GrantModePinnedSession {
		t.Fatalf("expected pinned_session from GetByArtifactAndUser, got %q", gotByUser.Grant.Mode)
	}

	listed, err := migrated.ListSessionGrants(ctx, store.GrantFilter{UserID: "user-alice"})
	if err != nil || len(listed) != 1 || listed[0].Grant.Mode != contract.GrantModePinnedSession {
		t.Fatalf("expected 1 listed legacy grant with mode=pinned_session, got len=%d err=%v recs=%+v", len(listed), err, listed)
	}

	// Update mode to follow_active and verify persistence across reopen (also tests migration idempotency).
	gotByID.Grant.Mode = contract.GrantModeFollowActive
	gotByID.GrantToken = "" // preserve encrypted token
	updated, err := migrated.UpdateSessionGrant(ctx, gotByID)
	if err != nil {
		t.Fatalf("UpdateSessionGrant mode=follow_active: %v", err)
	}
	if updated.Grant.Mode != contract.GrantModeFollowActive || updated.GrantToken != rawToken {
		t.Fatalf("expected mode=follow_active and preserved token, got %+v", updated)
	}
	if err := migrated.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}

	// Re-open the already-migrated DB to confirm idempotency and durability.
	reopened, err := store.OpenSQLiteWithOptions(legacyPath, store.Options{EncryptionKey: key})
	if err != nil {
		t.Fatalf("reopen migrated DB: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	afterReopen, err := reopened.GetSessionGrantByID(ctx, "grt_legacy")
	if err != nil {
		t.Fatalf("GetSessionGrantByID after reopen: %v", err)
	}
	if afterReopen.Grant.Mode != contract.GrantModeFollowActive {
		t.Fatalf("expected follow_active after reopen, got %q", afterReopen.Grant.Mode)
	}

	// Upsert on existing (art_legacy, user-alice) switches mode back to pinned_session cleanly.
	upserted, created, err := reopened.UpsertSessionGrant(ctx, store.SessionGrantRecord{
		Grant: contract.SessionGrant{
			ID:                 "grt_ignored_on_update",
			ArtifactID:         "art_legacy",
			UserID:             "user-alice",
			Status:             contract.GrantStatusActive,
			Mode:               contract.GrantModePinnedSession,
			TargetSessionID:    "sess_new",
			AllowCreateSession: false,
			BurstLimit:         5,
			HourlyLimit:        60,
			DailyLimit:         300,
		},
		GrantToken: "rotated-token",
	})
	if err != nil {
		t.Fatalf("UpsertSessionGrant update mode: %v", err)
	}
	if created {
		t.Fatal("expected created=false on upsert of existing grant")
	}
	if upserted.Grant.Mode != contract.GrantModePinnedSession || upserted.Grant.TargetSessionID != "sess_new" {
		t.Fatalf("unexpected upserted grant: %+v", upserted)
	}
}
