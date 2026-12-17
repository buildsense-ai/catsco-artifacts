package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func (s *SQLiteStore) CreateAPIToken(ctx context.Context, rec APITokenRecord) (APITokenRecord, error) {
	if rec.Token.CreatedAt.IsZero() {
		rec.Token.CreatedAt = time.Now().UTC()
	}
	var lastUsedRaw, revokedRaw string
	if rec.Token.LastUsedAt != nil && !rec.Token.LastUsedAt.IsZero() {
		lastUsedRaw = rec.Token.LastUsedAt.UTC().Format(fixedRFC3339NanoUTC)
	}
	if rec.Token.RevokedAt != nil && !rec.Token.RevokedAt.IsZero() {
		revokedRaw = rec.Token.RevokedAt.UTC().Format(fixedRFC3339NanoUTC)
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO api_tokens (
			id, user_id, display_name, label, token_prefix, token_hash,
			created_at, last_used_at, revoked_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Token.ID,
		rec.Token.UserID,
		rec.Token.DisplayName,
		rec.Token.Label,
		rec.Token.TokenPrefix,
		rec.TokenHash,
		rec.Token.CreatedAt.UTC().Format(fixedRFC3339NanoUTC),
		lastUsedRaw,
		revokedRaw,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return APITokenRecord{}, ErrConflict
		}
		return APITokenRecord{}, fmt.Errorf("insert api token: %w", err)
	}
	return rec, nil
}

func (s *SQLiteStore) GetAPITokenByID(ctx context.Context, id string) (APITokenRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, display_name, label, token_prefix, token_hash,
		       created_at, last_used_at, revoked_at
		FROM api_tokens WHERE id = ?`, id)
	return scanAPIToken(row)
}

func (s *SQLiteStore) GetAPITokenByHash(ctx context.Context, tokenHash string) (APITokenRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, display_name, label, token_prefix, token_hash,
		       created_at, last_used_at, revoked_at
		FROM api_tokens WHERE token_hash = ?`, tokenHash)
	return scanAPIToken(row)
}

func (s *SQLiteStore) ListAPITokens(ctx context.Context, userID string, includeRevoked bool) ([]contract.APIToken, error) {
	query := `
		SELECT id, user_id, display_name, label, token_prefix, token_hash,
		       created_at, last_used_at, revoked_at
		FROM api_tokens WHERE user_id = ?`
	if !includeRevoked {
		query += ` AND revoked_at = ''`
	}
	query += ` ORDER BY created_at DESC, id ASC`

	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list api tokens: %w", err)
	}
	defer rows.Close()

	var out []contract.APIToken
	for rows.Next() {
		rec, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec.Token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api tokens: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) TouchAPITokenLastUsed(ctx context.Context, id string, usedAt time.Time) error {
	if usedAt.IsZero() {
		usedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE api_tokens SET last_used_at = ? WHERE id = ? AND revoked_at = ''`,
		usedAt.UTC().Format(fixedRFC3339NanoUTC),
		id,
	)
	if err != nil {
		return fmt.Errorf("touch api token last_used_at: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) RevokeAPIToken(ctx context.Context, id string, revokedAt time.Time) error {
	if revokedAt.IsZero() {
		revokedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND revoked_at = ''`,
		revokedAt.UTC().Format(fixedRFC3339NanoUTC),
		id,
	)
	if err != nil {
		return fmt.Errorf("revoke api token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Check whether the token does not exist at all vs was already revoked.
		if _, lookupErr := s.GetAPITokenByID(ctx, id); lookupErr != nil {
			return lookupErr
		}
	}
	return nil
}

func scanAPIToken(row rowScanner) (APITokenRecord, error) {
	var (
		rec         APITokenRecord
		createdRaw  string
		lastUsedRaw string
		revokedRaw  string
	)
	err := row.Scan(
		&rec.Token.ID,
		&rec.Token.UserID,
		&rec.Token.DisplayName,
		&rec.Token.Label,
		&rec.Token.TokenPrefix,
		&rec.TokenHash,
		&createdRaw,
		&lastUsedRaw,
		&revokedRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return APITokenRecord{}, ErrNotFound
		}
		return APITokenRecord{}, fmt.Errorf("scan api token: %w", err)
	}
	rec.Token.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	if lastUsedRaw != "" {
		if t, err := time.Parse(time.RFC3339Nano, lastUsedRaw); err == nil {
			rec.Token.LastUsedAt = &t
		}
	}
	if revokedRaw != "" {
		if t, err := time.Parse(time.RFC3339Nano, revokedRaw); err == nil {
			rec.Token.RevokedAt = &t
		}
	}
	return rec, nil
}

