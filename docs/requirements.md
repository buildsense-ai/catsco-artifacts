# Artifact Platform — Living Requirements (V1)

> **Purpose**: Single source of truth for what `catsco-artifacts` currently commits to support—and what it explicitly excludes. When a requirement is retired, mark it `Deprecated` or remove it here first, then delete the mapped packages/tests listed in [architecture.md](./architecture.md).  
> **Vocabulary**: All terms follow [GLOSSARY.md](../GLOSSARY.md) (`Artifact`, `Release`, `Action`, `Session Grant`, `Visitor`).

---

## Active Requirements

| ID | Capability | Status | Summary |
|---|---|---|---|
| **R1** | **Artifact Lifecycle & Versioning** | `Active` | Create an **Artifact** (blank or from `static` / `node` / `python` starter template); publish immutable **Release**s via authenticated `git push` or packaged `deploy` upload into the same embedded bare Git repo; persist failed build/boot logs without disturbing live traffic; one-click rollback; fork public **Artifact**s without copying `/data` or **Session Grant**s. |
| **R2** | **Automatic Static vs. Dynamic Hosting** | `Active` | Infer mode from `artifact.json`: presence of `start` runs an isolated container (listening on `PORT`); absence of `start` serves static assets (requiring `index.html`). Missing both fails validation with actionable errors. |
| **R3** | **Subdomain Isolation, Independent App Domain & Visibility** | `Active` | Serve **Artifact**s on a dedicated domain (`<slug>.<app-domain>`, e.g. `*.app.catsco.fun`) separate from dual Control Plane hosts (`artifacts.catsco.cc` / `artifacts.catsco.cn`). Support cross-domain silent `handoff_code` SSO into per-subdomain 7-day `HttpOnly` cookies (silent redirect for unauthenticated `private`/`friends`; zero-redirect anonymous read for `public`). Enforce `private`, `friends`, and `public` visibility; strip ingress `X-Catsco-*` and platform `Authorization`/`Cookie` headers before proxying; stamp trusted `X-Catsco-*` headers. |
| **R4** | **Container Sandboxing & Resilience** | `Active` | Behind pluggable `RuntimeDriver` (Docker V1): per-**Artifact** persistent `/data` preserved across **Release**s and rollbacks; CPU/memory/read-only rootfs/`/data` quota caps; per-container isolated `--internal` bridge network; private/host/metadata egress blocking while allowing public HTTP/HTTPS and `PLATFORM_API_URL`; crash backoff restart (3 attempts); 15m idle auto-sleep (with `always_on` opt-out) and transparent cold-wake (including across server restarts). |
| **R5** | **Agent Discovery & Unified Action Proxy** | `Active` | Expose declared `actions[]` and archive `/SKILL.md` (`guide_path`) via `GET /v1/apps/{id}/manifest`; proxy invocations via `POST /v1/apps/{id}/actions/{action}` with `X-Catsco-Actor-Type: agent` and automatic cold-wake, unifying result writeback and active control. |
| **R6** | **Session Grants & Scheduled Wakeups** | `Active` | Store encrypted per-`(artifact_id, user_id)` **Session Grant**s; expose one-click pause/resume, quota updates, and delete; proxy in-container `PLATFORM_API_URL` (`/sessions/create`, `/sessions/inject`) to `ChatHubClient` with strict `(artifact_id, user_id)` isolation, `grant_required`/`grant_paused` responses, idempotency deduplication, short-window burst circuit-breaking, and hourly/daily budgets; persist Cron `schedules[]` run state in SQLite and wake sleeping containers on schedule. |
| **R7** | **CLI, Multi-Device PAT, Standalone UI & Builder Skill** | `Active` | Ship `artifact-cli` sharing `pkg/contract` at compile time (`login`, `logout`, `whoami`, `create`, `deploy`, `logs`, `rollback`, `fork`, `list`, `inspect`, `call`); support user-owned, revocable Personal API Keys (PATs) with browser-approved Device Flow (`/cli-auth`) and Control Plane UI key management; ship a minimal ZH/EN management UI (hiding raw Git concepts by default, local dev switcher + inbox); ship 3 verified starter templates and the official Harness-agnostic [artifact-builder Skill](../skills/artifact-builder/SKILL.md). |

---

## Explicit Out of Scope (Do Not Build Here)

