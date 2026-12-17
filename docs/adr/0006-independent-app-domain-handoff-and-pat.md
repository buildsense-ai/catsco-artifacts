# Independent App Domain, Cross-Domain Handoff, and Multi-Device Personal API Keys

Hosted **Artifact** web traffic is served under a dedicated registered domain (`*.app.catsco.fun`), physically separated from the Control Plane (`artifacts.catsco.cc` and `artifacts.catsco.cn`) and CatsCompany main sites (`app.catsco.cc` and `app.catsco.cn`). Browser authentication crosses the domain boundary via a short-lived signed `handoff_code` exchanged for a per-subdomain `HttpOnly` cookie, while any Harness authenticates to the Control Plane and embedded Git host via user-owned, revocable Personal API Keys (PATs) issued manually or through OAuth Device Flow (`artifact-cli login`).

## Considered Options

- **Serving Artifacts on a subdomain of the company main domain (`*.artifact.catsco.cn`)**: allows sharing the `.catsco.cn` cookie directly, but breaks automatic login for `.cc` users, forces link migration if main-site domains consolidate, and places untrusted user HTML/JS in the same browser site (Same-Site) as the company login domain and Control Plane.
- **Sharing one parent wildcard cookie across `.app.catsco.fun`**: avoids a first-visit handoff per **Artifact**, but allows one untrusted **Artifact** to interfere with cookies belonging to sibling **Artifact**s.
- **Reusing short-lived CatsCompany user JWTs inside Harnesses**: couples every third-party Harness (`XiaoBa`, `dsh`, `pi`, Claude Code, Codex) to CatsCompany token refresh flows.

## Consequences

- Untrusted user **Artifact**s are isolated from both CatsCompany main sites (`.cc` and `.cn`) and the Control Plane at the browser eTLD+1 boundary, and from sibling **Artifact**s via per-subdomain cookies.
- **Artifact** URLs (`https://<slug>.app.catsco.fun`) remain permanent regardless of whether CatsCompany runs dual `.cc`/`.cn` domains or consolidates onto `.cc`.
- First visits to an unauthenticated `private` or `friends` **Artifact** incur one ~0.3s silent redirect round-trip to the main-site handoff endpoint; direct links to `public` **Artifact**s open immediately without redirect for anonymous **Visitor**s.
- Every Harness belonging to the same **Visitor** shares full ownership across all of that user's **Artifact**s while using independently revocable per-device keys.
