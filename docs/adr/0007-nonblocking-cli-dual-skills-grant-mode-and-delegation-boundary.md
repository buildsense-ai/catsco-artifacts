# Non-Blocking CLI Login, Self-Contained Dual Skills, Passive Session Grant Mode, and 2.0 Delegation Boundary

V1.2 sharpens four operational boundaries discovered during live production testing with `XiaoBa` while keeping `catsco-artifacts` strictly decoupled from chat UIs and Harness internals:

1. **Two-step non-blocking CLI login**: `artifact-cli login` adds `--start` (returns `verification_url`, `user_code`, and `device_code` immediately without blocking) and `--finish <device_code>` (polls/exchanges once the user approves), while keeping the blocking `login` default for interactive human terminals.
2. **Self-contained dual Skill packages**: Split `skills/artifact-builder` (create/edit/deploy/logs/rollback) and `skills/artifact-operator` (discover and operate existing/sidebar **Artifact**s via `inspect` + `call`). Each Skill package carries its own `scripts/ensure-cli.sh` that downloads the matching OS/arch `artifact-cli` binary into that Skill's own local `bin/` directory (no shared cross-skill state or implicit coupling).
3. **Passive Session Grant declaration and mode metadata**: `artifact.json` supports an optional `session_injection` declaration (`enabled`, `default_mode: "follow_active" | "pinned_session"`, `reason`) surfaced on `/v1/apps/{id}/access` and `/v1/apps/{id}/manifest`, and `SessionGrant` stores an optional `mode` field (`follow_active` or `pinned_session`, defaulting to `pinned_session`). `catsco-artifacts` treats both strictly as passive host metadata—at injection time it only checks grant presence, active/paused status, and rate limits before forwarding `grant_token` to the host platform; the host platform owns all session selection, explicit first-time opt-in confirmation, and target switching.
4. **[P0 HIGH-PRIORITY RISK] Shared-Harness multi-user data cross-contamination & mandatory 2.0 delegation boundary**:
   - **Verified Failure Mode (2026-12-19)**: Static Personal API Keys (PATs) stored on a Harness host (`~/.config/catsco-artifacts/config.json`) identify only the **Harness owner (`C`)**. Whenever multiple non-owner callers (`A` and `B`) share that Harness to run Layer-3 Skill/CLI (`artifact-cli call`) against an `X-Catsco-User-Id`-isolated **Artifact**, the gateway legitimately stamps `X-Catsco-User-Id = C` on every call. This causes:
     1. **Cross-user data pollution**: `A` and `B` read, overwrite, and delete inside `C`'s personal `/data/users/` bucket;
     2. **Browser/Agent split-brain**: `A`'s browser authenticates as `A` via cookie and never sees records the shared Bot wrote under `C`;
     3. **Visibility & authorization mismatch**: Access and owner checks evaluate as `C` instead of the actual caller `A`/`B`.
   - **Architectural Requirement for CatsCompany 2.0 / Raft-style Platforms**: This issue is inherent to any platform where multiple users can invoke a shared Bot, cloud agent, or third-party agent. Before enabling shared-Bot Layer-3 `artifact-cli` operations on multi-user personal-data **Artifact**s, the host platform **MUST** implement short-lived (e.g. 5m), single-**Artifact**, `inspect+call`-only per-turn On-Behalf-Of delegation tokens bound to the active `sender_uid` (injected per turn and never falling back to the Bot owner's static PAT when `sender_uid != bot_owner_uid`; never granting code push, deploy, or delete rights). For live in-sidebar browser workflows, browser-side UI Bridge / WebMCP executes under the human viewer's own session cookie and naturally avoids this cross-contamination.

## Considered Options

- **Keeping blocking `artifact-cli login` and relying on Skill prose to background it**: failed in live `XiaoBa` testing because tool-calling Agents looped polling inside a single turn and deadlocked without delivering `verification_url` to the user.
- **Sharing one `~/.local/bin/artifact-cli` across Skills**: couples Skill directories to a shared global path and breaks clean per-Skill isolation/packaging.
- **Letting `catsco-artifacts` manage conversation lists or iframe `postMessage` routing for `follow_active`**: couples the hosting service to host-platform chat state and violates the plain-browser iframe boundary.
- **Allowing only static Owner PATs forever (no 2.0 delegation token)**: blocks shared-Bot workflows and future paid third-party Agents from operating a caller's accessible **Artifact**s under the caller's own identity.

## Consequences

- Tool-calling Harnesses can reliably run `--start`, end their turn with `verification_url`, and complete auth on the next turn via `--finish`.
- Users or Harnesses can install `artifact-builder`, `artifact-operator`, or both independently with zero cross-directory dependencies.
- Host platforms (both transitional legacy `cats-company` and future CatsCompany 2.0) can render clean in-sidebar Grant controls and switch between `follow_active` and `pinned_session` without any new database tables in legacy `cats-company` and without any code changes inside **Artifact** containers.
- Existing V1.1 permission semantics stay untouched in V1.2 while preserving a clean extension path for CatsCompany 2.0 scoped turn delegation.
