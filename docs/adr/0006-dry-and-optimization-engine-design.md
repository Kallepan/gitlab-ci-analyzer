# ADR-0006: Deterministic YAML AST Optimization Engine with Future Opt-In LLM Extension Point

- **Status**: Accepted
- **Date**: 2026-12-24

## Context

The DRY & Optimization Engine detects duplicated CI blocks (`script`, `before_script`, `rules`, `variables`) and proposes concrete improvements (`extends`, YAML anchors, `!reference`, and `needs:` DAG optimizations).

Two competing priorities shape this decision:

- **Privacy & air-gap posture**: The tool is strict zero-telemetry and air-gap safe by default. Enterprise developers frequently cannot send proprietary `.gitlab-ci.yml` files (which contain internal service names, deployment topology, and runner tags) to third-party cloud LLM APIs.
- **Reliability & explainability**: Optimization recommendations must be reproducible, verifiable, fast, free of hallucinations, and grounded in exact file/line coordinates from Config Source Mapping ([ADR-0004](./0004-yaml-resolution-and-source-mapping-strategy.md)).
- **Future roadmap**: After v1 establishes a trustworthy deterministic core, an optional opt-in LLM assistant (supporting local models like Ollama or BYOK cloud APIs) can add higher-level natural-language explanations and guided refactoring patches.

## Decision

Build v1 as a **100% deterministic, zero-network local analysis engine** operating on the `yaml.Node` AST, resolved `merged_yaml`, and Pipeline X-Ray timing data. Reserve a clean, **disabled-by-default extension point** for post-v1 opt-in LLM integration:

1. **Composable `Analyzer` interface (v1 core)**:
   - Define a uniform Go interface where each rule inspects an `AnalysisContext` (raw `yaml.Node` ASTs + Provenance Index from [ADR-0004](./0004-yaml-resolution-and-source-mapping-strategy.md), resolved `merged_yaml`, and optional Pipeline X-Ray duration metrics from [ADR-0005](./0005-job-trace-ingestion-and-timing-extraction.md)) and emits typed `Finding` records:
     - Stable rule ID, severity, confidence, category (`DRY`, `DAG`, `Performance`, `Maintainability`)
     - Exact origin file and line ranges
     - Estimated time/line savings (when backed by observed pipeline timings)
     - Deterministic patch/suggestion snippet
2. **Core v1 deterministic analyzers**:
   - **DRY duplication detection**: Normalize `yaml.Node` subtrees (stripping comments/formatting while preserving command order and values) to compute structural hashes for exact duplicates and token/sequence similarity scores for near-duplicates across `script`, `before_script`, `rules`, and `variables`. Recommend idiomatic GitLab refactors (`extends`, YAML anchors, or `!reference`) weighted by file locality (e.g., anchors only within the same file; `extends`/`!reference` across included files).
   - **`needs:` DAG & critical-path optimizer**: Construct the pipeline execution graph from stage order and existing `needs:` declarations. Combine it with observed job durations from Pipeline X-Ray to compute the critical path and identify safe opportunities where explicit `needs:` edges could reduce wall-clock duration.
   - **CI hygiene & performance rules**: Deterministic checks for common anti-patterns (e.g., `cache:policy` defaulting to `pull-push` on read-only jobs, missing `expire_in` on large artifacts, unpinned floating image tags like `:latest`, duplicate `apt`/`npm` installs lacking cache keys).
3. **Post-v1 opt-in `RefactorAdvisor` extension point**:
   - Define an optional, interface-isolated `RefactorAdvisor` hook that is **disabled by default (`noop`)** in v1 and introduces zero network dependencies.
   - Future LLM implementations (local Ollama / OpenAI-compatible endpoints or BYOK cloud APIs) must be explicitly opted into by the user, apply pre-send secret/URL redaction on YAML snippets, clearly label AI-generated suggestions, and validate any generated YAML refactor against GitLab's CI Lint API before recommending it.

## Alternatives Considered

### LLM-first / cloud-assisted analysis in v1
- **Pros**: Flexible prose explanations and broader pattern matching without writing explicit rules.
- **Cons**: Breaks strict zero-telemetry and air-gap requirements; introduces API key friction and per-token costs; produces non-deterministic and occasionally invalid GitLab YAML suggestions; sends sensitive CI topology to external vendors.

### Regex / plain-text linting without YAML AST
- **Pros**: Very quick initial prototype.
- **Cons**: Fragile with YAML indentation, multiline shell blocks, anchors, comments, and `!reference` tags; high false-positive rate and unable to map findings accurately back to origin files/lines.

## Consequences

### Positive
- **Zero-network, air-gap compliant**: Runs entirely locally with zero external API keys, latency, or token costs.
- **Deterministic & trustworthy**: Every finding is reproducible, testable via Go unit tests with fixture YAML repos, and linked to exact file/line coordinates.
- **Actionable impact estimates**: Combining DAG structure with observed Pipeline X-Ray timings prioritizes changes that actually shorten the critical path rather than stylistic noise.
- **Clean evolution path**: Post-v1 LLM integration plugs cleanly into `RefactorAdvisor` without coupling or rewriting the core engine.

### Negative / Trade-offs
- **Upfront rule engineering**: Each optimization pattern requires explicit AST logic and edge-case testing.
- **Conservative DAG suggestions**: Static analysis cannot always prove hidden runtime side effects (e.g., shared staging environments or external artifacts), so `needs:` recommendations must carry clear caveat labels for human review.
- **Near-duplicate tuning**: Similarity thresholds require calibration to balance catching meaningful reuse against noisy false positives.
