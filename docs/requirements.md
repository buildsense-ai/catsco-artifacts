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

## Open Follow-ups & Field Findings (V1.2 Candidates)

Tracked from real-world live deployment & `Saturday` XiaoBa testing (2026-12-17) for next design/grill round:

| ID | Area | Owner Boundary | Finding & Proposed Direction |
|---|---|---|---|
| **F1** | **Non-blocking CLI Device Flow for Tool-Calling Agents** | `catsco-artifacts` (`artifact-cli` + `SKILL.md`) | Blocking `artifact-cli login` caused a real Agent turn deadlock: the Agent kept looping tool calls waiting for approval and never ended its turn to send `verification_url` to the user. Add two-step non-blocking CLI flags (`login --start` returning `verification_url` + `device_code` immediately, and `login --finish <device_code>`) and enforce an explicit "end turn immediately after sending URL; never poll in a tool loop" rule in `SKILL.md`. |
| **F2** | **Non-Builder Sidebar Operation Discovery** | `SKILL.md` / CatsCompany 2.0 Harness Plugin | `artifact-builder` focuses on building/deploying; when a user simply opens an existing **Artifact** in the sidebar (`metadata.artifact_sidebar`) and asks the Agent to read/control it, the Agent may not activate `artifact-builder`. Short-term: split or add a lightweight `artifact-operator` skill triggered on `artifact_sidebar` / `*.app.catsco.fun`; long-term (CatsCompany 2.0): expose `inspect`/`call` via native Harness plugin prompt/tools. |
| **F3** | **Shared-Bot / Friend-Chat Confused Deputy Guard** | Harness (`XiaoBa` / future Harnesses) & CatsCompany 2.0 | `catsco-artifacts` authenticates the PAT's owning human (`owner_id`). If a cloud Bot holding Owner's PAT accepts commands from a friend or group member (`sender_uid != owner_uid`), that friend could create/modify/delete the Owner's **Artifact**s via the Bot. Policy belongs in Harness/CatsCompany: default to each user's own Agent + own PAT; in shared-Bot chats where `sender_uid != owner_uid`, block Owner-PAT shell/management tools. |
| **F4** | **Control Plane Anonymous State & `.cc`/`.cn` Login UX** | `catsco-artifacts` (`internal/webui`) | Visiting `artifacts.catsco.cc` while logged in only on `app.catsco.cn` (or logged out) shows "匿名游客" with no sign-in button or domain hint because browsers isolate `.cn` vs `.cc` cookies. Add a clear "Sign in via CatsCompany" button matching the current host (`.cc` -> `app.catsco.cc`, `.cn` -> `app.catsco.cn`) and a cross-domain tip. |
| **F5** | **Inline Chat Link "Open in Sidebar" Placement** | `cats-company` / CatsCompany 2.0 UI | Rendering the `"Open in Sidebar"` card only at the very bottom of long Markdown replies hides the button off-screen near the URL. Render the sidebar-open affordance inline or directly adjacent to the `*.app.catsco.fun` link (or open in sidebar on click with a secondary external-tab icon). |
| **F6** | **Native Session Grant UX & Active Target Visibility** | CatsCompany 2.0 Sidebar UI (+ `catsco-artifacts` grant metadata) | V1.1's minimal standalone `/oauth/artifact-grant` HTML page is visually bare and decoupled from which conversation's sidebar is currently open—causing user confusion when clicking inject inside another Bot's sidebar. In CatsCompany 2.0: replace the standalone HTML page with a native in-sidebar confirmation modal that **pre-selects the currently open conversation by default** (while allowing switching to any Bot conversation), and display a persistent `Injecting to: <Session> [Switch | Pause]` indicator in the sidebar header. |
