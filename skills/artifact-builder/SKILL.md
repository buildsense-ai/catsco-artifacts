---
name: artifact-builder
description: Build, configure, deploy, debug, inspect, or automate hosted Artifacts on catsco-artifacts. Use when creating a new static or dynamic Artifact from starter templates, writing artifact.json (start, healthcheck, actions, schedules, guide_path), isolating per-Visitor /data storage, calling PLATFORM_API_URL for Session Grant injections, or operating Artifacts with artifact-cli.
---

# Artifact Builder

Build and operate **Artifact**s on `catsco-artifacts` using canonical domain terms (`Artifact`, `Release`, `Action`, `Session Grant`, `Visitor`).

## Workflow

0. **Verify authentication first (`whoami` → `login`).**
   - Always run `artifact-cli whoami` before creating, deploying, inspecting, or calling **Artifact**s.
   - If `whoami` reports unauthenticated (HTTP 401 / not logged in):
     1. Run `artifact-cli login --server https://artifacts.catsco.cc --label "<harness-name>"` (omit `--server` if `ARTIFACT_SERVER_URL` / `ARTIFACT_SERVER` or local config is already set).
     2. Immediately forward the printed `verification_url` (for example `https://artifacts.catsco.cc/cli-auth?code=XXXX-XXXX`) and `user_code` to the user so they can click **Approve** in their signed-in browser while `artifact-cli login` polls.
     3. Wait for `artifact-cli login` to finish and persist credentials to `~/.config/catsco-artifacts/config.json` (mode `0600`), then proceed.
   - For headless/CI environments with an existing Personal API Key (PAT), run `artifact-cli login --server https://artifacts.catsco.cc --token <pat>` or export `ARTIFACT_TOKEN`.
   - *Done when*: `artifact-cli whoami` prints the authenticated **Visitor** ID and active Control Plane server.
1. **Choose hosting mode and start from a template.**
   - Pure client-side UI (no backend state, no **Action**s): copy `templates/static`.
   - Backend API, persistent `/data`, declared **Action**s, schedules, or Agent injection: copy `templates/node` (Node.js) or `templates/python` (Python 3).
   - *Done when*: workspace contains `artifact.json`, `SKILL.md`, and either `index.html` (static) or the server entrypoint (dynamic).
2. **Implement storage isolation and `artifact.json` contract.**
   - Dynamic **Artifact**s read `PORT` and `DATA_DIR`, expose `healthcheck`, isolate personal state per `X-Catsco-User-Id`, and declare every Agent-callable **Action** in `artifact.json`.
   - Write `/SKILL.md` documenting how Agents should use declared **Action**s.
   - *Done when*: every declared **Action** path exists, healthcheck returns HTTP 200, and personal reads/writes reject missing `X-Catsco-User-Id` with HTTP 401.
