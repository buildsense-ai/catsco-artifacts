package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS artifacts (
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

CREATE TABLE IF NOT EXISTS releases (
	id TEXT PRIMARY KEY,
	artifact_id TEXT NOT NULL,
	version INTEGER NOT NULL,
	commit_sha TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL,
	status TEXT NOT NULL,
	manifest_json TEXT NOT NULL DEFAULT '',
	storage_path TEXT NOT NULL DEFAULT '',
	build_log TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY(artifact_id) REFERENCES artifacts(id) ON DELETE CASCADE,
	UNIQUE(artifact_id, version)
);

CREATE INDEX IF NOT EXISTS idx_artifacts_owner ON artifacts(owner_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_visibility ON artifacts(visibility);
CREATE INDEX IF NOT EXISTS idx_releases_artifact ON releases(artifact_id, version DESC);

CREATE TABLE IF NOT EXISTS session_grants (
	id TEXT PRIMARY KEY,
	artifact_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	grant_token_enc TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'active',
	mode TEXT NOT NULL DEFAULT 'pinned_session',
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
);

CREATE INDEX IF NOT EXISTS idx_session_grants_user ON session_grants(user_id);
CREATE INDEX IF NOT EXISTS idx_session_grants_artifact ON session_grants(artifact_id);

CREATE TABLE IF NOT EXISTS grant_injections (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	grant_id TEXT NOT NULL,
	artifact_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	operation TEXT NOT NULL,
	idempotency_key TEXT NOT NULL DEFAULT '',
	response_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY(grant_id) REFERENCES session_grants(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_grant_injections_grant_time ON grant_injections(grant_id, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_grant_injections_idem ON grant_injections(grant_id, operation, idempotency_key) WHERE idempotency_key != '';

CREATE TABLE IF NOT EXISTS schedule_runs (
	artifact_id TEXT NOT NULL,
	schedule_name TEXT NOT NULL,
	last_run_at TEXT NOT NULL,
	last_status INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (artifact_id, schedule_name),
	FOREIGN KEY(artifact_id) REFERENCES artifacts(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS api_tokens (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	label TEXT NOT NULL DEFAULT '',
	token_prefix TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL DEFAULT '',
	revoked_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_api_tokens_user ON api_tokens(user_id, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens(token_hash);

CREATE TABLE IF NOT EXISTS cli_device_codes (
	device_code TEXT PRIMARY KEY,
	user_code TEXT NOT NULL UNIQUE,
	label TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	user_id TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL DEFAULT '',
	token_id TEXT NOT NULL DEFAULT '',
	token_prefix TEXT NOT NULL DEFAULT '',
	minted_token_enc TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL,
	approved_at TEXT NOT NULL DEFAULT '',
	consumed_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_cli_device_codes_expires ON cli_device_codes(expires_at);
`

// SQLiteStore implements Store using pure-Go SQLite in WAL mode.
type SQLiteStore struct {
	db     *sql.DB
	cipher *tokenCipher
}

// OpenSQLite opens (or creates) a SQLite database at path with WAL mode enabled,
// using the default development encryption key for Session Grant tokens.
func OpenSQLite(path string) (*SQLiteStore, error) {
	return OpenSQLiteWithOptions(path, Options{})
}

// OpenSQLiteWithOptions opens (or creates) a SQLite database at path with WAL
// mode enabled, configured grant encryption key, and idempotent schema setup.
func OpenSQLiteWithOptions(path string, opts Options) (*SQLiteStore, error) {
	cipher, err := newTokenCipher(opts.EncryptionKey)
	if err != nil {
		return nil, err
	}

	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create sqlite dir: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite handles writes serially; a single connection avoids SQLITE_BUSY
	// contention under concurrent requests while WAL allows concurrent reads.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %q: %w", p, err)
		}
	}

	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	if err := migrateSchema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate schema: %w", err)
	}

	return &SQLiteStore{db: db, cipher: cipher}, nil
}

func migrateSchema(db *sql.DB) error {
	hasMode, err := tableHasColumn(db, "session_grants", "mode")
	if err != nil {
		return fmt.Errorf("inspect session_grants columns: %w", err)
	}
	if !hasMode {
		if _, err := db.Exec(`ALTER TABLE session_grants ADD COLUMN mode TEXT NOT NULL DEFAULT 'pinned_session'`); err != nil {
			return fmt.Errorf("add session_grants.mode column: %w", err)
		}
	}
	return nil
}

func tableHasColumn(db *sql.DB, tableName, colName string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s);", tableName))
	if err != nil {
		return false, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, colName) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close closes the underlying SQLite database handle.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) CreateArtifact(ctx context.Context, art contract.Artifact) (contract.Artifact, error) {
	now := time.Now().UTC()
	if art.CreatedAt.IsZero() {
		art.CreatedAt = now
	}
	if art.UpdatedAt.IsZero() {
		art.UpdatedAt = art.CreatedAt
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO artifacts (
			id, slug, title, description, owner_id, visibility, mode,
			live_release_id, always_on, forked_from_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		art.ID,
		art.Slug,
		art.Title,
		art.Description,
		art.OwnerID,
		string(art.Visibility),
		string(art.Mode),
		art.LiveReleaseID,
		boolToInt(art.AlwaysOn),
		art.ForkedFromID,
		art.CreatedAt.Format(time.RFC3339Nano),
		art.UpdatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return contract.Artifact{}, ErrConflict
		}
		return contract.Artifact{}, fmt.Errorf("insert artifact: %w", err)
	}
	return art, nil
}

func (s *SQLiteStore) GetArtifactByID(ctx context.Context, id string) (contract.Artifact, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, slug, title, description, owner_id, visibility, mode,
		       live_release_id, always_on, forked_from_id, created_at, updated_at
		FROM artifacts WHERE id = ?`, id)
	return scanArtifact(row)
}

func (s *SQLiteStore) GetArtifactBySlug(ctx context.Context, slug string) (contract.Artifact, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, slug, title, description, owner_id, visibility, mode,
		       live_release_id, always_on, forked_from_id, created_at, updated_at
		FROM artifacts WHERE slug = ?`, slug)
	return scanArtifact(row)
}

func (s *SQLiteStore) UpdateArtifact(ctx context.Context, art contract.Artifact) (contract.Artifact, error) {
	art.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE artifacts
		SET title = ?, description = ?, visibility = ?, mode = ?,
		    live_release_id = ?, always_on = ?, updated_at = ?
		WHERE id = ?`,
		art.Title,
		art.Description,
		string(art.Visibility),
		string(art.Mode),
		art.LiveReleaseID,
		boolToInt(art.AlwaysOn),
		art.UpdatedAt.Format(time.RFC3339Nano),
		art.ID,
	)
	if err != nil {
		return contract.Artifact{}, fmt.Errorf("update artifact: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return contract.Artifact{}, ErrNotFound
	}
	return s.GetArtifactByID(ctx, art.ID)
}

func (s *SQLiteStore) DeleteArtifact(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM artifacts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete artifact: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) ListArtifacts(ctx context.Context, filter ListFilter) ([]contract.Artifact, error) {
	var clauses []string
	var args []any
	if filter.OwnerID != "" {
		clauses = append(clauses, "owner_id = ?")
		args = append(args, filter.OwnerID)
	}
	if filter.Visibility != "" {
		clauses = append(clauses, "visibility = ?")
		args = append(args, string(filter.Visibility))
	}

	query := `
		SELECT id, slug, title, description, owner_id, visibility, mode,
		       live_release_id, always_on, forked_from_id, created_at, updated_at
		FROM artifacts`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()

	var out []contract.Artifact
	for rows.Next() {
		art, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, art)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artifacts: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) CreateRelease(ctx context.Context, rel contract.Release) (contract.Release, error) {
	if rel.CreatedAt.IsZero() {
		rel.CreatedAt = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contract.Release{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var nextVersion int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) + 1 FROM releases WHERE artifact_id = ?`,
		rel.ArtifactID,
	).Scan(&nextVersion); err != nil {
		return contract.Release{}, fmt.Errorf("next release version: %w", err)
	}
	rel.Version = nextVersion

	_, err = tx.ExecContext(ctx, `
		INSERT INTO releases (
			id, artifact_id, version, commit_sha, mode, status,
			manifest_json, storage_path, build_log, error_message, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rel.ID,
		rel.ArtifactID,
		rel.Version,
		rel.CommitSHA,
		string(rel.Mode),
		string(rel.Status),
		rel.ManifestJSON,
		rel.StoragePath,
		rel.BuildLog,
		rel.ErrorMessage,
		rel.CreatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return contract.Release{}, fmt.Errorf("insert release: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return contract.Release{}, fmt.Errorf("commit release: %w", err)
	}
	return rel, nil
}

func (s *SQLiteStore) UpdateRelease(ctx context.Context, rel contract.Release) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE releases
		SET commit_sha = ?, mode = ?, status = ?, manifest_json = ?,
		    storage_path = ?, build_log = ?, error_message = ?
		WHERE id = ? AND artifact_id = ?`,
		rel.CommitSHA,
		string(rel.Mode),
		string(rel.Status),
		rel.ManifestJSON,
		rel.StoragePath,
		rel.BuildLog,
		rel.ErrorMessage,
		rel.ID,
		rel.ArtifactID,
	)
	if err != nil {
		return fmt.Errorf("update release: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) GetRelease(ctx context.Context, artifactID, releaseID string) (contract.Release, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, artifact_id, version, commit_sha, mode, status,
		       manifest_json, storage_path, build_log, error_message, created_at
		FROM releases WHERE artifact_id = ? AND id = ?`, artifactID, releaseID)
	return scanRelease(row)
}

func (s *SQLiteStore) ListReleases(ctx context.Context, artifactID string) ([]contract.Release, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, artifact_id, version, commit_sha, mode, status,
		       manifest_json, storage_path, build_log, error_message, created_at
		FROM releases WHERE artifact_id = ? ORDER BY version DESC`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("list releases: %w", err)
	}
	defer rows.Close()

	var out []contract.Release
	for rows.Next() {
		rel, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate releases: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) PromoteRelease(ctx context.Context, artifactID, releaseID string, mode contract.HostingMode) (contract.Artifact, contract.Release, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, fmt.Errorf("begin promote tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE releases SET status = ? WHERE artifact_id = ? AND status = ? AND id != ?`,
		string(contract.ReleaseStatusSuperseded),
		artifactID,
		string(contract.ReleaseStatusLive),
		releaseID,
	); err != nil {
		return contract.Artifact{}, contract.Release{}, fmt.Errorf("supersede old release: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE releases SET status = ?, mode = ? WHERE artifact_id = ? AND id = ?`,
		string(contract.ReleaseStatusLive),
		string(mode),
		artifactID,
		releaseID,
	)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, fmt.Errorf("mark release live: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return contract.Artifact{}, contract.Release{}, ErrNotFound
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err = tx.ExecContext(ctx, `
		UPDATE artifacts SET live_release_id = ?, mode = ?, updated_at = ? WHERE id = ?`,
		releaseID,
		string(mode),
		now,
		artifactID,
	)
	if err != nil {
		return contract.Artifact{}, contract.Release{}, fmt.Errorf("update artifact live pointer: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return contract.Artifact{}, contract.Release{}, ErrNotFound
	}

	art, err := scanArtifact(tx.QueryRowContext(ctx, `
		SELECT id, slug, title, description, owner_id, visibility, mode,
		       live_release_id, always_on, forked_from_id, created_at, updated_at
		FROM artifacts WHERE id = ?`, artifactID))
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}
	rel, err := scanRelease(tx.QueryRowContext(ctx, `
		SELECT id, artifact_id, version, commit_sha, mode, status,
		       manifest_json, storage_path, build_log, error_message, created_at
		FROM releases WHERE artifact_id = ? AND id = ?`, artifactID, releaseID))
	if err != nil {
		return contract.Artifact{}, contract.Release{}, err
	}

	if err := tx.Commit(); err != nil {
		return contract.Artifact{}, contract.Release{}, fmt.Errorf("commit promote tx: %w", err)
	}
	return art, rel, nil
}

func (s *SQLiteStore) UpsertSessionGrant(ctx context.Context, rec SessionGrantRecord) (SessionGrantRecord, bool, error) {
	encToken, err := s.cipher.Encrypt(rec.GrantToken)
	if err != nil {
		return SessionGrantRecord{}, false, err
	}
	now := time.Now().UTC()
	if rec.Grant.CreatedAt.IsZero() {
		rec.Grant.CreatedAt = now
	}
	rec.Grant.UpdatedAt = now
	if rec.Grant.Status == "" {
		rec.Grant.Status = contract.GrantStatusActive
	}
	mode, err := contract.NormalizeGrantMode(rec.Grant.Mode)
	if err != nil {
		return SessionGrantRecord{}, false, err
	}
	rec.Grant.Mode = mode

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionGrantRecord{}, false, fmt.Errorf("begin upsert grant tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existingID string
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM session_grants WHERE artifact_id = ? AND user_id = ?`,
		rec.Grant.ArtifactID, rec.Grant.UserID,
	).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SessionGrantRecord{}, false, fmt.Errorf("lookup existing session grant: %w", err)
	}

	created := errors.Is(err, sql.ErrNoRows)
	if created {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO session_grants (
				id, artifact_id, user_id, grant_token_enc, status, mode,
				target_session_id, harness_label, allow_create_session,
				burst_limit, hourly_limit, daily_limit, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.Grant.ID,
			rec.Grant.ArtifactID,
			rec.Grant.UserID,
			encToken,
			string(rec.Grant.Status),
			string(rec.Grant.Mode),
			rec.Grant.TargetSessionID,
			rec.Grant.HarnessLabel,
			boolToInt(rec.Grant.AllowCreateSession),
			rec.Grant.BurstLimit,
			rec.Grant.HourlyLimit,
			rec.Grant.DailyLimit,
			rec.Grant.CreatedAt.Format(time.RFC3339Nano),
			rec.Grant.UpdatedAt.Format(time.RFC3339Nano),
		)
		if err != nil {
			return SessionGrantRecord{}, false, fmt.Errorf("insert session grant: %w", err)
		}
		existingID = rec.Grant.ID
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE session_grants
			SET grant_token_enc = ?, status = ?, mode = ?, target_session_id = ?, harness_label = ?,
			    allow_create_session = ?, burst_limit = ?, hourly_limit = ?, daily_limit = ?, updated_at = ?
			WHERE id = ?`,
			encToken,
			string(rec.Grant.Status),
			string(rec.Grant.Mode),
			rec.Grant.TargetSessionID,
			rec.Grant.HarnessLabel,
			boolToInt(rec.Grant.AllowCreateSession),
			rec.Grant.BurstLimit,
			rec.Grant.HourlyLimit,
			rec.Grant.DailyLimit,
			rec.Grant.UpdatedAt.Format(time.RFC3339Nano),
			existingID,
		)
		if err != nil {
			return SessionGrantRecord{}, false, fmt.Errorf("update existing session grant: %w", err)
		}
	}

	out, err := s.scanSessionGrant(tx.QueryRowContext(ctx, `
		SELECT id, artifact_id, user_id, grant_token_enc, status, mode,
		       target_session_id, harness_label, allow_create_session,
		       burst_limit, hourly_limit, daily_limit, created_at, updated_at
		FROM session_grants WHERE id = ?`, existingID))
	if err != nil {
		return SessionGrantRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return SessionGrantRecord{}, false, fmt.Errorf("commit upsert grant tx: %w", err)
	}
	return out, created, nil
}

func (s *SQLiteStore) GetSessionGrantByID(ctx context.Context, grantID string) (SessionGrantRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, artifact_id, user_id, grant_token_enc, status, mode,
		       target_session_id, harness_label, allow_create_session,
		       burst_limit, hourly_limit, daily_limit, created_at, updated_at
		FROM session_grants WHERE id = ?`, grantID)
	return s.scanSessionGrant(row)
}

func (s *SQLiteStore) GetSessionGrantByArtifactAndUser(ctx context.Context, artifactID, userID string) (SessionGrantRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, artifact_id, user_id, grant_token_enc, status, mode,
		       target_session_id, harness_label, allow_create_session,
		       burst_limit, hourly_limit, daily_limit, created_at, updated_at
		FROM session_grants WHERE artifact_id = ? AND user_id = ?`, artifactID, userID)
	return s.scanSessionGrant(row)
}

func (s *SQLiteStore) ListSessionGrants(ctx context.Context, filter GrantFilter) ([]SessionGrantRecord, error) {
	var clauses []string
	var args []any
	if filter.ArtifactID != "" {
		clauses = append(clauses, "artifact_id = ?")
		args = append(args, filter.ArtifactID)
	}
	if filter.UserID != "" {
		clauses = append(clauses, "user_id = ?")
		args = append(args, filter.UserID)
	}

	query := `
		SELECT id, artifact_id, user_id, grant_token_enc, status, mode,
		       target_session_id, harness_label, allow_create_session,
		       burst_limit, hourly_limit, daily_limit, created_at, updated_at
		FROM session_grants`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list session grants: %w", err)
	}
	defer rows.Close()

	var out []SessionGrantRecord
	for rows.Next() {
		rec, err := s.scanSessionGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate session grants: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) UpdateSessionGrant(ctx context.Context, rec SessionGrantRecord) (SessionGrantRecord, error) {
	rec.Grant.UpdatedAt = time.Now().UTC()
	mode, err := contract.NormalizeGrantMode(rec.Grant.Mode)
	if err != nil {
		return SessionGrantRecord{}, err
	}
	rec.Grant.Mode = mode
	var res sql.Result
	if rec.GrantToken != "" {
		encToken, encErr := s.cipher.Encrypt(rec.GrantToken)
		if encErr != nil {
			return SessionGrantRecord{}, encErr
		}
		res, err = s.db.ExecContext(ctx, `
			UPDATE session_grants
			SET grant_token_enc = ?, status = ?, mode = ?, target_session_id = ?, harness_label = ?,
			    allow_create_session = ?, burst_limit = ?, hourly_limit = ?, daily_limit = ?, updated_at = ?
			WHERE id = ?`,
			encToken,
			string(rec.Grant.Status),
			string(rec.Grant.Mode),
			rec.Grant.TargetSessionID,
			rec.Grant.HarnessLabel,
			boolToInt(rec.Grant.AllowCreateSession),
			rec.Grant.BurstLimit,
			rec.Grant.HourlyLimit,
			rec.Grant.DailyLimit,
			rec.Grant.UpdatedAt.Format(time.RFC3339Nano),
			rec.Grant.ID,
		)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE session_grants
			SET status = ?, mode = ?, target_session_id = ?, harness_label = ?,
			    allow_create_session = ?, burst_limit = ?, hourly_limit = ?, daily_limit = ?, updated_at = ?
			WHERE id = ?`,
			string(rec.Grant.Status),
			string(rec.Grant.Mode),
			rec.Grant.TargetSessionID,
			rec.Grant.HarnessLabel,
			boolToInt(rec.Grant.AllowCreateSession),
			rec.Grant.BurstLimit,
			rec.Grant.HourlyLimit,
			rec.Grant.DailyLimit,
			rec.Grant.UpdatedAt.Format(time.RFC3339Nano),
			rec.Grant.ID,
		)
	}
	if err != nil {
		return SessionGrantRecord{}, fmt.Errorf("update session grant: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return SessionGrantRecord{}, ErrNotFound
	}
	return s.GetSessionGrantByID(ctx, rec.Grant.ID)
}

func (s *SQLiteStore) DeleteSessionGrant(ctx context.Context, grantID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM session_grants WHERE id = ?`, grantID)
	if err != nil {
		return fmt.Errorf("delete session grant: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) GetGrantInjectionByIdempotencyKey(ctx context.Context, grantID, operation, idempotencyKey string) (GrantInjection, error) {
	var (
		inj       GrantInjection
		createdAt string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT grant_id, artifact_id, user_id, operation, idempotency_key, response_json, created_at
		FROM grant_injections
		WHERE grant_id = ? AND operation = ? AND idempotency_key = ?`,
		grantID, operation, idempotencyKey,
	).Scan(
		&inj.GrantID,
		&inj.ArtifactID,
		&inj.UserID,
		&inj.Operation,
		&inj.IdempotencyKey,
		&inj.ResponseJSON,
		&createdAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return GrantInjection{}, ErrNotFound
		}
		return GrantInjection{}, fmt.Errorf("get idempotent grant injection: %w", err)
	}
	inj.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	return inj, nil
}

const fixedRFC3339NanoUTC = "2006-01-02T15:04:05.000000000Z"

func (s *SQLiteStore) RecordGrantInjection(ctx context.Context, inj GrantInjection) error {
	if inj.CreatedAt.IsZero() {
		inj.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO grant_injections (
			grant_id, artifact_id, user_id, operation, idempotency_key, response_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		inj.GrantID,
		inj.ArtifactID,
		inj.UserID,
		inj.Operation,
		inj.IdempotencyKey,
		inj.ResponseJSON,
		inj.CreatedAt.UTC().Format(fixedRFC3339NanoUTC),
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return ErrConflict
		}
		return fmt.Errorf("record grant injection: %w", err)
	}
	return nil
}

func (s *SQLiteStore) CountGrantInjectionsSince(ctx context.Context, grantID string, since time.Time) (int, time.Time, error) {
	var (
		count     int
		oldestRaw sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), MIN(created_at)
		FROM grant_injections
		WHERE grant_id = ? AND created_at >= ?`,
		grantID,
		since.UTC().Format(fixedRFC3339NanoUTC),
	).Scan(&count, &oldestRaw)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("count grant injections: %w", err)
	}
	var oldest time.Time
	if oldestRaw.Valid && oldestRaw.String != "" {
		oldest, _ = time.Parse(time.RFC3339Nano, oldestRaw.String)
	}
	return count, oldest, nil
}

func (s *SQLiteStore) RecordScheduleRun(ctx context.Context, run ScheduleRun) error {
	if run.LastRunAt.IsZero() {
		run.LastRunAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO schedule_runs (artifact_id, schedule_name, last_run_at, last_status, last_error)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(artifact_id, schedule_name) DO UPDATE SET
			last_run_at = excluded.last_run_at,
			last_status = excluded.last_status,
			last_error = excluded.last_error`,
		run.ArtifactID,
		run.ScheduleName,
		run.LastRunAt.UTC().Format(fixedRFC3339NanoUTC),
		run.LastStatus,
		run.LastError,
	)
	if err != nil {
		return fmt.Errorf("record schedule run: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetScheduleRun(ctx context.Context, artifactID, scheduleName string) (ScheduleRun, error) {
	var (
		run       ScheduleRun
		lastRunAt string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT artifact_id, schedule_name, last_run_at, last_status, last_error
		FROM schedule_runs
		WHERE artifact_id = ? AND schedule_name = ?`,
		artifactID,
		scheduleName,
	).Scan(&run.ArtifactID, &run.ScheduleName, &lastRunAt, &run.LastStatus, &run.LastError)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ScheduleRun{}, ErrNotFound
		}
		return ScheduleRun{}, fmt.Errorf("get schedule run: %w", err)
	}
	run.LastRunAt, _ = time.Parse(time.RFC3339Nano, lastRunAt)
	return run, nil
}

func (s *SQLiteStore) scanSessionGrant(row rowScanner) (SessionGrantRecord, error) {
	var (
		rec         SessionGrantRecord
		encToken    string
		status      string
		mode        string
		allowCreate int
		createdAt   string
		updatedAt   string
	)
	err := row.Scan(
		&rec.Grant.ID,
		&rec.Grant.ArtifactID,
		&rec.Grant.UserID,
		&encToken,
		&status,
		&mode,
		&rec.Grant.TargetSessionID,
		&rec.Grant.HarnessLabel,
		&allowCreate,
		&rec.Grant.BurstLimit,
		&rec.Grant.HourlyLimit,
		&rec.Grant.DailyLimit,
		&createdAt,
		&updatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SessionGrantRecord{}, ErrNotFound
		}
		return SessionGrantRecord{}, fmt.Errorf("scan session grant: %w", err)
	}
	plainToken, err := s.cipher.Decrypt(encToken)
	if err != nil {
		return SessionGrantRecord{}, err
	}
	rec.GrantToken = plainToken
	rec.Grant.Status = contract.GrantStatus(status)
	parsedMode, err := contract.NormalizeGrantMode(contract.GrantMode(mode))
	if err != nil {
		return SessionGrantRecord{}, fmt.Errorf("scan session grant: %w", err)
	}
	rec.Grant.Mode = parsedMode
	rec.Grant.AllowCreateSession = allowCreate != 0
	rec.Grant.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	rec.Grant.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	return rec, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanArtifact(row rowScanner) (contract.Artifact, error) {
	var (
		art       contract.Artifact
		vis       string
		mode      string
		alwaysOn  int
		createdAt string
		updatedAt string
	)
	err := row.Scan(
		&art.ID,
		&art.Slug,
		&art.Title,
		&art.Description,
		&art.OwnerID,
		&vis,
		&mode,
		&art.LiveReleaseID,
		&alwaysOn,
		&art.ForkedFromID,
		&createdAt,
		&updatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Artifact{}, ErrNotFound
		}
		return contract.Artifact{}, fmt.Errorf("scan artifact: %w", err)
	}
	art.Visibility = contract.Visibility(vis)
	art.Mode = contract.HostingMode(mode)
	art.AlwaysOn = alwaysOn != 0
	art.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	art.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	return art, nil
}

func scanRelease(row rowScanner) (contract.Release, error) {
	var (
		rel       contract.Release
		mode      string
		status    string
		createdAt string
	)
	err := row.Scan(
		&rel.ID,
		&rel.ArtifactID,
		&rel.Version,
		&rel.CommitSHA,
		&mode,
		&status,
		&rel.ManifestJSON,
		&rel.StoragePath,
		&rel.BuildLog,
		&rel.ErrorMessage,
		&createdAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Release{}, ErrNotFound
		}
		return contract.Release{}, fmt.Errorf("scan release: %w", err)
	}
	rel.Mode = contract.HostingMode(mode)
	rel.Status = contract.ReleaseStatus(status)
	rel.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	return rel, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint failed")
}
