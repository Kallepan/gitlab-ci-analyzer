package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// GetRepoFile retrieves a cached raw repository file pinned to commitSHA.
func (s *Store) GetRepoFile(ctx context.Context, projectID int64, commitSHA, filePath string) ([]byte, bool, error) {
	var content []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT content FROM repo_files
		WHERE project_id = ? AND commit_sha = ? AND file_path = ?
	`, projectID, commitSHA, filePath).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get repo file: %w", err)
	}
	return content, true, nil
}

// PutRepoFile caches an immutable raw repository file pinned to commitSHA.
func (s *Store) PutRepoFile(ctx context.Context, projectID int64, commitSHA, filePath string, content []byte) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO repo_files (project_id, commit_sha, file_path, content, fetched_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id, commit_sha, file_path) DO UPDATE SET
			content = excluded.content,
			fetched_at = excluded.fetched_at
	`, projectID, commitSHA, filePath, content, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("put repo file: %w", err)
	}
	return nil
}

// GetCILint retrieves a cached CI Lint API JSON response.
func (s *Store) GetCILint(ctx context.Context, projectID int64, commitSHA, refName, configHash string) ([]byte, bool, error) {
	var responseJSON []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT response_json FROM ci_lint_cache
		WHERE project_id = ? AND commit_sha = ? AND ref_name = ? AND config_hash = ?
	`, projectID, commitSHA, refName, configHash).Scan(&responseJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get ci lint cache: %w", err)
	}
	return responseJSON, true, nil
}

// PutCILint stores a CI Lint API JSON response keyed by project, commit SHA, ref, and request hash.
func (s *Store) PutCILint(ctx context.Context, projectID int64, commitSHA, refName, configHash string, responseJSON []byte) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO ci_lint_cache (project_id, commit_sha, ref_name, config_hash, response_json, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, commit_sha, ref_name, config_hash) DO UPDATE SET
			response_json = excluded.response_json,
			fetched_at = excluded.fetched_at
	`, projectID, commitSHA, refName, configHash, responseJSON, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("put ci lint cache: %w", err)
	}
	return nil
}
