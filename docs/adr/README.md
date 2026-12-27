# Architecture Decision Records (ADRs)

This directory documents the architectural decisions for the **GitLab CI Analyzer** — a local, Dockerized web dashboard for debugging and optimizing GitLab CI pipelines (Pipeline X-Ray, Config Source Mapping, and DRY & Optimization Engine).

All records follow a lightweight [MADR](https://adr.github.io/madr/)-style format (`Status`, `Date`, `Context`, `Decision`, `Alternatives Considered`, `Consequences`).

## Architectural Baseline

- **Backend**: Go static binary (`CGO_ENABLED=0`)
- **Frontend**: React + TypeScript + Vite SPA embedded into the Go binary via `//go:embed`
- **Packaging**: Single multi-arch Docker image (`linux/amd64` + `linux/arm64`)
- **Persistence**: Embedded SQLite (`modernc.org/sqlite`) with graceful `:memory:` fallback
- **Authentication**: Personal, Project, or Group Access Token (`read_api`); in-memory/env var by default with opt-in encrypted SQLite storage
- **GitLab Compatibility**: GitLab.com and self-hosted GitLab instances including GitLab 19.x
- **Privacy & Network Posture**: Strict zero-telemetry and air-gap safe by default — no outbound analytics, update checks, CDNs, or phone-home license calls; outbound network traffic is strictly limited to the user-configured GitLab instance URL
- **Analysis Engine**: 100% deterministic local YAML AST analysis in v1, with optional opt-in LLM integration planned as a post-v1 follow-up

## Index

| ADR | Title | Status | Date | Summary |
| --- | --- | --- | --- | --- |
| [0001](./0001-container-packaging-and-runtime-topology.md) | Single Self-Contained Multi-Arch Docker Image with Embedded SPA | Accepted | 2026-12-24 | Package the Go API and React/Vite SPA into one static `distroless` multi-arch image (`amd64`/`arm64`) with zero CDN dependencies. |
| [0002](./0002-local-persistence-and-api-caching.md) | Embedded SQLite Persistence and Tiered GitLab API Caching | Accepted | 2026-12-24 | Use pure-Go SQLite (`modernc.org/sqlite`) with WAL mode, `:memory:` fallback, and tiered caching without storing raw job logs. |
| [0003](./0003-token-authentication-and-credential-handling.md) | Token Authentication, Credential Handling, and Self-Hosted TLS Support | Accepted | 2026-12-24 | Accept `read_api` tokens (in-memory/env by default, opt-in AES-256-GCM SQLite storage) plus custom self-hosted URLs and CA certs. |
| [0004](./0004-yaml-resolution-and-source-mapping-strategy.md) | Hybrid YAML Resolution via GitLab CI Lint API and Local AST Source Mapping | Accepted | 2026-12-24 | Merge via project-scoped CI Lint API (GitLab.com & 19.x) and reconcile resolved keys back to origin files/lines via local `yaml.v3` AST analysis. |
| [0005](./0005-job-trace-ingestion-and-timing-extraction.md) | On-Demand Streaming Job Trace Ingestion and ANSI Section Timing Extraction | Accepted | 2026-12-24 | Stream job traces on demand in O(1) memory per job via bounded worker pool, extracting section timestamps without polling or OOM risk. |
| [0006](./0006-dry-and-optimization-engine-design.md) | Deterministic YAML AST Optimization Engine with Future Opt-In LLM Extension Point | Accepted | 2026-12-24 | Ship deterministic AST-based DRY and DAG analyzers in v1 behind a composable interface, reserving a disabled-by-default `RefactorAdvisor` hook for post-v1 LLMs. |
| [0007](./0007-local-licensing-and-feature-gating.md) | Offline-Verifiable Ed25519 Signed License Keys for Local Feature Gating | Deferred | 2026-12-24 | Deferred — tier/licensing support removed for now so all features are unrestricted. |

## Status Definitions

- **Proposed**: Draft architectural decision open to review and revision during prototyping.
- **Accepted**: Committed architectural decision actively guiding implementation.
- **Deferred**: Decision postponed and not currently implemented in the codebase.
- **Deprecated**: Decision that is no longer recommended and should not be used for new work.
- **Superseded**: Decision replaced by a newer ADR (linked from the superseded record).
