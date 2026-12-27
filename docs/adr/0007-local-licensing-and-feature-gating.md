# ADR-0007: Offline-Verifiable Ed25519 Signed License Keys for Local Feature Gating

- **Status**: Deferred
- **Date**: 2026-12-24

> **Note:** Tier and license gating support has been removed from the codebase for now so all features are unrestricted. This ADR is retained for future reference if monetization is reintroduced.

## Context

The project is planned as a solo-built micro-SaaS with a free core tier and future paid Pro/Team features (e.g., multi-pipeline historical trends, team reports, or advanced automated refactor exports). Monetization must respect the product's core constraints:

- **Strict zero-telemetry & air-gap safe by default**: The container runs locally and inside VPN/air-gapped networks where outbound calls to a vendor license server are blocked or forbidden by corporate security policies.
- **Low solo-maintenance burden**: Operating a highly available online license validation API introduces infrastructure costs, downtime risk, GDPR/privacy overhead, and customer outages if the vendor server ever goes down.
- **Fair developer experience**: Paid users should not lose access to their own local SQLite history or basic diagnostic workflows if a license expires.

## Decision

Use **offline-verifiable, Ed25519-signed license keys** checked strictly locally inside the Go backend with **zero outbound network calls**:

1. **Signed token format**:
   - Represent licenses as compact, self-contained ASCII strings:
     `GCA1.<base64url-json-payload>.<base64url-ed25519-signature>`
   - Payload includes minimal claims: `kid` (signing key ID for key rotation), `lic` (license ID), `sub` (licensee/org display label), `tier` (`free`, `pro`, `team`), `iat` (issued at), `exp` (expiry timestamp, optional for perpetual), `max_ver` (maximum supported major/minor version for perpetual fallback), and `features` (explicit entitlement flags).
2. **Cryptographic verification**:
   - Verify signatures locally using Go's standard library **`crypto/ed25519`** against public key(s) embedded in the binary at build time (mapped by `kid` to enable seamless key rotation).
   - Keep the **private signing key strictly outside the repository and container**, stored only in the external checkout/fulfillment workflow (e.g., Stripe, Lemon Squeezy, or Paddle webhook generating and emailing the key upon purchase).
3. **Configuration & centralized entitlement checks**:
   - Accept license keys via `ANALYZER_LICENSE_KEY`, `ANALYZER_LICENSE_FILE` (for mounted secrets/air-gapped installs), or the Settings UI (stored in SQLite when persistent volume is mounted).
   - Centralize all feature checks behind a single Go `entitlements.Checker` service — never scatter ad-hoc license checks across handlers or UI components.
   - Expose resolved status and non-sensitive entitlement flags via `GET /api/v1/capabilities` so the React SPA can adjust UI affordances cleanly (while keeping all real enforcement server-side).
4. **Developer-friendly expiry & perpetual fallback**:
   - Never lock users out of their locally collected data or brick core Free functionality when a license expires.
   - If `max_ver` covers the running binary version, the user retains perpetual Pro access on that release line; newer versions beyond `max_ver` gracefully degrade gated Pro features back to the Free tier with a clear non-intrusive notice.

## Alternatives Considered

### Online license server / periodic phone-home check
- **Pros**: Instant remote revocation, real-time seat counting, and easier trial expiry enforcement.
- **Cons**: Directly violates zero-telemetry and air-gap safety; breaks inside restricted VPNs; creates ongoing server ops/uptime liability for a solo developer; risks locking out paying customers during outages.

### Hardware / machine-fingerprint DRM
- **Pros**: Discourages casual key sharing across multiple machines.
- **Cons**: Unreliable and hostile inside ephemeral Docker containers (hostnames, MAC addresses, and container IDs change on every restart), leading to frustrating false lockouts and high support burden.

### Separate Free vs. Pro Docker images
- **Pros**: Stronger binary separation between free and paid code.
- **Cons**: Doubles build/release/support pipelines and forces users to swap images and re-configure environments just to upgrade.

## Consequences

### Positive
- **100% offline & air-gap compatible**: Works with zero outbound network access and zero telemetry.
- **Minimal operational cost**: No license-validation server to host, scale, or monitor; checkout webhooks only sign and issue keys.
- **Zero cryptographic dependencies**: Uses Go's stdlib `crypto/ed25519` with tiny keys and microsecond verification.
- **Trustworthy upgrade/expiry behavior**: `max_ver` perpetual fallback and graceful Free-tier degradation build goodwill with developers and enterprise buyers.

### Negative / Trade-offs
- **Honor-system copy resistance**: Without online phone-home checks or hardware locks, a determined user can share a key file or patch an open-source binary (generally accepted for developer micro-SaaS; mitigated via clear org licensing terms and trust-based pricing).
- **No instant remote revocation**: Refunded or leaked keys remain valid on older builds until `exp` passes or a newer binary includes a local static revocation list of `lic` IDs.
- **Key management discipline**: The private Ed25519 signing key must be securely stored and backed up; rotation relies on introducing a new `kid` while temporarily retaining the previous public key in new releases.
