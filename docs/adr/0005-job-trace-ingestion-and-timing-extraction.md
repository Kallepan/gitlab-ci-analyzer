# ADR-0005: On-Demand Streaming Job Trace Ingestion and ANSI Section Timing Extraction

- **Status**: Accepted
- **Date**: 2026-12-24

## Context

Pipeline X-Ray breaks down each job's total wall-clock duration into concrete phases — queueing, runner preparation, container image pull, artifact/cache download, script execution, artifact/cache upload, and cleanup — by parsing GitLab Runner section markers inside raw job logs.

In real CI environments, this introduces two major failure modes:

- **Memory exhaustion (OOM)**: Individual job logs routinely reach 10–50+ MB (and occasionally hundreds of MB). Buffering multiple full traces in memory via `io.ReadAll` inside a small Docker container causes GC spikes and OOM kills.
- **API rate limits & unnecessary load**: Continuously polling every project and job across a GitLab instance wastes API quota, violates the user's expectation of a quiet local tool, and risks throttling on shared self-hosted instances or GitLab.com.
- **Sensitive data exposure**: Raw CI job traces occasionally contain accidentally echoed tokens, internal hostnames, or build secrets. Storing raw logs locally increases risk and disk usage unnecessarily.

## Decision

Ingest job traces **strictly on demand** using an **O(1)-memory streaming parser** executed through a **bounded Go worker pool**, persisting only structured timing breakdowns:

1. **On-demand ingestion only (no background polling)**:
   - Fetch and parse job traces only when a user opens a pipeline/job in Pipeline X-Ray or explicitly triggers a multi-pipeline trend scan.
   - Do not run a background daemon polling GitLab projects when the dashboard is idle.
   - Skip re-fetching traces for finished jobs that already have a cached breakdown for the current parser version in SQLite ([ADR-0002](./0002-local-persistence-and-api-caching.md)).
2. **O(1) streaming parser for ANSI section timestamps**:
   - Stream the HTTP response body from `GET /api/v4/projects/:id/jobs/:job_id/trace` directly through a bounded `bufio.Reader` / line scanner (handling arbitrarily long lines safely without unbounded slice growth or `bufio.ErrTooLong` failures).
   - Parse GitLab Runner section markers on the fly:
     - `section_start:<unix_ts>:<section_name>`
     - `section_end:<unix_ts>:<section_name>`
     - Normalize/strip ANSI clear-line sequences (`\x1b[0K`) and carriage returns (`\r`) preceding or trailing markers.
   - Maintain a small stack of active sections to handle nested sections, out-of-order/unclosed sections (especially in canceled or timed-out jobs), and runner versions with subtle formatting variations.
   - Combine section deltas with authoritative Job API metadata (`created_at`, `started_at`, `finished_at`, `queued_duration`, `duration`, `status`, `runner`) to compute:
     - `queueing` (from `queued_duration` or `started_at - created_at`)
     - Known Runner phases (`prepare_executor`, `prepare_script`, `get_sources`, `restore_cache`, `download_artifacts`, `step_script`, `after_script`, `archive_cache`, `upload_artifacts_on_success`/`failure`, `cleanup_file_variables`, etc.)
     - `unattributed` remainder (so stacked bar totals reconcile cleanly against total job duration).
   - Discard raw log line contents immediately after extracting section boundaries; never store full raw logs in SQLite or memory.
3. **Bounded concurrency & rate-limit etiquette**:
   - Process trace fetches for a pipeline through a bounded Go worker pool (default **4 concurrent workers**, configurable via environment variable).
   - Respect `Retry-After` and `RateLimit-*` response headers with jittered exponential backoff on HTTP `429` and transient `5xx` responses.
   - Propagate request `context.Context` cancellation so navigating away or canceling a scan immediately halts in-flight downloads.
   - Stream partial progress updates to the frontend (e.g., via SSE or lightweight polling of local job scan state) so large pipelines remain responsive.

## Alternatives Considered

### Continuous background polling daemon
- **Pros**: Timing charts are pre-warmed before the user opens a pipeline.
- **Cons**: Consumes GitLab API quota continuously, creates noisy traffic on corporate instances, complicates state/scheduler management, and risks rate-limiting users' `read_api` tokens.

### Buffering full job traces in RAM (`io.ReadAll`)
- **Pros**: Simpler regex parsing over a single string.
- **Cons**: Unacceptable peak memory usage with concurrent large logs (e.g., 4 x 50 MB raw buffers plus string/regex copies); high OOM risk in memory-constrained containers.

### Persisting raw job traces to disk/SQLite
- **Pros**: Allows re-running future parser improvements offline without re-fetching from GitLab.
- **Cons**: Rapidly bloats local disk usage and creates a serious security liability if any job log accidentally leaks secrets. If a future parser version adds new extraction rules, on-demand re-fetch by parser version solves it cleanly.

## Consequences

### Positive
- **Predictable memory footprint**: Constant O(1) memory per active stream regardless of whether a job log is 10 KB or 500 MB.
- **Good GitLab citizen**: On-demand fetching, bounded concurrency, and `Retry-After` handling avoid rate-limit issues.
- **Stronger privacy & smaller DB**: Raw log content is never persisted; only compact timing records (~few hundred bytes per job) are saved.
- **Complete timing reconciliation**: Pairing Runner section timestamps with Job API timestamps accounts for queueing and unattributed gaps cleanly.

### Negative / Trade-offs
- **First-view latency**: Opening a large uncached pipeline requires a short streaming fetch before all phase breakdowns appear (mitigated by progressive UI updates and persistent caching for finished jobs).
- **Incomplete logs**: Custom runners, disabled section timestamps, or truncated GitLab traces (exceeding GitLab's trace size limit) yield fewer section boundaries and must fall back cleanly to `unattributed` + Job API duration.
- **Parser versioning**: Enhancing trace extraction rules later requires bumping a `parser_version` field and lazily re-fetching traces when revisited.
