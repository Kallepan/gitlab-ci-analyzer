package storage

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	ModeSQLite = "sqlite"
	ModeMemory = "memory"
	dbFilename = "analyzer.db"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store wraps embedded SQLite persistence with graceful :memory: fallback (ADR-0002).
type Store struct {
	db   *sql.DB
	mode string
	path string
}

// HTTPCacheEntry stores a cached HTTP response body and ETag metadata.
type HTTPCacheEntry struct {
	Key         string
	ETag        string
	Body        []byte
	ContentType string
	ExpiresAt   int64
	UpdatedAt   int64
}

// EncryptedProfile stores an encrypted GitLab credential profile.
type EncryptedProfile struct {
	ID         string
	Name       string
	GitLabURL  string
	Salt       []byte
	Nonce      []byte
	Ciphertext []byte
	CreatedAt  int64
	UpdatedAt  int64
}

// ProfileMetadata exposes non-sensitive profile attributes for listing in the UI.
type ProfileMetadata struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	GitLabURL string `json:"gitlabURL"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// Open opens /data/analyzer.db when dataDir exists and is writable, otherwise
// falls back cleanly to an in-memory SQLite instance.
func Open(dataDir string) (*Store, error) {
	mode := ModeMemory
	dsn := ":memory:"
	dbPath := ""

	if isWritableDir(dataDir) {
		mode = ModeSQLite
		dbPath = filepath.Join(strings.TrimSpace(dataDir), dbFilename)
		dsn = dbPath
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite (%s): %w", mode, err)
	}

	if mode == ModeMemory {
		// Keep a single connection so :memory: state is shared across all queries.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(2)
	}

	if err := configurePragmas(db, mode); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err := runMigrations(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	return &Store{db: db, mode: mode, path: dbPath}, nil
}

// Mode returns "sqlite" (persistent file) or "memory" (ephemeral fallback).
func (s *Store) Mode() string {
	return s.mode
}

// Path returns the SQLite database file path, or empty string in memory mode.
func (s *Store) Path() string {
	return s.path
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// GetHTTPCache retrieves a cached HTTP response by key. Returns (nil, false, nil) if absent.
func (s *Store) GetHTTPCache(ctx context.Context, key string) (*HTTPCacheEntry, bool, error) {
	var e HTTPCacheEntry
	err := s.db.QueryRowContext(ctx, `
		SELECT cache_key, etag, body, content_type, expires_at, updated_at
		FROM http_cache WHERE cache_key = ?
	`, key).Scan(&e.Key, &e.ETag, &e.Body, &e.ContentType, &e.ExpiresAt, &e.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get http cache: %w", err)
	}
	return &e, true, nil
}

// PutHTTPCache inserts or replaces a cached HTTP response entry.
func (s *Store) PutHTTPCache(ctx context.Context, entry HTTPCacheEntry) error {
	if entry.ContentType == "" {
		entry.ContentType = "application/json"
	}
	if entry.UpdatedAt == 0 {
		entry.UpdatedAt = time.Now().Unix()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO http_cache (cache_key, etag, body, content_type, expires_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET
			etag = excluded.etag,
			body = excluded.body,
			content_type = excluded.content_type,
			expires_at = excluded.expires_at,
			updated_at = excluded.updated_at
	`, entry.Key, entry.ETag, entry.Body, entry.ContentType, entry.ExpiresAt, entry.UpdatedAt)
	if err != nil {
		return fmt.Errorf("put http cache: %w", err)
	}
	return nil
}

// PruneExpiredCache deletes expired cache entries older than nowUnix.
func (s *Store) PruneExpiredCache(ctx context.Context, nowUnix int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM http_cache WHERE expires_at < ?`, nowUnix)
	if err != nil {
		return 0, fmt.Errorf("prune http cache: %w", err)
	}
	return res.RowsAffected()
}

// SaveEncryptedProfile inserts or updates an encrypted credential profile.
func (s *Store) SaveEncryptedProfile(ctx context.Context, p EncryptedProfile) error {
	now := time.Now().Unix()
	if p.CreatedAt == 0 {
		p.CreatedAt = now
	}
	if p.UpdatedAt == 0 {
		p.UpdatedAt = now
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO encrypted_profiles (id, name, gitlab_url, salt, nonce, ciphertext, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			gitlab_url = excluded.gitlab_url,
			salt = excluded.salt,
			nonce = excluded.nonce,
			ciphertext = excluded.ciphertext,
			updated_at = excluded.updated_at
	`, p.ID, p.Name, p.GitLabURL, p.Salt, p.Nonce, p.Ciphertext, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("save encrypted profile: %w", err)
	}
	return nil
}

// ListEncryptedProfiles returns non-sensitive metadata for all saved profiles.
func (s *Store) ListEncryptedProfiles(ctx context.Context) ([]ProfileMetadata, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, gitlab_url, created_at, updated_at
		FROM encrypted_profiles
		ORDER BY updated_at DESC, name ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("list encrypted profiles: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ProfileMetadata, 0)
	for rows.Next() {
		var m ProfileMetadata
		if err := rows.Scan(&m.ID, &m.Name, &m.GitLabURL, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan profile metadata: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profiles: %w", err)
	}
	return out, nil
}

// GetEncryptedProfile loads a full encrypted profile record by ID.
func (s *Store) GetEncryptedProfile(ctx context.Context, id string) (*EncryptedProfile, bool, error) {
	var p EncryptedProfile
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, gitlab_url, salt, nonce, ciphertext, created_at, updated_at
		FROM encrypted_profiles WHERE id = ?
	`, id).Scan(&p.ID, &p.Name, &p.GitLabURL, &p.Salt, &p.Nonce, &p.Ciphertext, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get encrypted profile: %w", err)
	}
	return &p, true, nil
}

// DeleteEncryptedProfile removes a saved encrypted profile. Returns true if a row was deleted.
func (s *Store) DeleteEncryptedProfile(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM encrypted_profiles WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete encrypted profile: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetSetting retrieves a setting value by key.
func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get setting %q: %w", key, err)
	}
	return val, true, nil
}

// SetSetting inserts or updates a setting value.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = excluded.updated_at
	`, key, value, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("set setting %q: %w", key, err)
	}
	return nil
}

func configurePragmas(db *sql.DB, mode string) error {
	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
	}
	if mode == ModeSQLite {
		pragmas = append([]string{
			"PRAGMA auto_vacuum = INCREMENTAL;",
			"PRAGMA journal_mode = WAL;",
		}, pragmas...)
	}
	for _, stmt := range pragmas {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("execute %q: %w", stmt, err)
		}
	}
	return nil
}

func runMigrations(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	type migration struct {
		version int
		path    string
	}
	migrations := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix := strings.SplitN(entry.Name(), "_", 2)[0]
		v, err := strconv.Atoi(prefix)
		if err != nil {
			return fmt.Errorf("invalid migration filename %q: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{
			version: v,
			path:    "migrations/" + entry.Name(),
		})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })

	for _, m := range migrations {
		var exists int
		err := db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = ?`, m.version).Scan(&exists)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}

		sqlBytes, err := migrationsFS.ReadFile(m.path)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", m.path, err)
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, m.version, time.Now().Unix()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}

func isWritableDir(dataDir string) bool {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return false
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	probe := filepath.Join(dir, ".write-probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}
