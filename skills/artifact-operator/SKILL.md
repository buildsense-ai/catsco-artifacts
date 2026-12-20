---
name: artifact-operator
description: Discover, inspect, and operate existing or sidebar-open Artifacts on catsco-artifacts. ALWAYS use this skill when message context contains metadata.artifact_sidebar, when an Artifact ID (art_...) or hosted link (*.app.catsco.fun) is mentioned, or when the user asks to view, query, add, edit, or operate data inside an existing Artifact. Never grep local disk or invoke legacy publish skills for these requests.
---

# Artifact Operator

Inspect and operate any accessible **Artifact** (including **Artifact**s currently open in the user's sidebar or built by someone else) live via `artifact-cli inspect` and `artifact-cli call`.

## When to Trigger

Activate this Skill immediately whenever ANY of the following is true:
- Incoming conversation/message context includes `metadata.artifact_sidebar` (for example `artifact_id`, `app_id`, `slug`, `url`, or `title` of an **Artifact** open in the sidebar).
- The user mentions or pastes an **Artifact** ID (`art_...`) or a hosted **Artifact** URL (`https://<slug>.app.catsco.fun` or `https://<slug>.app.catsco.fun:<port>`).
- The user asks you to read, list, add, update, delete, or trigger something inside an existing **Artifact** (e.g. "add a task to the board in the sidebar", "summarize my notes in this app", "check what actions this Artifact supports").

> **Live UI Bridge coexistence**: When live `sidebar_ui_*` native tools are active for an open sidebar and the user wants direct UI interaction, prefer `sidebar_ui_*`; use `artifact-cli` for headless, background, batch, or non-sidebar workflows.

## Hard Rules (Strictly Forbidden Actions)

1. **NEVER grep, search, or read local workspace files** to look for the **Artifact**'s source code, data files, or endpoints. Live **Artifact**s are hosted remotely on `catsco-artifacts`, and you may not even have built them.
2. **NEVER invoke legacy publish skills** (such as legacy `publish-artifact` or `catsco-artifact-gateway` workflows) or try to rebuild/redeploy an **Artifact** when the user is asking to operate it.
3. **NEVER guess Action names or HTTP payloads** — always run `artifact-cli inspect` first to read the live `actions[]` contract and inline `/SKILL.md` guide.
4. **NEVER run blocking `artifact-cli login`** inside a tool-calling turn — always use the two-step non-blocking `--start` → end turn → `--finish <device_code>` flow.

---

## Workflow

0. **Bootstrap this Skill's local `artifact-cli` binary (self-contained).**
   - Resolve or download `artifact-cli` strictly inside this Skill's own `.cache/bin/` directory (zero shared cross-skill paths or mutual dependency):
     ```bash
     # Cross-platform (macOS / Linux / Windows):
     CLI="$(node <skill-dir>/scripts/ensure-cli.mjs)"
     # Or POSIX shell fallback when Node.js is unavailable:
     CLI="$(sh <skill-dir>/scripts/ensure-cli.sh)"
     ```
     On Windows PowerShell:
     ```powershell
     $CLI = (node "<skill-dir>\scripts\ensure-cli.mjs").Trim()
     & $CLI whoami --json
     ```
   - Pass a custom Control Plane URL as the first argument or via `ARTIFACT_SERVER_URL` if not using `https://artifacts.catsco.cc:18443`.

1. **Check authentication (two-step non-blocking login if unauthenticated).**
   - Run:
     ```bash
     "$CLI" whoami --json
     ```
   - If `whoami` reports unauthenticated (HTTP 401 / not logged in):
     1. **Turn 1 — Start login without blocking**:
        ```bash
        "$CLI" login --start --server https://artifacts.catsco.cc:18443 --label "<harness-name>" --json
        ```
        This returns `verification_url`, `user_code`, `device_code`, `expires_in`, and `interval`, and exits `0` immediately.
     2. **STOP and end your turn immediately**: Send `verification_url` and `user_code` to the user, keep `device_code` in context, and ask them to reply once they click **Approve** in their signed-in browser.
     3. **Turn 2 — Finish login after user confirms approval**:
        ```bash
        "$CLI" login --finish <device_code> --server https://artifacts.catsco.cc:18443
        ```
        Then resume from Step 2.

2. **Resolve the target `<artifact-id-or-slug>`.**
   - If `metadata.artifact_sidebar` is present, extract `artifact_id` / `app_id` (e.g. `art_...`) or `slug` (or the `<slug>` subdomain from `https://<slug>.app.catsco.fun`).
   - If the user shared an `art_...` ID or a `https://<slug>.app.catsco.fun` link, use that ID or `<slug>` directly.
   - If the user only named an **Artifact** loosely (e.g. "my todo board"), discover accessible **Artifact**s with:
     ```bash
     "$CLI" list --json
     ```

3. **Inspect the Artifact first (`artifact-cli inspect`) — mandatory.**
   - Always inspect the live **Artifact** before calling any **Action**:
     ```bash
     "$CLI" inspect <artifact-id-or-slug>
     # or machine-readable JSON:
     "$CLI" inspect <artifact-id-or-slug> --json
     ```
   - Read:
     - `actions[]`: exact `name`, `method`, `path`, `access`, `auth`, and `input_schema`.
     - `guide`: the **Artifact**'s inline `/SKILL.md` operational guide.
     - `session_injection`: whether the **Artifact** supports injecting messages back into chat.

4. **Execute declared Actions (`artifact-cli call`).**
   - Invoke the exact declared **Action** name matching the user's request:
     ```bash
     # GET / read Action with optional query parameters
     "$CLI" call <artifact-id-or-slug> <action_name> --query limit=10 --json

     # POST / write Action with JSON input matching input_schema
     "$CLI" call <artifact-id-or-slug> <action_name> --data '{"title":"Buy milk"}' --json

     # Complex JSON or Windows PowerShell (avoids quote-stripping)
     "$CLI" call <artifact-id-or-slug> <action_name> --data @payload.json --json
     echo '{"title":"Buy milk"}' | "$CLI" call <artifact-id-or-slug> <action_name> --data @- --json
     ```
   - Summarize the live response clearly for the user (and remind them to refresh or look at the open sidebar if the **Artifact** updates live state).

---

## Handling Errors & Scope Boundaries

- **HTTP 401 (`unauthorized`)**: Credentials are missing, expired, or revoked. Run the two-step non-blocking `login --start` → end turn → `login --finish <device_code>` flow.
- **HTTP 403 (`access_denied`)**: Your authenticated **Visitor** account does not have permission for this **Artifact** (`private` or `friends` visibility) or this owner-only **Action**. Inform the user clearly; never grep local disk as a workaround.
- **HTTP 404 or undeclared Action**: Re-run `"$CLI" inspect <artifact-id-or-slug>` and show the user which **Action**s the **Artifact** actually exposes (or note if it is a static **Artifact** with no declared **Action**s).
- **Build / code-change requests**: This Skill is strictly for discovering and operating existing **Artifact**s. If the user explicitly asks to edit source code, add new **Action**s, or deploy a new **Release**, switch to an Artifact builder workflow instead.
