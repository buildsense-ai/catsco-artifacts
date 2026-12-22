# ADR 0009: Unified Workspace Pane Seam and Decoupled External Browser Pool (CatsCo 2.0 Direction)

> **Scope Note**: This ADR records cross-platform architectural seams for **CatsCo 2.0** and a future standalone **Browser Pool Service** decided during V1.3 follow-up design (2026-12-22). It does **not** add external-browser responsibilities into `catsco-artifacts`, which remains strictly focused on hosted **Artifact**s (R1–R8).

## Context

Following the live rollout of V1.3 Gateway-Injected UI Bridge (`ADR 0008`), we evaluated how a pure-Web CatsCo 2.0 platform should support observable, human-in-the-loop Agent control of **third-party public websites** (outside `catsco-artifacts`) while keeping resource usage bounded and supporting multiple external Agent Harnesses (XiaoBa, Codex, Antigravity, Claude Code, Cursor, CLI Agents):

1. **Browser security physics**: Pure web apps cannot embed arbitrary third-party websites in `<iframe>` (`X-Frame-Options` / `CSP frame-ancestors`) nor inspect cross-origin iframe DOMs (Same-Origin Policy).
2. **Desktop Harness sidebar browsers are private**: Empirical review (Dec 2026) confirmed Codex Desktop, Antigravity, Claude Code Desktop (`Claude Preview`), and Cursor do not expose their built-in sidebar browsers for remote takeover or viewport streaming by external web platforms; their universal integration surface is **MCP Servers + Skills + Hooks**.
3. **Many-tool MCP bloat**: Exposing 25–40+ granular browser tools (e.g. literal Playwright SDK wrappers) burns 10K–15K upfront schema tokens and degrades LLM tool-selection accuracy, whereas 2–3 consolidated static tools preserve Prefix Prompt Cache and accuracy.
4. **Live production baseline (`catsco-prod` & `Monday`, measured 2026-12-21)**:
   - `catsco-prod` (8C/15G) runs light (`catscompany_prod-server-1` ~3.3% CPU / 235 MB RAM; ~457 established TCP/WS connections; ~540–920 unique daily IPs), but must never co-host untrusted Chromium instances.
   - `Monday` (8C/15G) has ~14 GB free RAM because hosted **Artifact**s use zero server-side browser memory via `ui-bridge.js`.
   - With Scale-to-Zero lifecycle management (3m idle hibernation, per-instance caps, Artifact traffic offloaded to native `ui-bridge.js`), expected active concurrent third-party browser sessions at current scale are ~3–8 (fitting on a single isolated 4C8G node).

## Decision

Lock down **four minimal, high-leverage architectural seams** now so CatsCo 2.0 can be redesigned cleanly without premature over-specification of browser-pool internals:

1. **Strict Three-Way Decoupling (No Legacy Throwaway Glue)**:
   - `catsco-artifacts` stays 100% host-agnostic and owns only hosted **Artifact**s (`ui-bridge.js` inside direct iframes, zero server Chromium cost).
   - Third-party public websites are owned by a future **standalone, decoupled Browser Pool Service** (never co-hosted on CatsCo's main app server; underlying engine—such as self-hosted `steel-browser`, managed cloud browser API, or custom `chrome-headless-shell + CDP Screencast`—remains swappable behind the service boundary).
   - Do **not** build throwaway third-party live-view streaming glue into legacy `cats-company`; build natively in CatsCo 2.0.
2. **CatsCo 2.0 Multi-Tab `Workspace Pane` Seam**:
   - Design CatsCo 2.0's right-hand `Workspace Pane` as a **multi-tab container** where collapsing the pane does **not** terminate active pages (explicit `×` closes/detaches).
   - Abstract each tab behind a unified descriptor supporting two render sources:
     - `kind: "artifact"` → direct iframe + `artifact.ui-bridge.v1` (shipped Day 1 of CatsCo 2.0 at zero browser cost);
     - `kind: "external_web"` → reserved Live View iframe slot backed by the decoupled Browser Pool Service (pluggable later with zero frontend rewrite).
   - Both render sources share the same minimalist floating operation/takeover capsule UX.
3. **Consolidated Static 3-Tool Harness Contract (Prompt-Cache Safe)**:
   - Keep **3 fixed static tools** across XiaoBa (native) and external Harnesses (via a thin `<1 MB` CatsCo MCP Server plugin—never bundling Chromium inside Harness plugins):
     - `sidebar_ui_snapshot` (future optional `tab_id?`, on-demand `include_screenshot?: boolean` defaulting to `false` for Canvas/visual fallback);
     - `sidebar_ui_act` (future optional `tab_id?`, plus `navigate` / `back` / `reload` actions and automatic handling of `target="_blank"` new tabs);
     - `sidebar_ui_diagnostics` (future optional `tab_id?`).
4. **Per-User Identity & Session Isolation Baseline**:
   - External browser sessions and persistent login Profiles MUST be strictly scoped to the speaking **CatsCo human user ID**—never shared across users even when multiple users converse with a shared Bot.
   - Users must have a one-click control to clear their persistent external browser data; external browser containers must enforce public-only egress (blocking private/loopback/cloud-metadata IP ranges) and require explicit human takeover for login/CAPTCHA/payment gates.

## Considered Options

- **Hooking into Codex / Antigravity / Claude Code Desktop built-in sidebars**: rejected—their sidebar browsers are private host components without external remote-streaming APIs, and CLI/cloud Harnesses have no GUI sidebar.
- **Bundling Chromium into every Harness plugin**: rejected—bloated distribution, duplicated runtime, and breaks multi-user privacy on shared Bots.
- **Building throwaway third-party browser streaming in legacy `cats-company`**: rejected—high frontend churn on a single-page legacy UI slated for retirement in CatsCo 2.0.
- **Exposing 25–40+ granular Playwright MCP tools**: rejected—severe upfront schema token tax, Prompt Cache risk, and documented LLM tool-selection degradation.

## Consequences

- CatsCo 2.0 can proceed immediately with a clean `Workspace Pane` abstraction and zero dependency on external browser-pool implementation.
- Hosted **Artifact**s remain the zero-cost, 60fps default path; third-party public web control plugs in cleanly when prioritized.
- Implementation details of the Browser Pool Service (`steel-browser` vs. custom CDP engine, exact container RAM/timeout tuning, billing quotas, enterprise-intranet local Connector extension) are intentionally deferred until the Browser Pool milestone is scheduled.
