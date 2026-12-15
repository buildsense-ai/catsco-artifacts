# Subdomain isolation for hosted Artifacts

Each hosted Artifact is served on its own subdomain (`<slug>.artifact.<domain>`) using a one-time wildcard DNS record and auto-renewing wildcard TLS certificate, rather than sharing a single domain with path prefixes.

## Considered Options

- **Path prefixes on one Artifact domain** (as used in legacy `catsco-artifact-gateway`): avoids wildcard TLS, but puts untrusted community HTML/JS from different authors in the same browser origin, allowing cross-Artifact `localStorage` and cookie interference.

## Consequences

- Requires one-time wildcard DNS and wildcard TLS setup on the Artifact host; creating new Artifacts thereafter requires zero per-app DNS or proxy reconfiguration.
- Community-public Artifacts can safely coexist on the same host without browser-origin cross-contamination.
