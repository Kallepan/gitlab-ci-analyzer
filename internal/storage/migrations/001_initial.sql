CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    applied_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS http_cache (
    cache_key    TEXT PRIMARY KEY,
    etag         TEXT NOT NULL DEFAULT '',
    body         BLOB NOT NULL,
    content_type TEXT NOT NULL DEFAULT 'application/json',
    expires_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_http_cache_expires_at ON http_cache(expires_at);

CREATE TABLE IF NOT EXISTS repo_files (
    project_id INTEGER NOT NULL,
    commit_sha TEXT NOT NULL,
    file_path  TEXT NOT NULL,
    content    BLOB NOT NULL,
    fetched_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, commit_sha, file_path)
);

CREATE TABLE IF NOT EXISTS ci_lint_cache (
    project_id    INTEGER NOT NULL,
    commit_sha    TEXT NOT NULL,
    ref_name      TEXT NOT NULL,
    config_hash   TEXT NOT NULL,
    response_json BLOB NOT NULL,
    fetched_at    INTEGER NOT NULL,
    PRIMARY KEY (project_id, commit_sha, ref_name, config_hash)
);

CREATE TABLE IF NOT EXISTS job_timings (
    project_id       INTEGER NOT NULL,
    pipeline_id      INTEGER NOT NULL,
    job_id           INTEGER NOT NULL,
    parser_version   INTEGER NOT NULL,
    status           TEXT NOT NULL,
    queued_seconds   REAL NOT NULL DEFAULT 0,
    duration_seconds REAL NOT NULL DEFAULT 0,
    sections_json    BLOB NOT NULL,
    created_at       INTEGER NOT NULL,
    finished_at      INTEGER,
    cached_at        INTEGER NOT NULL,
    PRIMARY KEY (project_id, job_id)
);

CREATE INDEX IF NOT EXISTS idx_job_timings_pipeline ON job_timings(project_id, pipeline_id);

CREATE TABLE IF NOT EXISTS encrypted_profiles (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    gitlab_url TEXT NOT NULL,
    salt       BLOB NOT NULL,
    nonce      BLOB NOT NULL,
    ciphertext BLOB NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