func (s *SQLiteStore) CreateDeviceCode(ctx context.Context, rec DeviceCodeRecord) (DeviceCodeRecord, error) {
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.Status == "" {
		rec.Status = contract.DeviceCodeStatusPending
	}

	// Best-effort cleanup of stale device codes older than 24 hours so the table stays bounded.
	cutoff := now.Add(-24 * time.Hour).Format(fixedRFC3339NanoUTC)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM cli_device_codes WHERE expires_at < ?`, cutoff)

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO cli_device_codes (
			device_code, user_code, label, status, user_id, display_name,
			token_id, token_prefix, minted_token_enc, expires_at, created_at,
			approved_at, consumed_at
		) VALUES (?, ?, ?, ?, '', '', '', '', '', ?, ?, '', '')`,
		rec.DeviceCode,
		rec.UserCode,
		rec.Label,
		string(rec.Status),
		rec.ExpiresAt.UTC().Format(fixedRFC3339NanoUTC),
		rec.CreatedAt.UTC().Format(fixedRFC3339NanoUTC),
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return DeviceCodeRecord{}, ErrConflict
		}
		return DeviceCodeRecord{}, fmt.Errorf("insert device code: %w", err)
	}
	return rec, nil
}

func (s *SQLiteStore) GetDeviceCode(ctx context.Context, deviceCode string) (DeviceCodeRecord, error) {
	rec, _, err := s.scanDeviceCode(s.db.QueryRowContext(ctx, `
		SELECT device_code, user_code, label, status, user_id, display_name,
		       token_id, token_prefix, minted_token_enc, expires_at, created_at,
		       approved_at, consumed_at
		FROM cli_device_codes WHERE device_code = ?`, deviceCode))
	return rec, err
}

