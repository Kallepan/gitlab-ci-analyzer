# Agent instructions

## Tooling and code changes

- Use the Go, `just`, Node.js, `golangci-lint`, and `sqlite` versions provided by Devbox (`devbox shell`). Keep `devbox.lock` in sync when changing `devbox.json`.
- Follow standard Go formatting (`gofmt`) and preserve `CGO_ENABLED=0` static builds (do not import test-only deps like `kin-openapi` or `gorilla/mux` from `cmd/server` or `internal/`).
- Keep changes focused and add or update tests when changing behavior.
- Run `just test` and `just lint`; run `just test-integration` when changing GitLab API clients, caching, or endpoints, and `just build` when changing `web/` (assets are embedded via `//go:embed`).
- Check relevant decisions and their status in `docs/adr/` before making architectural changes.
- Update `README.md` or `docs/` when usage or architecture changes. Keep `.env.example` in sync with environment variables (leave secrets blank).

## Privacy, security, and local testing

- Keep the app zero-telemetry and air-gap safe by default: no external CDNs, remote fonts, analytics, or outbound calls outside the user-configured `GITLAB_URL`.
- Never log access tokens or secrets, never store tokens in browser storage, and never persist raw job trace logs in SQLite (only structured timing breakdowns).
- Use `POST /api/v4/projects/:id/ci/lint` (never the removed global `/api/v4/ci/lint`); `CI_JOB_TOKEN` is rejected there, so require `read_api` tokens.
- Keep `testdata/gitlab-openapi.yaml` valid OpenAPI `3.0.3` and test locally with `just mock-gitlab` + `just dev-mock` and `just check-spec-drift`.

## Agent handoffs

- When asked for a `handoff.md`, create or replace it at the repository root and keep it untracked (gitignored) and under 150 lines.
- Include: (1) what changed and how it was verified, (2) remaining blockers or edge cases, and (3) immediate next steps.
