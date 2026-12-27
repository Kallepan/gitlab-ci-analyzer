# Agent instructions

## Tooling and code changes

- Use the Go and `just` versions provided by Devbox (`devbox shell`). Keep
  `devbox.lock` in sync when changing package versions in `devbox.json`.
- Follow standard Go formatting with `gofmt`.
- Keep changes focused and add or update tests when changing behavior.
- Run `go test ./...` when Go packages are present and relevant to the change.
- Check the relevant decisions and their status in `docs/adr/` before making
  architectural changes.
- Update the README or `docs/` when project usage or architecture changes.

## Local development

- Use `just dev` to start the Compose stack and wait for PostgreSQL and
  Keycloak provisioning. Use `just dev-config` to reapply Keycloak configuration
  and `just dev-down` to stop the stack while keeping its data.
- Keep credentials in the Git-ignored `.env`. Update `.env.example` when
  environment variables change, and leave secret values blank in the example.
- Keep Keycloak provisioning rerunnable through the Admin API using `kcadm.sh`
  from the official Keycloak image. When changing `dev/keycloak/configure.sh`,
  verify both initial provisioning and reapplying it to an existing realm.
- Preserve existing PostgreSQL data when changing major versions. Document
  how to migrate it to the new version.
- Validate changes to `compose.yaml` with `docker compose config --quiet` and
  smoke-test affected services through `just dev`. See the
  [README](README.md#local-services) for setup and connection details.

## Agent handoffs

- When the user asks to create a `handoff.md` create it in the root of the repository
- Keep `handoff.md` untracked (do not commit or delete
  prior handoff files unless explicitly asked).
- Keep `handoff.md` under 150 lines by replacing completed details with concise summaries.
- When finishing a milestone or when asked to wrap up, update `handoff.md` with:
  1. What changed and how it was verified
  2. Any remaining blockers or edge cases
  3. The immediate next steps
- If an older `handoff.md` exists, replace it with a new `handoff.md` and update the `handoff.md` file.
