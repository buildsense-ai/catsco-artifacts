package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	_ "modernc.org/sqlite"
)

func TestSQLiteAPITokensHashedAtRestAndRevocable(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "tokens.db")

	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	rawSecret := "catsco_pat_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(rawSecret))
	hashHex := hex.EncodeToString(sum[:])

	created, err := st.CreateAPIToken(ctx, store.APITokenRecord{
		Token: contract.APIToken{
			ID:          "tok_1",
			UserID:      "user-alice",
			DisplayName: "Alice",
			Label:       "MacBook Pro",
			TokenPrefix: rawSecret[:19],
		},
		TokenHash: hashHex,
	})
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	if created.Token.ID != "tok_1" || created.Token.TokenPrefix != "catsco_pat_01234567" {
		t.Fatalf("unexpected created token: %+v", created)
	}

	// Verify raw SQLite table stores only the SHA-256 hash, never the plaintext secret.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })

	var storedPrefix, storedHash string
	if err := rawDB.QueryRow(`SELECT token_prefix, token_hash FROM api_tokens WHERE id = ?`, "tok_1").Scan(&storedPrefix, &storedHash); err != nil {
		t.Fatalf("query api_tokens: %v", err)
	}
	if storedHash != hashHex {
		t.Fatalf("stored hash = %q, want %q", storedHash, hashHex)
	}
	if strings.Contains(storedHash, rawSecret) || strings.Contains(storedPrefix, rawSecret) {
		t.Fatalf("plaintext secret leaked into api_tokens row")
	}

	// Lookup by hash resolves the active token.
	got, err := st.GetAPITokenByHash(ctx, hashHex)
	if err != nil {
		t.Fatalf("GetAPITokenByHash: %v", err)
	}
	if got.Token.UserID != "user-alice" || got.Token.RevokedAt != nil {
		t.Fatalf("unexpected lookup result: %+v", got)
	}

	// Touch last_used_at updates timestamp.
	usedAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := st.TouchAPITokenLastUsed(ctx, "tok_1", usedAt); err != nil {
		t.Fatalf("TouchAPITokenLastUsed: %v", err)
	}
	got, err = st.GetAPITokenByID(ctx, "tok_1")
	if err != nil {
		t.Fatalf("GetAPITokenByID: %v", err)
	}
	if got.Token.LastUsedAt == nil || !got.Token.LastUsedAt.Equal(usedAt) {
		t.Fatalf("expected last_used_at=%v, got %v", usedAt, got.Token.LastUsedAt)
	}

	// Revoke token sets revoked_at and hides it from default active listing.
	revokedAt := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
	if err := st.RevokeAPIToken(ctx, "tok_1", revokedAt); err != nil {
		t.Fatalf("RevokeAPIToken: %v", err)
	}
	activeTokens, err := st.ListAPITokens(ctx, "user-alice", false)
	if err != nil {
		t.Fatalf("ListAPITokens(active): %v", err)
	}
	if len(activeTokens) != 0 {
		t.Fatalf("expected 0 active tokens after revoke, got %d", len(activeTokens))
	}
	allTokens, err := st.ListAPITokens(ctx, "user-alice", true)
	if err != nil {
		t.Fatalf("ListAPITokens(all): %v", err)
	}
	if len(allTokens) != 1 || allTokens[0].RevokedAt == nil {
		t.Fatalf("expected 1 revoked token in audit list, got %+v", allTokens)
	}
}

