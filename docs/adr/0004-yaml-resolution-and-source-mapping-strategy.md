# ADR-0004: Hybrid YAML Resolution via GitLab CI Lint API and Local AST Source Mapping

- **Status**: Accepted
- **Date**: 2026-12-24

## Context

GitLab CI configuration is notoriously hard to reason about once a repository grows beyond a single file. Real-world `.gitlab-ci.yml` configurations combine:

- `include` directives (`local`, `project`, `remote`, `template`, `component`) with conditional `rules:`
- Deep `extends:` inheritance chains and hidden jobs (`.template`)
- YAML anchors (`&anchor`), aliases (`*anchor`), and merge keys (`<<:`)
- GitLab's custom `!reference [job, section]` tag

Re-implementing GitLab's exact merge semantics, component resolution, `rules:if` expression evaluator, and server-side validation locally in Go would be fragile and constantly drift behind GitLab releases (including latest GitLab 19.x). At the same time, GitLab's CI Lint API returns flattened `merged_yaml` without telling the user which source file and line number produced each resolved key.

## Decision

Use a **hybrid strategy**: delegate authoritative merging/validation to **GitLab's project-scoped CI Lint API**, and perform **local AST-based provenance tracing** against raw repository files fetched at the pinned commit SHA to produce Config Source Mapping:

1. **Authoritative resolution via project-scoped CI Lint API**:
   - Always call the project-scoped endpoint **`POST /api/v4/projects/:id/ci/lint`** (never the deprecated/removed global `/api/v4/ci/lint` endpoint) to maintain full compatibility with GitLab.com and self-hosted GitLab through **19.x**.
   - Pass `include_merged_yaml=true`, and support `dry_run=true` with a target `ref` / `content_ref` so pipeline-level validation and variable/rule expansion match the actual branch or commit.
   - Cache lint responses in SQLite keyed by `(project_id, commit_sha, ref, config_hash)` (see [ADR-0002](./0002-local-persistence-and-api-caching.md)).
2. **Raw file collection at pinned SHA**:
   - Starting from the entry CI config path (default `.gitlab-ci.yml`, respecting project `ci_config_path`), fetch raw files via the GitLab Repository Files API at the exact commit SHA.
   - Recursively resolve reachable `include:local` and `include:project` references (when accessible with the user's `read_api` token), guarding against cycles with a visited set and enforcing sensible depth/file limits.
3. **Local `yaml.Node` AST parsing & Provenance Index**:
   - Parse every raw file using `gopkg.in/yaml.v3` into `yaml.Node` trees to preserve exact `Line`, `Column`, comments, tag metadata (`!reference`), and anchor/alias references.
   - Build a **Provenance Index** tracing:
     - Top-level `include` load order (later includes override earlier ones).
     - `extends` inheritance chains (preserving child-over-parent override order and multi-parent precedence).
     - YAML anchors/aliases and merge keys (`<<:`).
     - `!reference [source_job, path...]` links back to the referenced block's origin file and line range.
   - Reconcile keys from GitLab's authoritative `merged_yaml` against the Provenance Index so each resolved job attribute (e.g., `script`, `rules`, `variables`, `image`, `before_script`) links to its defining file, line range, and override chain.
4. **Graceful degradation for unreachable sources**:
   - When an include comes from a `template`, CI/CD `component`, unreachable private `project`, or blocked `remote` URL (especially in air-gapped networks), do not fail the analysis. Keep the merged output from GitLab's CI Lint API and explicitly tag those keys as `external/unresolved` with the declared include origin string.

## Alternatives Considered

### Pure custom GitLab YAML merge engine in Go
- **Pros**: Works completely offline without calling CI Lint; full control over every merge step.
- **Cons**: Extremely high maintenance burden for a solo developer; cannot accurately replicate server-side `template`, CI/CD `component`, instance variables, or evolving GitLab 19.x syntax rules; risks subtle divergence from what GitLab actually executes.

### GitLab CI Lint API only (no local AST parsing)
- **Pros**: Minimal implementation effort.
- **Cons**: Does not solve Config Source Mapping or DRY refactoring, because `merged_yaml` strips file/line provenance, comments, YAML anchors, and `!reference` tags.

### Requiring local git repository bind-mounts
- **Pros**: Fast disk reads with zero Repository Files API calls.
- **Cons**: Breaks low-friction remote debugging of arbitrary GitLab projects; cannot easily read cross-project `include:project` files; complicates Docker volume permissions across OSes.

## Consequences

### Positive
- **100% merge fidelity**: Resolved config validity and merged YAML come directly from the target GitLab instance (GitLab.com or self-hosted 19.x).
- **Rich source provenance**: Preserves exact line numbers, comments, anchors, `!reference` links, and override chains for both Config Source Mapping and DRY analysis ([ADR-0006](./0006-dry-and-optimization-engine-design.md)).
- **Resilient in air-gapped/restricted setups**: Handles inaccessible cross-project includes and built-in templates gracefully by labeling them `external/unresolved`.
- **No local repo checkout required**: Works entirely over the configured GitLab API connection.

### Negative / Trade-offs
- **Best-effort edge cases**: Dynamic `include` entries gated by complex `rules:` or server-side catalog components may not map perfectly to local AST lines and must be surfaced with clear confidence markers (`exact`, `inferred`, `external/unresolved`).
- **Additional API calls**: Fetching included files adds a small burst of Repository Files API requests on first load (heavily mitigated by immutable commit-SHA caching in SQLite).
- **Token dependency**: Relies on `read_api` access to the project (and any `include:project` repositories); `CI_JOB_TOKEN` cannot be used ([ADR-0003](./0003-token-authentication-and-credential-handling.md)).
