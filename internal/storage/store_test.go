package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestOpen_SQLiteAndIdempotentReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s.Mode() != ModeSQLite {
		t.Fatalf("mode = %q, want sqlite", s.Mode())
	}
	if s.Path() != filepath.Join(dir, dbFilename) {
		t.Errorf("unexpected db path: %q", s.Path())
	}

	var journalMode string
	if err := s.db.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}

	if err := s.SetSetting(context.Background(), "theme", "dark"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()

	val, ok, err := s2.GetSetting(context.Background(), "theme")
	if err != nil || !ok || val != "dark" {
		t.Fatalf("got (%q, %v, %v), want (dark, true, nil)", val, ok, err)
	}
}

func TestOpen_MemoryFallback(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("Open memory fallback: %v", err)
	}
	defer func() { _ = s.Close() }()

	if s.Mode() != ModeMemory {
		t.Fatalf("mode = %q, want memory", s.Mode())
	}
	if s.Path() != "" {
		t.Errorf("expected empty path in memory mode, got %q", s.Path())
	}
}

func TestHTTPCacheAndPrune(t *testing.T) {
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	now := time.Now().Unix()

	if err := s.PutHTTPCache(ctx, HTTPCacheEntry{
		Key:       "fresh",
		ETag:      `"abc"`,
		Body:      []byte(`[{"id":1}]`),
		ExpiresAt: now + 60,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutHTTPCache(ctx, HTTPCacheEntry{
		Key:       "stale",
		ETag:      `"old"`,
		Body:      []byte(`[]`),
		ExpiresAt: now - 10,
	}); err != nil {
		t.Fatal(err)
	}

	got, ok, err := s.GetHTTPCache(ctx, "fresh")
	if err != nil || !ok {
		t.Fatalf("expected fresh cache hit, got ok=%v err=%v", ok, err)
	}
	if got.ETag != `"abc"` || string(got.Body) != `[{"id":1}]` {
		t.Errorf("unexpected cached entry: %+v", got)
	}

	pruned, err := s.PruneExpiredCache(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if pruned != 1 {
		t.Errorf("pruned = %d, want 1", pruned)
	}
	if _, ok, err := s.GetHTTPCache(ctx, "stale"); err != nil || ok {
		t.Errorf("expected stale entry pruned, got ok=%v err=%v", ok, err)
	}
}

func TestEncryptDecryptAndProfileCRUD(t *testing.T) {
	salt, nonce, ct, err := EncryptSecret("correct-horse", "glpat-secret-value")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := DecryptSecret("correct-horse", salt, nonce, ct)
	if err != nil || plain != "glpat-secret-value" {
		t.Fatalf("decrypt = (%q, %v), want glpat-secret-value", plain, err)
	}
	if _, err := DecryptSecret("wrong-passphrase", salt, nonce, ct); err == nil {
		t.Fatal("expected error with wrong passphrase")
	}

	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	if err := s.SaveEncryptedProfile(ctx, EncryptedProfile{
		ID:         "p1",
		Name:       "Work GitLab",
		GitLabURL:  "https://gitlab.corp.internal",
		Salt:       salt,
		Nonce:      nonce,
		Ciphertext: ct,
	}); err != nil {
		t.Fatal(err)
	}

	list, err := s.ListEncryptedProfiles(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "p1" || list[0].Name != "Work GitLab" {
		t.Fatalf("unexpected profile list: %+v err=%v", list, err)
	}

	loaded, ok, err := s.GetEncryptedProfile(ctx, "p1")
	if err != nil || !ok {
		t.Fatalf("expected profile p1, got ok=%v err=%v", ok, err)
	}
	if _, err := DecryptSecret("correct-horse", loaded.Salt, loaded.Nonce, loaded.Ciphertext); err != nil {
		t.Fatalf("failed decrypting loaded profile: %v", err)
	}

	deleted, err := s.DeleteEncryptedProfile(ctx, "p1")
	if err != nil || !deleted {
		t.Fatalf("expected delete true, got (%v, %v)", deleted, err)
	}
	if _, ok, err := s.GetEncryptedProfile(ctx, "p1"); err != nil || ok {
		t.Fatalf("expected profile deleted, got ok=%v err=%v", ok, err)
	}
}

func TestJobTimingsUpsertAndVersionFilter(t *testing.T) {
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	fin := int64(1700000120)
	if err := s.UpsertJobTiming(ctx, JobTimingRecord{
		ProjectID:       10,
		PipelineID:      200,
		JobID:           1,
		ParserVersion:   1,
		Status:          "success",
		QueuedSeconds:   2.5,
		DurationSeconds: 45.0,
		SectionsJSON:    []byte(`[{"name":"step_script"}]`),
		CreatedAt:       1700000000,
		FinishedAt:      &fin,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertJobTiming(ctx, JobTimingRecord{
		ProjectID:       10,
		PipelineID:      200,
		JobID:           2,
		ParserVersion:   2,
		Status:          "failed",
		QueuedSeconds:   1.0,
		DurationSeconds: 12.0,
		SectionsJSON:    []byte(`[]`),
		CreatedAt:       1700000005,
	}); err != nil {
		t.Fatal(err)
	}

	gotV1, err := s.GetPipelineJobTimings(ctx, 10, 200, 1)
	if err != nil || len(gotV1) != 2 {
		t.Fatalf("expected 2 records for minParserVersion=1, got %d err=%v", len(gotV1), err)
	}
	if gotV1[1].FinishedAt == nil || *gotV1[1].FinishedAt != fin {
		t.Errorf("expected finished_at=%d, got %v", fin, gotV1[1].FinishedAt)
	}

	gotV2, err := s.GetPipelineJobTimings(ctx, 10, 200, 2)
	if err != nil || len(gotV2) != 1 || gotV2[2].JobID != 2 {
		t.Fatalf("expected only job 2 for minParserVersion=2, got %+v err=%v", gotV2, err)
	}

	// Verify upsert overwrites existing record for the same (project_id, job_id).
	if err := s.UpsertJobTiming(ctx, JobTimingRecord{
		ProjectID:       10,
		PipelineID:      200,
		JobID:           1,
		ParserVersion:   2,
		Status:          "success",
		QueuedSeconds:   3.0,
		DurationSeconds: 45.0,
		SectionsJSON:    []byte(`[]`),
		CreatedAt:       1700000000,
	}); err != nil {
		t.Fatal(err)
	}
	gotAfter, err := s.GetPipelineJobTimings(ctx, 10, 200, 2)
	if err != nil || len(gotAfter) != 2 || gotAfter[1].QueuedSeconds != 3.0 {
		t.Fatalf("expected updated job 1 at parser v2, got %+v err=%v", gotAfter, err)
	}
}

func TestRepoFilesAndCILintCache(t *testing.T) {
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	if _, ok, err := s.GetRepoFile(ctx, 42, "abc123", ".gitlab-ci.yml"); err != nil || ok {
		t.Fatalf("expected miss on empty repo_files, got ok=%v err=%v", ok, err)
	}
	if err := s.PutRepoFile(ctx, 42, "abc123", ".gitlab-ci.yml", []byte("stages:\n  - test\n")); err != nil {
		t.Fatal(err)
	}
	content, ok, err := s.GetRepoFile(ctx, 42, "abc123", ".gitlab-ci.yml")
	if err != nil || !ok || string(content) != "stages:\n  - test\n" {
		t.Fatalf("unexpected repo file cache: (%q, %v, %v)", string(content), ok, err)
	}

	if err := s.PutCILint(ctx, 42, "abc123", "main", "hash1", []byte(`{"valid":true}`)); err != nil {
		t.Fatal(err)
	}
	lintJSON, ok, err := s.GetCILint(ctx, 42, "abc123", "main", "hash1")
	if err != nil || !ok || string(lintJSON) != `{"valid":true}` {
		t.Fatalf("unexpected ci lint cache: (%q, %v, %v)", string(lintJSON), ok, err)
	}
}