- Local-machine reverse tunnels / SSH-WSS gateways (legacy `catsco-artifact-gateway` stays separate).
- Custom iframe `postMessage` bridge protocols, platform-managed business state stores, or built-in Yjs CRDT engines.
- Chat UI, sidebar browser layout, Harness connection management, or CatsCompany user/friend account tables (owned by CatsCompany / Auth; accessed only via `AuthVerifier`, `ChatHubClient`, and `/v1/apps` read/access endpoints).
- Visual low-code drag-and-drop editors or in-Artifact billing/credit settlement.
- Multi-node cluster scheduling (`packing-cluster` Incus driver deferred to V2 behind `RuntimeDriver`).

---

## Open Follow-ups & Field Findings (V1.2 Plan & 2.0 Deferred — See ADR 0007)

Tracked from live production `Monday` + `Saturday` XiaoBa testing (2026-12-17):

| ID | Area | Target | Owner Boundary | Settled Decision |
|---|---|---|---|---|
| **F1** | **Non-blocking CLI Device Flow** | `V1.2` | `catsco-artifacts` (`artifact-cli` + Skills) | Add `artifact-cli login --start` (immediate non-blocking return of `verification_url`, `user_code`, `device_code`) and `artifact-cli login --finish <device_code>`, keeping blocking `login` for human terminals, eliminating single-turn Agent polling deadlocks. |
| **F2 + F7** | **Self-Contained Dual Skill Packages & CLI Downloads** | `V1.2` (2.0 dist TBD) | `catsco-artifacts` (`skills/` + `/dl/`) | Ship two strictly self-contained Skill packages (`skills/artifact-builder/` and `skills/artifact-operator/`), each with its own `SKILL.md` + `scripts/ensure-cli.sh` downloading `artifact-cli` into that Skill's own `bin/` directory from the server's `/dl/` static route (no cross-skill shared state). Multi-Harness distribution mechanism (platform plugins vs. standalone install vs. SkillHub) deferred to CatsCompany 2.0. |
| **F4** | **Control Plane Anonymous Sign-In Entry** | `V1.2` | `catsco-artifacts` (`internal/webui`) | When unauthenticated, show a clear "Sign in via CatsCompany" button matching the active host (`.cc` → `app.catsco.cc`, `.cn` → `app.catsco.cn`) plus a concise `.cc`/`.cn` cookie-isolation hint. |
| **F5** | **Markdown Chat Link Rendering Bug** | `V1.2` | `cats-company` (transitional) | Fix `findArtifactV2LinksInText` regex so Markdown bold/link delimiters (`*`, `]`, `)`) do not break `new URL(...)`, ensuring `*.app.catsco.fun` link cards and "Open in Sidebar" render reliably in Markdown replies. |
| **F6** | **Passive Session Grant Declaration, `mode`, & Sidebar Control Bar** | `V1.2` (2.0 left-bar picker) | Split: `catsco-artifacts` (contract) / `cats-company` (UI) | **`catsco-artifacts`**: add optional `artifact.json` `session_injection: { enabled, default_mode, reason }` (surfaced on `/access` and `/manifest`) and optional passive `SessionGrant.mode` (`follow_active` \| `pinned_session`, default `pinned_session`); injection runtime remains UI-agnostic. **Legacy `cats-company`**: add V2 sidebar top-bar Grant pill requiring explicit first-time opt-in (`[允许注入当前对话]`, Q9=A) and showing active target + `[切到当前对话]` / `[跟随\|固定]` / `[暂停\|撤销]` + styled fallback `/oauth/artifact-grant` HTML page. **CatsCompany 2.0**: upgrade to native left-sidebar conversation picker + global Grant Center. |
| **F3 + F8** | **Shared-Bot & Third-Party Agent Delegation** | `CatsCompany 2.0` (ADR 0007) | CatsCompany 2.0 + `catsco-artifacts` `AuthVerifier` | Keep V1.1 PAT permissions untouched in V1.2. In CatsCompany 2.0, introduce short-lived (e.g. 5m), single-**Artifact**, `inspect+call`-only per-turn delegation tokens bound to the active caller (`sender_uid`) so shared Bots and paid third-party Agents can operate accessible **Artifact**s under the caller's own identity (and allow removing the legacy `private` sidebar Bot-owner gate safely). |