3. **Create and deploy a Release.**
   - Create the **Artifact** (`artifact-cli create <slug> --title "..." --visibility private|friends|public`), then publish with `artifact-cli deploy <artifact-id> .` (or `git push` to the **Artifact**'s `git_url`).
   - Share the hosted **Artifact** URL (`https://<slug>.app.catsco.fun`) with the user.
   - *Done when*: the command returns a promoted `live` **Release** ID and hosted **Artifact** URL (`https://<slug>.app.catsco.fun`, or `<slug>.artifact.<domain>` in legacy `--domain` mode).
4. **Verify live behavior and self-diagnose failures.**
   - Run `artifact-cli inspect <artifact-id>` to confirm declared **Action**s and `/SKILL.md` load cleanly; exercise **Action**s with `artifact-cli call`.
   - If a **Release** fails validation or healthcheck, the previous live **Release** stays online; run `artifact-cli logs <artifact-id>` to read build/startup output, fix the issue, and redeploy (or run `artifact-cli rollback <artifact-id>`).
   - *Done when*: `inspect` matches expected **Action**s and live calls succeed with isolated **Visitor** state.

---

## Domain Roles & Multi-Device PAT Portability

- **Control Plane (`https://artifacts.catsco.cc` and `https://artifacts.catsco.cn`)**:
  - Hosts the Control Plane API (`/v1/*`), embedded Git host, Management UI, API Keys management, and browser Device Flow approval page (`/cli-auth`).
  - Both `.cc` and `.cn` share the exact same backend database and authentication seam; point `artifact-cli --server` at the Control Plane URL (e.g. `https://artifacts.catsco.cc`).
- **Hosted Artifact Domain (`https://<slug>.app.catsco.fun`)**:
  - Dedicated registered domain serving live user **Artifact** web traffic, physically isolated from the Control Plane and main sites at the browser eTLD+1 boundary with per-subdomain `HttpOnly` session cookies.
  - Always share the permanent `https://<slug>.app.catsco.fun` URL with users (never share Control Plane `/v1/apps/...` URLs as the user-facing **Artifact** link).
- **Multi-Device Personal API Keys (PATs) & Cross-Harness Portability**:
  - **Artifact** ownership belongs to the authenticated user account—never to a single device, machine, or Coding Harness.
  - Each Harness (cloud `XiaoBa`, desktop Claude Code, home `dsh`, `pi`, Codex) should authenticate with its own named PAT via `artifact-cli login --label "<harness-name>"` (or create one in the Control Plane **API Keys** UI).
  - Any Harness authenticated under the same user account can `list`, `git clone`/`git push`, `deploy`, `logs`, `rollback`, `inspect`, and `call` the user's **Artifact**s seamlessly.
  - Revoking one device key (`artifact-cli logout --revoke` or revoking in the Control Plane **API Keys** UI) immediately invalidates only that device's PAT without disrupting other Harnesses.

---

## Static vs. Dynamic Detection

The Release pipeline infers hosting mode directly from `artifact.json`:

| `artifact.json` | Detected Mode | Requirement |
|---|---|---|
| `"start"` is non-empty | `dynamic` | Builds container (auto-generated Dockerfile for `node`/`python`, or custom `Dockerfile`), mounts `/data`, gates promotion on `healthcheck`. |
| `"start"` is omitted/empty | `static` | Serves files directly without a container; requires `index.html` at the archive root. |
| No `"start"` and no `index.html` | Rejected (HTTP 422) | Fails validation without touching the current live **Release**. |

## Container Runtime Contract (Dynamic Artifacts)

- **Environment variables injected by the runtime**:
  - `PORT`: TCP port to bind on `0.0.0.0` (matches `artifact.json` `port`, default `8080`).
  - `DATA_DIR`: persistent writable directory (`/data` in containers). Preserved untouched across every new **Release** and rollback.
  - `APP_ID`: current **Artifact** ID.
  - `PLATFORM_API_URL`: fixed per-**Artifact** platform endpoint for **Session Grant** callbacks (already path-authenticated; attach `Authorization: Bearer $PLATFORM_API_TOKEN` when `PLATFORM_API_TOKEN` is also set).
- **Lifecycle & health**:
  - `healthcheck`: HTTP path polled until `2xx` before promoting traffic (default `/healthz`).
  - **Idle auto-sleep**: dynamic containers sleep after 15 minutes of inactivity and cold-wake transparently on the next request. Owners can opt out via `always_on: true` (`PATCH /v1/apps/{id}` or Management UI).
  - **Crash recovery**: exited containers auto-restart with backoff up to 3 attempts before marking `unhealthy`.
  - **Isolation & egress**: hard CPU/memory/PID/tmpfs caps apply; outbound traffic allows public HTTP/HTTPS via `HTTP_PROXY`/`HTTPS_PROXY` while private, host, and metadata IPs are blocked.

## Trusted Visitor Headers & `/data` Isolation

The edge gateway strips all client-supplied `X-Catsco-*` headers on ingress and stamps trusted headers from the platform Auth seam:

| Header | Meaning |
|---|---|
| `X-Catsco-User-Id` | Authenticated **Visitor** ID (absent for anonymous **Visitor**s on public **Artifact**s). |
| `X-Catsco-User-Name` | Authenticated **Visitor** display name. |
| `X-Catsco-Artifact-Id` | Target **Artifact** ID. |
| `X-Catsco-Artifact-Slug` | Target **Artifact** subdomain slug. |
| `X-Catsco-Actor-Type` | Stamped on **Action** proxy calls (`agent`). |
| `X-Catsco-Is-Owner` | `"true"` or `"false"` stamped on **Action** proxy calls. |

**Per-Visitor storage rules**:
- Key every personal record under `${DATA_DIR}/users/` using a traversal-proof, collision-proof filename derived from `X-Catsco-User-Id` (for example `<sanitized-prefix>_<sha256-hex-16>.json`) and verify the resolved path stays inside `${DATA_DIR}/users/`.
- Write files atomically (write temp file in the same directory, then rename).
- Allow anonymous `GET` browsing on public **Artifact**s when appropriate; return `401` on personal reads/writes whenever `X-Catsco-User-Id` is empty.

## `artifact.json` Contract (`actions[]`, `guide_path`, `schedules[]`)

```json
{
  "name": "my-notes",
  "title": "My Notes",
  "description": "Personal notes with Agent collaboration.",
  "runtime": "node",
  "build": "",
  "start": "node server.js",
  "port": 8080,
  "healthcheck": "/healthz",
  "guide_path": "/SKILL.md",
  "actions": [
    {
      "name": "list_notes",
      "description": "List notes for the authenticated Visitor.",
      "method": "GET",
      "path": "/api/notes",
      "access": "read",
      "auth": "required"
    },
    {
      "name": "add_note",
      "description": "Save a new note for the authenticated Visitor.",
      "method": "POST",
      "path": "/api/notes",
      "access": "write",
      "auth": "required",
      "input_schema": {
        "type": "object",
        "required": ["text"],
        "properties": { "text": { "type": "string" } }
      }
    }
  ],
  "schedules": [
    {
      "name": "daily-digest",
      "cron": "0 9 * * *",
      "method": "POST",
      "path": "/api/cron/digest"
    }
  ]
}
```

- **`actions[]`**: `method` defaults to `POST`; write actions (`POST`/`PUT`/`PATCH`/`DELETE` or `access: "write"`) and `auth: "required"` enforce an authenticated **Visitor**; `auth: "owner"` or `access: "owner"` restricts invocation to the **Artifact** owner.
- **`guide_path`**: defaults to `/SKILL.md`; the platform reads this file directly from the deployed **Artifact** archive (no HTTP route needed) and returns it inline via `GET /v1/apps/{id}/manifest` and `artifact-cli inspect`.
- **`schedules[]`**: standard 5-field UTC cron expressions (`min hour dom month dow`). The scheduler wakes sleeping dynamic **Artifact**s and stamps `X-Catsco-Schedule-Name`.

## Proactive Agent Triggers (`PLATFORM_API_URL`)

An **Artifact** triggers a **Visitor**'s granted Agent destination by calling `PLATFORM_API_URL` directly—never store ChatHub URLs or grant tokens inside **Artifact** code:

- **Create a new visible task session**: `POST ${PLATFORM_API_URL}/sessions/create`
  ```json
  { "user_id": "<X-Catsco-User-Id>", "title": "Daily summary", "prompt": "Review open tasks", "idempotency_key": "<unique-key>" }
  ```
- **Inject a visible message**: `POST ${PLATFORM_API_URL}/sessions/inject`
  ```json
  { "user_id": "<X-Catsco-User-Id>", "session_id": "<optional>", "message": "Summarize my notes", "idempotency_key": "<unique-key>" }
  ```

Always supply an `idempotency_key` so retries deduplicate cleanly. Handle platform responses explicitly in your UI/API:
- `403` with `code: "grant_required"`: **Visitor** has not authorized a **Session Grant** yet; surface `grant_url` (when present) or prompt them to authorize a **Session Grant** in the Management UI.
- `403` with `code: "grant_paused"`: **Visitor** paused their **Session Grant**; stop retrying and inform them they can resume it anytime.
- `429` with `Retry-After`: burst circuit-breaker or hourly/daily budget hit; back off instead of looping.

### Session Grant Management & Local Dev Self-Testing

**Visitor**s (and test harnesses) manage **Session Grant**s on the control-plane API with `Authorization: Bearer <token>` (accepting either Artifact ID or slug for `{id}`):

- `POST /v1/apps/{id}/grants` — create or update the authenticated **Visitor**'s **Session Grant** with `grant_token` (required) and optional destination/quota fields (`target_session_id`, `harness_label`, `allow_create_session`, `burst_limit`, `hourly_limit`, `daily_limit`, `status`).
  ```json
  { "grant_token": "dev-grant-token", "target_session_id": "sess_main", "harness_label": "local-agent", "allow_create_session": true }
  ```
- `GET /v1/apps/{id}/grants` (or `GET /v1/grants`) — list the authenticated **Visitor**'s **Session Grant**s.
- `PATCH /v1/apps/{id}/grants/{grant_id}` — toggle `status` (`"active"` or `"paused"`), update destination fields (`target_session_id`, `harness_label`, `allow_create_session`), or adjust quotas (`burst_limit`, `hourly_limit`, `daily_limit`).
- `DELETE /v1/apps/{id}/grants/{grant_id}` — revoke and delete the **Session Grant**.
- `GET /v1/dev/inbox` (and `DELETE /v1/dev/inbox`) — available in `--chathub-mode=dev` to inspect or clear simulated ChatHub sessions and injected messages during self-testing.

## `artifact-cli` Workflows & Starter Templates

`artifact-cli` resolves credentials in order of precedence: explicit CLI flags (`--server`, `--token`) > environment variables (`ARTIFACT_SERVER_URL` / `ARTIFACT_SERVER`, `ARTIFACT_TOKEN`) > saved local config (`~/.config/catsco-artifacts/config.json`, or `$XDG_CONFIG_HOME/catsco-artifacts/config.json`, or `--config <path>`). Pass `--json` on any command for machine-readable output. Commands accepting `<artifact-id-or-slug>` resolve either the Artifact ID (`art_...`) or its slug.

```bash
# Authentication (first run & multi-device PAT management)
artifact-cli whoami
artifact-cli login --server https://artifacts.catsco.cc --label "my-harness"
artifact-cli login --server https://artifacts.catsco.cc --token <pat>   # headless / CI
artifact-cli logout [--revoke]

# Dev / Ops lifecycle
artifact-cli create my-notes --title "My Notes" --visibility private
artifact-cli deploy <artifact-id-or-slug> ./templates/node
artifact-cli logs <artifact-id-or-slug> [--release <release-id>]
artifact-cli rollback <artifact-id-or-slug> [--release <release-id>]
artifact-cli fork <public-artifact-id-or-slug> [--slug my-fork]

# Runtime collaboration (any Harness)
artifact-cli list [--mine] [--visibility public]
artifact-cli inspect <artifact-id-or-slug>
artifact-cli call <artifact-id-or-slug> add_note --data '{"text":"Ship v1"}'
artifact-cli call <artifact-id-or-slug> add_note --data @payload.json
echo '{"text":"Ship v1"}' | artifact-cli call <artifact-id-or-slug> add_note --data @-
artifact-cli call <artifact-id-or-slug> list_notes --query limit=10
```

> **Windows PowerShell tip**: Prefer `--data @payload.json` or piping JSON via `--data @-` so PowerShell quote-stripping does not mangle inline JSON payloads.

Starter templates in this repository:
- `templates/static` — zero-container static Artifact (`artifact.json` without `start`, `index.html`, `SKILL.md`).
- `templates/node` — zero-dependency Node.js dynamic server (`artifact.json`, `package.json`, `server.js`, `SKILL.md`).
- `templates/python` — zero-dependency Python 3 dynamic server (`artifact.json`, `server.py`, `SKILL.md`).
