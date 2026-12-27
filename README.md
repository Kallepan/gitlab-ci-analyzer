# GitLab CI Analyzer

A local, self-contained Dockerized web dashboard for debugging and optimizing GitLab CI pipelines — built for speed, privacy, and zero operational friction.

## Features

- **Pipeline X-Ray** — Breaks down per-job durations (queueing, image pull / runner prep, git sources, cache/artifact restore & upload, script execution, cleanup) using an on-demand O(1)-memory streaming parser for GitLab Runner `section_start`/`section_end` timestamps (including `FF_TIMESTAMPS`-prefixed runner logs).
- **Config Source Mapping** — Combines GitLab's authoritative project-scoped CI Lint API (`POST /api/v4/projects/:id/ci/lint`) with local `yaml.v3` AST provenance to map resolved keys back to exact origin files and line ranges across nested `include` chains (including same-instance CI/CD Catalog `include: component:` templates with `spec: inputs:`), `extends`, YAML anchors/`<<:`, and multi-hop/multi-segment `!reference`.
- **DRY & Optimization Engine** — 100% deterministic local YAML AST analysis detecting exact and near-duplicate `script`, `before_script`, `rules`, and `variables` blocks, `needs:` DAG critical-path opportunities (enriched by Pipeline X-Ray timings), and common CI anti-patterns (unpinned images, cache push waste, missing `artifacts:expire_in`, high runner overhead).

## Design & Privacy Principles

- **Zero telemetry** — No outbound analytics, crash reports, update checks, or phone-home requests. Outbound traffic is strictly limited to the GitLab URL you configure.
- **Air-gap safe by default** — All frontend assets (JS, CSS, system fonts) are embedded into a single static binary. No external CDNs or LLM APIs are required.
- **Single static multi-arch image** — `CGO_ENABLED=0` Go binary + embedded React/TypeScript/Vite SPA on `gcr.io/distroless/static-debian12:nonroot` (`linux/amd64` and `linux/arm64`).
- **Least-privilege authentication** — Uses `read_api` tokens held in backend memory by default (never browser storage), with optional opt-in AES-256-GCM + Argon2id encrypted SQLite persistence.
- **No raw job logs stored** — Only structured timing breakdowns are cached in SQLite; raw CI traces are streamed and discarded immediately.

## Quick Start with Docker

### Build the Image

```sh
just docker-build
# or multi-arch (linux/amd64, linux/arm64):
just docker-build-multiarch
```

### Run Ephemerally (GitLab.com, In-Memory Only)

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  -e GITLAB_URL=https://gitlab.com \
  -e GITLAB_TOKEN=glpat-xxxxxxxxxxxx \
  gitlab-ci-analyzer:dev
```

### Run with Persistent SQLite & Custom CA Certificates (Self-Hosted)

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  -v gitlab-ci-analyzer-data:/data \
  -v /path/to/ca-certs:/certs:ro \
  -e GITLAB_URL=https://gitlab.corp.internal \
  -e GITLAB_TOKEN=glpat-xxxxxxxxxxxx \
  gitlab-ci-analyzer:dev
```

Open `http://127.0.0.1:8080` in your browser. Bind to `127.0.0.1` for local use so the dashboard is not exposed on external network interfaces.

## Authentication & Self-Hosted GitLab

Supports **GitLab.com** and **self-hosted GitLab instances (including 19.x)**.

### Token Requirements

Create a least-privilege access token with the **`read_api`** scope:

- **Personal Access Token** (broad access across your member projects)
- **Project Access Token** (scoped to a single project)
- **Group Access Token** (scoped to a group)

> **Important:** GitLab's CI Lint API (`POST /api/v4/projects/:id/ci/lint`) rejects `CI_JOB_TOKEN`. Use a Personal, Project, or Group Access Token instead.

If a project uses cross-project `include:project` directives, the token must also have read access to those referenced repositories; otherwise those includes are annotated as `external/unresolved`.

### Credential Storage

- **Default (ephemeral)** — UI-entered tokens stay strictly in backend memory behind an `HttpOnly`, `SameSite=Strict` session cookie and are never stored in browser `localStorage` or `sessionStorage`.
- **Opt-in encrypted persistence** — When `/data` (`DATA_DIR`) is writable, you can save a connection encrypted in local SQLite using **AES-256-GCM + Argon2id** with your passphrase or `ANALYZER_MASTER_KEY`.
- **File-based secrets** — Pass `GITLAB_TOKEN_FILE` (or `ANALYZER_MASTER_KEY_FILE`) to avoid putting tokens on command lines or in shell history. See [`.env.example`](./.env.example) for all supported variables.

### Custom Subpaths & TLS Certificates

- Custom ports and relative URL path prefixes (e.g. `https://gitlab.corp.internal/gitlab`) are supported automatically.
- Mount `.pem`/`.crt` root or intermediate CA files into `/certs` (configurable via `CUSTOM_CERTS_DIR`), or set `SSL_CERT_FILE` / `SSL_CERT_DIR`. Certificates are appended to the system `x509.CertPool` with TLS 1.2+ enforced.
- Only use `GITLAB_TLS_INSECURE=true` for temporary lab testing (displays a persistent warning banner in the UI).