func (s *SQLiteStore) ApproveDeviceCode(ctx context.Context, userCode string, approval DeviceApproval) (DeviceCodeRecord, error) {
	if approval.ApprovedAt.IsZero() {
		approval.ApprovedAt = time.Now().UTC()
	}
	encToken, err := s.cipher.Encrypt(approval.RawToken)
	if err != nil {
		return DeviceCodeRecord{}, fmt.Errorf("encrypt device flow token: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DeviceCodeRecord{}, fmt.Errorf("begin approve device tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rec, _, err := s.scanDeviceCode(tx.QueryRowContext(ctx, `
		SELECT device_code, user_code, label, status, user_id, display_name,
		       token_id, token_prefix, minted_token_enc, expires_at, created_at,
		       approved_at, consumed_at
		FROM cli_device_codes WHERE user_code = ?`, userCode))
	if err != nil {
		return DeviceCodeRecord{}, err
	}

	if rec.Status != contract.DeviceCodeStatusPending {
		return DeviceCodeRecord{}, ErrConflict
	}
	if approval.ApprovedAt.After(rec.ExpiresAt) {
		_, _ = tx.ExecContext(ctx, `
			UPDATE cli_device_codes SET status = ?, minted_token_enc = '' WHERE device_code = ?`,
			string(contract.DeviceCodeStatusExpired), rec.DeviceCode)
		_ = tx.Commit()
		return DeviceCodeRecord{}, ErrExpired
	}

	finalLabel := strings.TrimSpace(approval.Label)
	if finalLabel == "" {
		finalLabel = strings.TrimSpace(rec.Label)
	}
	if finalLabel == "" {
		finalLabel = "CLI Device"
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE cli_device_codes
		SET status = ?, label = ?, user_id = ?, display_name = ?,
		    token_id = ?, token_prefix = ?, minted_token_enc = ?, approved_at = ?
		WHERE device_code = ? AND status = ?`,
		string(contract.DeviceCodeStatusApproved),
		finalLabel,
		approval.UserID,
		approval.DisplayName,
		approval.TokenID,
		approval.TokenPrefix,
		encToken,
		approval.ApprovedAt.UTC().Format(fixedRFC3339NanoUTC),
		rec.DeviceCode,
		string(contract.DeviceCodeStatusPending),
	)
	if err != nil {
		return DeviceCodeRecord{}, fmt.Errorf("approve device code: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return DeviceCodeRecord{}, ErrConflict
	}

	if approval.TokenHash != "" {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO api_tokens (
				id, user_id, display_name, label, token_prefix, token_hash,
				created_at, last_used_at, revoked_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, '', '')`,
			approval.TokenID,
			approval.UserID,
			approval.DisplayName,
			finalLabel,
			approval.TokenPrefix,
			approval.TokenHash,
			approval.ApprovedAt.UTC().Format(fixedRFC3339NanoUTC),
		)
		if err != nil {
			return DeviceCodeRecord{}, fmt.Errorf("insert approved device api token: %w", err)
		}
	}

	updated, _, err := s.scanDeviceCode(tx.QueryRowContext(ctx, `
		SELECT device_code, user_code, label, status, user_id, display_name,
		       token_id, token_prefix, minted_token_enc, expires_at, created_at,
		       approved_at, consumed_at
		FROM cli_device_codes WHERE device_code = ?`, rec.DeviceCode))
	if err != nil {
		return DeviceCodeRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeviceCodeRecord{}, fmt.Errorf("commit approve device tx: %w", err)
	}
	return updated, nil
}

// ConsumeDeviceCode checks a device_code during polling:
// - If pending and unexpired: returns (rec, "", nil) with status=pending.
// - If expired: marks status=expired, clears any encrypted secret, returns (rec, "", ErrExpired).
// - If already consumed: returns (rec, "", ErrConflict).
// - If approved and unexpired: atomically transitions to consumed, wipes minted_token_enc,
//   and returns (rec, plaintextPAT, nil) exactly once.
func (s *SQLiteStore) ConsumeDeviceCode(ctx context.Context, deviceCode string, now time.Time) (DeviceCodeRecord, string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DeviceCodeRecord{}, "", fmt.Errorf("begin consume device tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rec, encToken, err := s.scanDeviceCode(tx.QueryRowContext(ctx, `
		SELECT device_code, user_code, label, status, user_id, display_name,
		       token_id, token_prefix, minted_token_enc, expires_at, created_at,
		       approved_at, consumed_at
		FROM cli_device_codes WHERE device_code = ?`, deviceCode))
	if err != nil {
		return DeviceCodeRecord{}, "", err
	}

	if rec.Status == contract.DeviceCodeStatusConsumed {
		return rec, "", ErrConflict
	}
	if rec.Status == contract.DeviceCodeStatusExpired || now.After(rec.ExpiresAt) {
		_, _ = tx.ExecContext(ctx, `
			UPDATE cli_device_codes SET status = ?, minted_token_enc = '' WHERE device_code = ?`,
			string(contract.DeviceCodeStatusExpired), rec.DeviceCode)
		_ = tx.Commit()
		rec.Status = contract.DeviceCodeStatusExpired
		return rec, "", ErrExpired
	}
	if rec.Status == contract.DeviceCodeStatusPending {
		return rec, "", nil
	}
	if rec.Status != contract.DeviceCodeStatusApproved || encToken == "" {
		return rec, "", ErrConflict
	}

	plainToken, err := s.cipher.Decrypt(encToken)
	if err != nil {
		return DeviceCodeRecord{}, "", fmt.Errorf("decrypt device flow token: %w", err)
	}

	consumedAt := now.UTC()
	res, err := tx.ExecContext(ctx, `
		UPDATE cli_device_codes
		SET status = ?, minted_token_enc = '', consumed_at = ?
		WHERE device_code = ? AND status = ?`,
		string(contract.DeviceCodeStatusConsumed),
		consumedAt.Format(fixedRFC3339NanoUTC),
		rec.DeviceCode,
		string(contract.DeviceCodeStatusApproved),
	)
	if err != nil {
		return DeviceCodeRecord{}, "", fmt.Errorf("consume device code: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return DeviceCodeRecord{}, "", ErrConflict
	}

	if err := tx.Commit(); err != nil {
		return DeviceCodeRecord{}, "", fmt.Errorf("commit consume device tx: %w", err)
	}
	rec.Status = contract.DeviceCodeStatusConsumed
	rec.ConsumedAt = &consumedAt
	return rec, plainToken, nil
}

func (s *SQLiteStore) scanDeviceCode(row rowScanner) (DeviceCodeRecord, string, error) {
	var (
		rec         DeviceCodeRecord
		status      string
		encToken    string
		expiresRaw  string
		createdRaw  string
		approvedRaw string
		consumedRaw string
	)
	err := row.Scan(
		&rec.DeviceCode,
		&rec.UserCode,
		&rec.Label,
		&status,
		&rec.UserID,
		&rec.DisplayName,
		&rec.TokenID,
		&rec.TokenPrefix,
		&encToken,
		&expiresRaw,
		&createdRaw,
		&approvedRaw,
		&consumedRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeviceCodeRecord{}, "", ErrNotFound
		}
		return DeviceCodeRecord{}, "", fmt.Errorf("scan device code: %w", err)
	}
	rec.Status = contract.DeviceCodeStatus(status)
	rec.ExpiresAt, _ = time.Parse(time.RFC3339Nano, expiresRaw)
	rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	if approvedRaw != "" {
		if t, err := time.Parse(time.RFC3339Nano, approvedRaw); err == nil {
			rec.ApprovedAt = &t
		}
	}
	if consumedRaw != "" {
		if t, err := time.Parse(time.RFC3339Nano, consumedRaw); err == nil {
			rec.ConsumedAt = &t
		}
	}
	return rec, encToken, nil
}
