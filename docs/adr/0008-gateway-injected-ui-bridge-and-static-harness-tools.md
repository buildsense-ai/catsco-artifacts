# ADR 0008: Gateway-Injected UI Bridge (`artifact.ui-bridge.v1`) and Static Native Harness Tools

## Context

In V1.0–V1.2, Agents could operate hosted **Artifact**s only via Layer-3 server-side `artifact.json` `actions[]` and `artifact-cli`. Migrating existing internal web apps (such as OA systems) revealed three structural gaps:
1. Requiring legacy web apps to design and maintain custom `actions[]` and `SKILL.md` creates prohibitive adoption friction;
2. Server-side API calls do not visibly animate or update the user's open sidebar without manual refresh or custom SSE plumbing;
3. On platforms where multiple users share a single Bot (such as cloud `Saturday`), Layer-3 static Owner PATs suffer from P0 multi-user identity cross-contamination (`F3+F8`).

Meanwhile, exposing dynamic per-page tools directly into an LLM's top-level `tools[]` schema invalidates Prefix Prompt Caches (`Tools[] -> System Prompt -> Messages`) every time the user opens, switches, or closes a sidebar page.

## Decision

1. **Host-agnostic in-browser UI Bridge (`artifact.ui-bridge.v1`) owned by `catsco-artifacts`**:
   - The edge gateway serves `/__artifact/ui-bridge.js` on hosted subdomains (`*.app.catsco.fun`) and optionally injects `<script src="/__artifact/ui-bridge.js" defer></script>` into `200 text/html` responses when `--ui-bridge-enabled` and `--ui-bridge-allowed-origins` are configured (with per-app opt-out via `artifact.json` `ui_bridge.enabled: false`).
   - All DOM parsing (`ui.snapshot`, `<= 12 KiB`), React/Vue-compatible actuation (`ui.act`), sanitized diagnostics (`ui.diagnostics`), and visual feedback (`smooth ~300ms` / `fast 0ms` cursor overlay + instant human takeover via `bridge.abort`) execute strictly **inside the user's browser iframe** under the viewer's own `*.app.catsco.fun` session cookie.
   - `catsco-artifacts` stays 100% decoupled from chat platforms: no `open_ref`, no topic/Bot IDs, no WebSocket routing, and no legacy `cats-company` identifiers inside `catsco-artifacts`.
2. **Host-platform relay & security referee owned by CatsCompany**:
   - The host platform (thin adapter in legacy `cats-company` reusing `artifact_webmcp.go`; native multi-tab Workspace Pane in CatsCompany 2.0) mediates `postMessage` handshakes with strict parent origin allowlisting + one-time `nonce`, binds each active bridge to `(actor_uid, agent_uid, topic_id, browser_conn)`, and relays commands exclusively to the speaking user's own open browser tab.
3. **Fixed static native tools on Agent Harnesses (zero Prompt Cache invalidation)**:
   - Harnesses (`XiaoBa-CLI` natively; future external Harnesses via a thin CatsCo MCP plugin) register **3 unchanging static tools** (`sidebar_ui_snapshot`, `sidebar_ui_act`, `sidebar_ui_diagnostics`) and pass active sidebar `bridge_id` metadata only in per-turn tail context—preserving Prefix Prompt Cache across all LLM providers (Claude, GPT, DeepSeek, Gemini) without vendor-specific `defer_loading`.
4. **Deferred to future iterations**:
   - W3C WebMCP (`navigator.modelContext` / `ui_invoke`) and external MCP Server packaging are explicitly deferred out of V1.3 to keep the initial implementation lean while keeping `artifact.ui-bridge.v1` forward-compatible.

## Considered Options

- **Dynamic per-page MCP tools injected into `tools[]`**: rejected because mutating top-level `tools[]` on sidebar open/close invalidates the entire conversation's Prefix Prompt Cache.
- **Shell CLI (`sidebar-cli`) + Skill for UI Bridge**: rejected for browser actuation due to extra cross-machine HTTP tunneling hops, Windows PowerShell quoting fragility, and lack of real-time `detach`/`abort` push semantics (CLI + Skill remains the right choice for Layer-3 backend lifecycle and batch Actions).
- **Server-side headless browser (Playwright/Skyvern) + video streaming**: rejected for production multi-user use due to session/cookie synchronization complexity, high per-user Chromium memory overhead, and poor handoff UX.
- **Building UI Bridge on legacy `catsco-artifact-gateway`**: rejected because legacy gateway is being retired; building on `catsco-artifacts` makes the core probe permanent and reusable for CatsCompany 2.0.

## Consequences

- Existing deployed **Artifact**s and migrated OA systems gain observable, zero-refresh natural-language sidebar control with zero application code changes.
- In-sidebar UI actions execute under the active human browser's own session cookie, eliminating shared-Bot cross-user identity mixing for sidebar workflows.
- `catsco-artifacts` retains a clean, minimal, host-agnostic contract; only ~120 lines of transitional adapter glue live in legacy `cats-company` and can be cleanly deleted when CatsCompany 2.0 launches.
- Layer-3 server-side `actions[]`, `artifact-cli`, and `Session Grant`s remain untouched and complementary for headless, scheduled, and bulk workflows.
