# ADR-0003: Token Authentication, Credential Handling, and Self-Hosted TLS Support

- **Status**: Accepted
- **Date**: 2026-12-24

## Context

Users connect this local dashboard to both **GitLab.com** and **self-hosted GitLab instances (including latest GitLab 19.x)**, often inside corporate VPNs with internal Certificate Authorities (CAs) and strict credential hygiene requirements:

- GitLab's CI Lint API (`POST /api/v4/projects/:id/ci/lint`) rejects `CI_JOB_TOKEN` for lint/merge resolution, so the dashboard requires a Personal, Project, or Group Access Token with `read_api` scope.
- Developers are understandably wary of handing a GitLab access token to a third-party container. Credentials must remain strictly least-privilege, stay off disk by default, and never leak into browser storage, logs, or error messages.
- Some users prefer convenience across container restarts and want an explicit opt-in way to store their token encrypted locally.
- Self-hosted GitLab instances frequently run on custom base URLs/subpaths (e.g., `https://gitlab.corp.internal/gitlab`) and use private enterprise TLS certificates.

## Decision

Adopt a **least-privilege token model** that is **ephemeral by default**, offers **opt-in encrypted SQLite persistence**, and supports **self-hosted URLs and custom TLS CAs**:

1. **Supported tokens & scope validation**:
   - Accept GitLab **Personal Access Tokens**, **Project Access Tokens**, and **Group Access Tokens** with the minimum required **`read_api`** scope.
   - Explicitly document that `CI_JOB_TOKEN` is unsupported because GitLab's CI Lint endpoint rejects it.
   - On connection setup, run a lightweight capability probe (validating authentication, GitLab version up to 19.x, token scope where exposed via `GET /api/v4/personal_access_tokens/self`, and access to project-scoped CI Lint) and surface actionable feedback if permissions are insufficient.
2. **Default credential handling (in-memory / env var)**:
   - Support providing `GITLAB_URL` and `GITLAB_TOKEN` via environment variables (or `GITLAB_TOKEN_FILE` for Docker secrets) as well as interactive entry in the web UI.
   - Tokens entered via the UI are held **strictly in-memory** inside the Go backend, keyed to a random CSPRNG session identifier delivered via an **`HttpOnly`**, **`SameSite=Strict`** cookie (`Secure` automatically enabled when served over HTTPS).
   - Never store tokens in browser `localStorage`, `sessionStorage`, query parameters, structured logs, or SQLite by default. Redact authorization headers (`PRIVATE-TOKEN`, `Authorization`) in all HTTP middleware, error wrappers, and debug output.
3. **Opt-in encrypted persistence**:
   - Users may explicitly opt in to persisting configured instance connections/tokens across container restarts inside local SQLite ([ADR-0002](./0002-local-persistence-and-api-caching.md)).
   - Encrypt token values at rest using **AES-256-GCM** with a unique nonce per record and a key derived via **Argon2id** from either a user-supplied unlock passphrase or `ANALYZER_MASTER_KEY` / `ANALYZER_MASTER_KEY_FILE`.
   - When using a passphrase, require unlocking after container restart (master key is never persisted alongside the ciphertext in the same SQLite database).
4. **Self-hosted URLs & custom TLS certificates**:
   - Normalize arbitrary GitLab base URLs, including custom ports and relative URL path prefixes (e.g., `/gitlab`), constructing all API calls against `<base>/api/v4/...`.
   - Load custom root/intermediate CA bundles automatically from standard `SSL_CERT_FILE`, `SSL_CERT_DIR`, or an optional mounted `/certs` directory, appending them to Go's system `x509.CertPool` while keeping strict TLS verification **enabled by default**.
   - Avoid recommending `insecure_skip_verify`; if ever exposed for temporary lab testing, require an explicit opt-in flag (`GITLAB_TLS_INSECURE=true`) paired with a persistent warning banner in the UI.
5. **Local origin protection**:
   - Bind recommendations default to loopback (`127.0.0.1:8080`). Enforce CSRF protection on state-changing `/api/*` endpoints (SameSite cookie + custom header / Origin check) and emit strict CSP headers (`default-src 'self'`).

## Alternatives Considered

### GitLab OAuth2 PKCE flow
- **Pros**: Seamless browser sign-in without pasting tokens.
- **Cons**: Requires every self-hosted GitLab admin to register an OAuth application with a `localhost` redirect URI; breaks low-friction solo/team adoption and creates unnecessary admin bottlenecks.

### Strictly ephemeral-only tokens (no persistence option at all)
- **Pros**: Eliminates all encryption key management and at-rest credential risk.
- **Cons**: Forces users who restart their local container regularly to re-paste tokens or manage plaintext `.env` files externally; offering opt-in encrypted storage provides a better middle ground.

### Default-on encrypted or plaintext disk storage
- **Pros**: Maximum convenience across restarts.
- **Cons**: Plaintext is unacceptable for security-conscious teams. Default-on encryption introduces friction (passphrases/keyfiles) for users who only want a quick stateless session.

### Using `CI_JOB_TOKEN`
- **Pros**: Built-in short-lived pipeline credential.
- **Cons**: Rejected by GitLab's CI Lint API and lacks read access across the API endpoints needed for Config Source Mapping and historical Pipeline X-Ray inspection.

## Consequences

### Positive
- **High user trust**: Tokens stay in backend memory by default, never touch browser storage, and require only `read_api` scope.
- **Enterprise-ready self-hosted support**: Works seamlessly with GitLab.com, self-hosted GitLab (including 19.x), subpath deployments, and internal corporate CAs.
- **Flexible ergonomics**: Teams can choose ephemeral UI sessions, env vars/Docker secrets, or opt-in encrypted SQLite persistence.
- **Zero external auth dependencies**: No hosted OAuth broker or relay server required.

### Negative / Trade-offs
- **Encryption key hygiene**: Users who opt in to encrypted SQLite storage must manage a passphrase or `ANALYZER_MASTER_KEY` (lost keys require re-entering the token).
- **Manual token provisioning**: Users must create a `read_api` token once in GitLab before connecting.
- **API drift monitoring**: Token introspection fields can vary subtly across GitLab versions; the startup probe must degrade gracefully if optional metadata endpoints return 403/404.