func TestSQLiteDeviceCodeLifecycleAndOneTimeConsume(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "device.db")

	st, err := store.OpenSQLiteWithOptions(dbPath, store.Options{
		EncryptionKey: "test-device-flow-encryption-key",
	})
	if err != nil {
		t.Fatalf("OpenSQLiteWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Now().UTC()
	dc, err := st.CreateDeviceCode(ctx, store.DeviceCodeRecord{
		DeviceCode: "dev_secret_code_1",
		UserCode:   "ABCD-EFGH",
		Label:      "CLI Laptop",
		ExpiresAt:  now.Add(10 * time.Minute),
		CreatedAt:  now,
	})
	if err != nil {
		t.Fatalf("CreateDeviceCode: %v", err)
	}
	if dc.Status != contract.DeviceCodeStatusPending {
		t.Fatalf("expected pending status, got %q", dc.Status)
	}

	rawPAT := "catsco_pat_fedcba9876543210fedcba9876543210"
	patSum := sha256.Sum256([]byte(rawPAT))
	patHash := hex.EncodeToString(patSum[:])
	approved, err := st.ApproveDeviceCode(ctx, "ABCD-EFGH", store.DeviceApproval{
		UserID:      "user-alice",
		DisplayName: "Alice",
		Label:       "Alice Laptop",
		TokenID:     "tok_dev_1",
		TokenPrefix: rawPAT[:19],
		TokenHash:   patHash,
		RawToken:    rawPAT,
		ApprovedAt:  now.Add(5 * time.Second),
	})
	if err != nil {
		t.Fatalf("ApproveDeviceCode: %v", err)
	}
	if approved.Status != contract.DeviceCodeStatusApproved || approved.UserID != "user-alice" {
		t.Fatalf("unexpected approved record: %+v", approved)
	}
	// Verify the PAT was atomically persisted in api_tokens.
	if tokRec, err := st.GetAPITokenByHash(ctx, patHash); err != nil || tokRec.Token.ID != "tok_dev_1" {
		t.Fatalf("expected atomically persisted api_token tok_dev_1, got rec=%+v err=%v", tokRec, err)
	}

	// Verify raw SQLite column encrypts minted_token_enc at rest.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })
	var encCol string
	if err := rawDB.QueryRow(`SELECT minted_token_enc FROM cli_device_codes WHERE device_code = ?`, "dev_secret_code_1").Scan(&encCol); err != nil {
		t.Fatalf("query cli_device_codes: %v", err)
	}
	if strings.Contains(encCol, rawPAT) || !strings.HasPrefix(encCol, "enc:v1:") {
		t.Fatalf("minted_token_enc not properly encrypted: %q", encCol)
	}

	// Second approval must fail with ErrConflict and NOT create an orphan PAT.
	dupSum := sha256.Sum256([]byte("catsco_pat_duplicate_attempt"))
	if _, err := st.ApproveDeviceCode(ctx, "ABCD-EFGH", store.DeviceApproval{
		UserID:      "user-bob",
		DisplayName: "Bob",
		TokenID:     "tok_dev_2",
		TokenPrefix: rawPAT[:19],
		TokenHash:   hex.EncodeToString(dupSum[:]),
		RawToken:    rawPAT,
		ApprovedAt:  now.Add(6 * time.Second),
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate approval, got %v", err)
	}
	if _, err := st.GetAPITokenByID(ctx, "tok_dev_2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no orphan token tok_dev_2 on duplicate approval, got err=%v", err)
	}

	// First consume returns the plaintext PAT once and wipes minted_token_enc.
	consumed, tokenOnce, err := st.ConsumeDeviceCode(ctx, "dev_secret_code_1", now.Add(10*time.Second))
	if err != nil {
		t.Fatalf("ConsumeDeviceCode: %v", err)
	}
	if consumed.Status != contract.DeviceCodeStatusConsumed || tokenOnce != rawPAT {
		t.Fatalf("unexpected consume result: status=%q token=%q", consumed.Status, tokenOnce)
	}
	if err := rawDB.QueryRow(`SELECT minted_token_enc FROM cli_device_codes WHERE device_code = ?`, "dev_secret_code_1").Scan(&encCol); err != nil {
		t.Fatalf("query after consume: %v", err)
	}
	if encCol != "" {
		t.Fatalf("expected minted_token_enc wiped after consume, got %q", encCol)
	}

	// Replay consume must return ErrConflict with empty token.
	_, replayTok, err := st.ConsumeDeviceCode(ctx, "dev_secret_code_1", now.Add(11*time.Second))
	if !errors.Is(err, store.ErrConflict) || replayTok != "" {
		t.Fatalf("expected ErrConflict + empty token on replay, got err=%v token=%q", err, replayTok)
	}
}
