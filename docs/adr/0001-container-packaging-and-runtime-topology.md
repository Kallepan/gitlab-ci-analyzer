# ADR-0001: Single Self-Contained Multi-Arch Docker Image with Embedded SPA

- **Status**: Accepted
- **Date**: 2026-12-24

## Context

This project is a solo-built micro-SaaS dashboard designed to run locally on a developer's machine or inside a private corporate/VPN network. Low user friction, minimal operational footprint, and predictable maintenance are essential:

- Developers should be able to launch the dashboard with a single `docker run` command without cloning repositories, installing runtimes, or managing Compose stacks.
- Team members use both x86_64 Linux/Windows hosts and ARM64 machines (Apple Silicon, AWS Graviton), requiring native multi-architecture images.
- The tool must be **zero-telemetry** and **air-gap safe by default**: it cannot depend on external CDNs, hosted fonts, remote icon packs, or outbound update checks at runtime.
- As a solo maintainer, running separate release pipelines for a frontend server, backend API, and database increases bug surface area and support overhead.

## Decision

Package the entire application as a **single, self-contained multi-arch Docker image** serving a static Go binary with the compiled React SPA embedded inside it:

1. **Multi-stage Docker build**:
   - **Frontend stage (`node:24-alpine`)**: Installs dependencies and builds the React + TypeScript + Vite SPA into a static `dist/` bundle with all JavaScript, CSS, fonts, and SVG icons bundled locally (zero external CDN references).
   - **Backend stage (Go toolchain)**: Compiles a fully static binary with `CGO_ENABLED=0`, embedding `dist/` via Go's `//go:embed` directive and serving both `/api/*` endpoints and SPA fallback routes from a single `net/http` server.
   - **Runtime stage (`gcr.io/distroless/static-debian12:nonroot`)**: Copies only the static binary and system CA certificates, running as a non-root UID with no shell or package manager.
2. **Multi-architecture manifests**: Publish `linux/amd64` and `linux/arm64` images under a single manifest tag using Docker Buildx (cross-compiling Go natively for both architectures without QEMU bottlenecks).
3. **Minimal runtime contract**:
   - Single exposed HTTP port (`:8080`), with documentation recommending loopback binding (`-p 127.0.0.1:8080:8080`) for local use.
   - Single optional persistent volume mount (`/data`) for SQLite storage (see [ADR-0002](./0002-local-persistence-and-api-caching.md)); runs cleanly with no volume mounted.
   - Zero outbound network connections except to the GitLab instance URL explicitly configured by the user.

## Alternatives Considered

### Multi-container `docker-compose` stack (Nginx + API + external DB)
- **Pros**: Familiar separation of concerns; independent container scaling.
- **Cons**: High user friction (requires downloading a Compose file and managing 3+ containers, networks, and ports); unnecessary operational overhead for a single-user local tool; harder to distribute inside restricted corporate registries.

### Single container with Node.js or Python runtime
- **Pros**: Single language option (Node.js/TS) or mature data libraries (Python).
- **Cons**: Significantly larger final image sizes (150–400+ MB vs. ~20–30 MB), higher idle RAM usage, slower startup, and larger OS/runtime CVE surface area. Streaming large job traces concurrently is also less memory-predictable than Go.

### Desktop app (Electron / Tauri)
- **Pros**: Native OS integration and OS keychain access.
- **Cons**: Platform-specific code signing, notarization, and auto-updater maintenance burden for a solo developer; harder to run inside headless dev containers or internal Docker servers.

## Consequences

### Positive
- **Zero-friction onboarding**: Users run one command (`docker run --rm -p 127.0.0.1:8080:8080 ...`) to access the full UI and API.
- **Tiny, secure image footprint**: Static `CGO_ENABLED=0` Go binary on `distroless:nonroot` minimizes attack surface, CVE noise, and pull times.
- **Air-gap safe out of the box**: All frontend assets are compiled into the binary; the image can be mirrored once to a private registry and run with no internet access.
- **Cross-platform consistency**: Identical runtime behavior on Intel/AMD Linux, Windows WSL2, Apple Silicon, and ARM64 servers.
- **Simple solo CI/CD**: One build artifact, one version number, and zero API/UI version skew.

### Negative / Trade-offs
- **Embedded frontend rebuilds**: Even small UI tweaks require rebuilding the Go binary and Docker image (mitigated in local dev by running Vite's dev server proxied to Go).
- **No shell in runtime container**: Debugging inside `distroless` cannot use `docker exec ... sh`; diagnostics rely on structured logs, a `/healthz` endpoint, and explicit CLI flags/debug logging.
- **Pure-Go dependency constraint**: Staying `CGO_ENABLED=0` restricts certain C-backed libraries (addressed for SQLite in [ADR-0002](./0002-local-persistence-and-api-caching.md)).
