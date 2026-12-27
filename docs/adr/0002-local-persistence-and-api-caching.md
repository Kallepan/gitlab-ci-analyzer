# ADR-0002: Embedded SQLite Persistence and Tiered GitLab API Caching

- **Status**: Accepted
- **Date**: 2026-12-24

## Context

The dashboard needs fast repeat interactions and historical context without hammering GitLab's REST API or hitting instance rate limits:

- Pipeline X-Ray benefits from caching parsed job timing breakdowns so comparing historical pipeline runs and rendering trend charts do not require re-downloading and re-parsing megabytes of job traces.
- Config Source Mapping repeatedly reads `.gitlab-ci.yml` and included files at specific commit SHAs.
- Optional opt-in encrypted credential storage (see [ADR-0003](./0003-token-authentication-and-credential-handling.md)) requires a small, durable local database.
- Users may run the container either **with** a persistent volume (`/data`) or **ephemerally** (`docker run --rm` without any mounts).
- Packaging constraints ([ADR-0001](./0001-container-packaging-and-runtime-topology.md)) forbid external database services and strongly favor `CGO_ENABLED=0` multi-arch builds.

## Decision

Use **embedded SQLite** via the pure-Go driver **`modernc.org/sqlite`** as the single local persistence and cache layer, with a **graceful `:memory:` fallback** and **tiered caching rules**:

1. **Driver & database location**:
   - Use `modernc.org/sqlite` to preserve `CGO_ENABLED=0` static cross-compilation for `linux/amd64` and `linux/arm64`.
   - Open `/data/analyzer.db` when the `/data` directory is mounted and writable; otherwise fall back cleanly to an in-memory SQLite instance (`:memory:`) and display a clear UI notice that history/settings will not persist across restarts.
   - Manage schema evolution via versioned SQL migrations embedded with `//go:embed` and applied automatically at startup.
2. **SQLite runtime configuration**:
   - `PRAGMA journal_mode=WAL;` for smooth concurrent reads during API writes.
   - `PRAGMA busy_timeout=5000;` to tolerate brief write contention without spurious errors.
   - `PRAGMA foreign_keys=ON;` to preserve relational integrity across projects, pipelines, jobs, and timing segments.
   - Bounded retention policy (configurable max age/row count) with periodic pruning and `PRAGMA auto_vacuum=INCREMENTAL;` so disk usage remains predictable.
3. **Tiered caching strategy**:
   - **Immutable content (persistent cache)**: Repository files fetched at a pinned commit SHA, CI Lint results keyed by `(project_id, commit_sha, ref, config_hash)`, and structured timing breakdowns for finished jobs (`success`, `failed`, `canceled`).
   - **Mutable content (short TTL + conditional requests)**: Project lists, branches, pipeline status lists, and running/pending jobs use short in-memory/SQLite TTLs paired with `ETag` / `If-None-Match` conditional headers to minimize GitLab API quota consumption.
   - **No raw job logs in SQLite**: Never persist multi-megabyte raw job trace text to the database. Store only the parsed, structured timing segments and compact error/section metadata (see [ADR-0005](./0005-job-trace-ingestion-and-timing-extraction.md)).

## Alternatives Considered

### Pure in-memory cache only
- **Pros**: Zero disk I/O, no migrations, no volume configuration.
- **Cons**: Loses all parsed timing history, trend data, and cached commit files on every container restart; prevents opt-in encrypted token persistence; higher repeat API load against GitLab.

### External PostgreSQL / Redis
- **Pros**: Scales horizontally for multi-tenant hosted SaaS.
- **Cons**: Violates single-container low-friction packaging ([ADR-0001](./0001-container-packaging-and-runtime-topology.md)); unnecessary overhead for a local single-user/small-team dashboard.

### CGo SQLite driver (`mattn/go-sqlite3`)
- **Pros**: Slightly faster raw throughput and battle-tested C bindings.
- **Cons**: Breaks `CGO_ENABLED=0`, complicates `linux/amd64` + `linux/arm64` cross-compilation, and requires glibc/musl dynamic libraries instead of a minimal `distroless/static` image.

### Embedded key-value store (BoltDB / BadgerDB)
- **Pros**: Pure Go and fast key-value lookups.
- **Cons**: Awkward for relational/analytical trend queries (e.g., p50/p95 job duration by stage over time, filtering findings by project/branch/date); requires hand-rolling secondary indexes.

## Consequences

### Positive
- **Zero-dependency persistence**: Single SQLite file in `/data` with zero external services to run or back up.
- **Clean cross-compilation**: `modernc.org/sqlite` keeps `CGO_ENABLED=0` and `distroless/static` intact for both `amd64` and `arm64`.
- **Trend & query readiness**: SQL makes duration percentiles, cache-hit tracking, and DRY finding queries straightforward.
- **Safer disk & privacy profile**: Excluding raw job logs keeps database sizes small (typically a few MB) and drastically lowers the risk of persisting secrets accidentally printed to CI logs.
- **Resilient ephemeral mode**: Users who skip mounting `/data` still get a fully functional session via `:memory:`.

### Negative / Trade-offs
- **Slightly slower than CGo SQLite**: `modernc.org/sqlite` incurs modest CPU overhead on bulk inserts, which is negligible at local CI analytics scale.
- **Single-writer concurrency**: SQLite serializes writes; acceptable for a local dashboard, though background ingestion workers must batch writes cleanly.
- **Filesystem caveat**: Network filesystems (NFS/SMB) can misbehave with SQLite WAL locking; docs should recommend local Docker volumes or bind mounts.