## Local Development (Devbox)

Prerequisites: [Devbox](https://www.jetify.com/devbox) (provides pinned Go, `just`, Node.js, `golangci-lint`, and `sqlite`).

```sh
devbox install
devbox shell
just install
just build-frontend
```

### Option A: Connect Interactively via the UI

```sh
mkdir -p ./data
DATA_DIR=./data just dev-backend
```

Open `http://127.0.0.1:8080`, enter your GitLab URL and `read_api` token, and click **Connect**.

### Option B: Preconfigure Credentials via Environment Variables

```sh
GITLAB_URL=https://gitlab.com \
GITLAB_TOKEN=glpat-xxxxxxxxxxxx \
DATA_DIR=./data \
just dev-backend
```

For frontend hot reload while developing, run `just dev-frontend` in a second terminal (proxies `/api` and `/healthz` to `http://127.0.0.1:8080`).

## Testing & Verification

### Unit & Contract Integration Tests

A curated GitLab 19.x OpenAPI 3.0.3 specification lives at [`testdata/gitlab-openapi.yaml`](./testdata/gitlab-openapi.yaml) covering `/version`, `/personal_access_tokens/self`, `/user`, `/projects`, `/pipelines`, `/jobs`, `/trace`, `/ci/lint`, and `/repository/files/{file_path}/raw`.

```sh
just test              # Go unit tests + frontend typecheck
just test-integration  # kin-openapi + httptest contract tests
just lint              # golangci-lint
just build             # Production SPA + static CGO_ENABLED=0 binary
```

### Interactive Local Mock (Stoplight Prism)

Run the full dashboard locally without connecting to a real GitLab instance:

```sh
just mock-gitlab   # Terminal 1: Prism mock on http://127.0.0.1:4010
just dev-mock      # Terminal 2: Go server pointed at Prism
```

### Live GitLab Smoke-Test Checklist

When testing against a live GitLab.com or self-hosted 19.x instance:

1. **Connection Probe** — Confirm the header shows `Connected`, click **Verify Token**, and inspect detected GitLab version, username, scopes, and any warnings (some restricted tokens return `403`/`404` on `/personal_access_tokens/self`, which is handled gracefully).
2. **Projects & Pipelines** — Search by project name, namespace, or ID; clear search to restore the full list; select a project with a completed multi-job pipeline.
3. **Pipeline X-Ray** — Confirm traces stream on first load (KPIs, phase legend, Waterfall Timeline / Compare Durations bars), expand a job row to inspect section timings, reload/revisit to verify SQLite caching (`cached`), and test **Re-scan Traces**. Verify erased (`404`) or unstarted (`manual`/`skipped`) jobs degrade cleanly.
4. **Config Source Mapping** — Confirm CI Lint reports validity via project-scoped `POST /api/v4/projects/:id/ci/lint`, check resolved vs `unresolved` include badges, click jobs/keys to verify highlighted source line ranges, and toggle **Merged YAML**.
5. **DRY & Optimization Engine** — Confirm the **100% Local & Deterministic** badge, test category filters (`DRY`, `DAG`, `Performance`, `Maintainability`), review DAG caveats and file/line locations, and copy a suggested YAML snippet.
6. **Opt-In Encrypted Profile Persistence** — Connect with **Save encrypted in local SQLite** and a passphrase, restart the server with `DATA_DIR=./data`, verify the wrong passphrase returns `401`, and verify the right passphrase unlocks the profile.

### Capturing Sanitized GitLab 19.x Fixtures & Spec Drift Check

Validate that [`testdata/gitlab-openapi.yaml`](./testdata/gitlab-openapi.yaml) stays aligned with real GitLab 19.x responses:

```sh
just check-spec-drift

# Or capture real sanitized responses first:
GITLAB_URL=https://gitlab.example.com \
GITLAB_TOKEN=glpat-xxxxxxxxxxxx \
PROJECT_ID=123 \
PIPELINE_ID=456 \
JOB_ID=789 \
REF=main \
./scripts/capture-gitlab-fixtures.sh

just check-spec-drift testdata/fixtures/captured.json
```

The capture script never writes `GITLAB_TOKEN` to disk. Always review and sanitize internal hostnames, project paths, usernames, and job logs before committing or sharing captured fixtures.

## Architecture

- **Backend**: Go (`net/http`, `modernc.org/sqlite`, `gopkg.in/yaml.v3`, `golang.org/x/crypto/argon2`)
- **Frontend**: React 19, TypeScript, Vite 6 (embedded via `//go:embed`)
- **Runtime**: Single static multi-arch `distroless:nonroot` container

See [`docs/adr/README.md`](./docs/adr/README.md) for all Architecture Decision Records.
