(() => {
  "use strict";

  const STORAGE_TOKEN_KEY = "catsco_ui_token";

  const state = {
    devContext: null,
    token: localStorage.getItem(STORAGE_TOKEN_KEY) || "",
    activeTab: "artifacts",
    filterMine: false,
    artifacts: [],
    selectedArtifactId: "",
    releases: [],
    logs: null,
    artifactGrants: [],
    allGrants: [],
    inbox: { sessions: [], messages: [] },
  };

  const els = {
    devBadge: document.getElementById("dev-badge"),
    devAccountControl: document.getElementById("dev-account-control"),
    accountSelect: document.getElementById("account-select"),
    manualTokenControl: document.getElementById("manual-token-control"),
    tokenInput: document.getElementById("token-input"),
    tokenApplyBtn: document.getElementById("token-apply-btn"),
    refreshAllBtn: document.getElementById("refresh-all-btn"),
    visitorSummary: document.getElementById("visitor-summary"),
    toast: document.getElementById("toast"),
    tabs: Array.from(document.querySelectorAll(".tab")),
    tabInboxBtn: document.getElementById("tab-inbox-btn"),
    inboxCount: document.getElementById("inbox-count"),
    viewArtifacts: document.getElementById("view-artifacts"),
    viewGrants: document.getElementById("view-grants"),
    viewInbox: document.getElementById("view-inbox"),
    filterAllBtn: document.getElementById("filter-all-btn"),
    filterMineBtn: document.getElementById("filter-mine-btn"),
    createForm: document.getElementById("create-artifact-form"),
    artifactList: document.getElementById("artifact-list"),
    artifactDetail: document.getElementById("artifact-detail"),
    refreshGrantsBtn: document.getElementById("refresh-grants-btn"),
    allGrantsContainer: document.getElementById("all-grants-container"),
    inboxFilterMe: document.getElementById("inbox-filter-me"),
    refreshInboxBtn: document.getElementById("refresh-inbox-btn"),
    clearInboxBtn: document.getElementById("clear-inbox-btn"),
    inboxSessionsCount: document.getElementById("inbox-sessions-count"),
    inboxMessagesCount: document.getElementById("inbox-messages-count"),
    inboxSessionsList: document.getElementById("inbox-sessions-list"),
    inboxMessagesList: document.getElementById("inbox-messages-list"),
  };

  let toastTimer = null;

  function showToast(msg, kind = "ok") {
    if (toastTimer) clearTimeout(toastTimer);
    els.toast.textContent = msg;
    els.toast.className = `toast ${kind}`;
    toastTimer = setTimeout(() => {
      els.toast.className = "toast hidden";
    }, 4500);
  }

  function escapeHtml(val) {
    return String(val ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function formatTime(iso) {
    if (!iso) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString();
  }

  function currentDevAccount() {
    if (!state.devContext || !Array.isArray(state.devContext.accounts)) return null;
    return state.devContext.accounts.find((a) => a.token === state.token) || null;
  }

  function setToken(newToken, syncCookie) {
    state.token = (newToken || "").trim();
    if (state.token) {
      localStorage.setItem(STORAGE_TOKEN_KEY, state.token);
    } else {
      localStorage.removeItem(STORAGE_TOKEN_KEY);
    }
    els.tokenInput.value = state.token;
    if (syncCookie && state.devContext && state.devContext.auth_dev_mode) {
      if (state.token) {
        document.cookie = `catsco_session=${encodeURIComponent(state.token)}; Path=/; SameSite=Lax`;
      } else {
        document.cookie = "catsco_session=; Path=/; Max-Age=0; SameSite=Lax";
      }
    }
    renderVisitorSummary();
  }

  function renderVisitorSummary() {
    const acct = currentDevAccount();
    if (acct) {
      const friendHint = acct.friends && acct.friends.length ? ` · friends: ${acct.friends.join(", ")}` : "";
      els.visitorSummary.textContent = `Visitor: ${acct.display_name} (${acct.user_id})${friendHint}`;
    } else if (state.token) {
      els.visitorSummary.textContent = "Visitor: Bearer token active";
    } else {
      els.visitorSummary.textContent = "Visitor: Anonymous";
    }
  }

  async function api(method, path, body) {
    const headers = { Accept: "application/json" };
    if (state.token) {
      headers.Authorization = `Bearer ${state.token}`;
    }
    const init = { method, headers };
    if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(body);
    }
    const resp = await fetch(path, init);
    if (resp.status === 204) {
      return null;
    }
    const text = await resp.text();
    let payload = null;
    if (text) {
      try {
        payload = JSON.parse(text);
      } catch {
        payload = { error: text };
      }
    }
    if (!resp.ok) {
      const msg = (payload && (payload.error || payload.message)) || `HTTP ${resp.status}`;
      const code = payload && payload.code ? ` (${payload.code})` : "";
      const err = new Error(`${msg}${code}`);
      err.status = resp.status;
      err.payload = payload;
      throw err;
    }
    return payload;
  }

  async function loadDevContext() {
    try {
      const resp = await fetch("/v1/dev/context", { headers: { Accept: "application/json" } });
      if (!resp.ok) {
        state.devContext = null;
        return;
      }
      const data = await resp.json();
      if (!data || !data.dev_mode) {
        state.devContext = null;
        return;
      }
      state.devContext = data;
      els.devBadge.classList.remove("hidden");

      if (data.auth_dev_mode && Array.isArray(data.accounts) && data.accounts.length > 0) {
        els.devAccountControl.classList.remove("hidden");
        els.accountSelect.innerHTML = "";

        const anonOpt = document.createElement("option");
        anonOpt.value = "";
        anonOpt.textContent = "Anonymous (no token)";
        els.accountSelect.appendChild(anonOpt);

        for (const acct of data.accounts) {
          const opt = document.createElement("option");
          opt.value = acct.token;
          opt.textContent = `${acct.display_name} (${acct.user_id})`;
          els.accountSelect.appendChild(opt);
        }

        if (!state.token) {
          setToken(data.accounts[0].token, true);
        } else {
          setToken(state.token, true);
        }
        els.accountSelect.value = state.token;
      }

      if (data.inbox_enabled) {
        els.tabInboxBtn.classList.remove("hidden");
      }
    } catch {
      state.devContext = null;
    }
  }

  async function loadArtifacts() {
    const query = state.filterMine ? "?mine=true" : "";
    try {
      const res = await api("GET", `/v1/apps${query}`);
      state.artifacts = (res && res.artifacts) || [];
    } catch (err) {
      state.artifacts = [];
      if (state.filterMine && err.status === 401) {
        showToast("Sign in or select a dev account to filter by Mine.", "error");
      } else {
        showToast(`Failed to load Artifacts: ${err.message}`, "error");
      }
    }

    if (state.selectedArtifactId && !state.artifacts.some((a) => a.id === state.selectedArtifactId)) {
      state.selectedArtifactId = "";
    }
    if (!state.selectedArtifactId && state.artifacts.length > 0) {
      state.selectedArtifactId = state.artifacts[0].id;
    }

    renderArtifactList();
    if (state.selectedArtifactId) {
      await loadSelectedArtifactDetails();
    } else {
      renderEmptyDetail();
    }
  }

  function renderArtifactList() {
    if (state.artifacts.length === 0) {
      els.artifactList.innerHTML = `<div class="empty-state"><p class="empty-title">No Artifacts</p><p class="empty-desc">Create an Artifact above or switch accounts to inspect visible Artifacts.</p></div>`;
      return;
    }

    els.artifactList.innerHTML = state.artifacts
      .map((art) => {
        const selected = art.id === state.selectedArtifactId ? "selected" : "";
        const modeBadge = art.mode ? `<span class="badge">${escapeHtml(art.mode)}</span>` : "";
        const aoBadge = art.always_on ? `<span class="badge badge-ok">always-on</span>` : "";
        return `
          <button type="button" class="artifact-item ${selected}" data-artifact-id="${escapeHtml(art.id)}">
            <div class="artifact-item-top">
              <span class="artifact-item-title">${escapeHtml(art.title || art.slug)}</span>
              <span class="badge">${escapeHtml(art.visibility)}</span>
            </div>
            <div class="artifact-item-meta">
              <span class="mono">${escapeHtml(art.slug)}</span>
              ${modeBadge}
              ${aoBadge}
            </div>
          </button>
        `;
      })
      .join("");

    els.artifactList.querySelectorAll(".artifact-item").forEach((btn) => {
      btn.addEventListener("click", async () => {
        state.selectedArtifactId = btn.dataset.artifactId;
        renderArtifactList();
        await loadSelectedArtifactDetails();
      });
    });
  }

  function renderEmptyDetail() {
    els.artifactDetail.innerHTML = `
      <div class="empty-state">
        <p class="empty-title">Select an Artifact</p>
        <p class="empty-desc">Choose an Artifact from the list or create a new one to configure visibility, Always-On, Releases, logs, and Session Grants.</p>
      </div>
    `;
  }

  async function loadSelectedArtifactDetails(logReleaseId = "") {
    const art = state.artifacts.find((a) => a.id === state.selectedArtifactId);
    if (!art) {
      renderEmptyDetail();
      return;
    }

    state.releases = [];
    state.logs = null;
    state.artifactGrants = [];

    let isOwner = false;
    const acct = currentDevAccount();
    if (acct) {
      isOwner = acct.user_id === art.owner_id;
    }

    const reqs = [];
    if (state.token) {
      reqs.push(
        api("GET", `/v1/apps/${encodeURIComponent(art.id)}/releases`)
          .then((res) => {
            state.releases = (res && res.releases) || [];
            isOwner = true;
          })
          .catch(() => {
            state.releases = [];
          })
      );

      const logQuery = logReleaseId ? `?release_id=${encodeURIComponent(logReleaseId)}` : "";
      reqs.push(
        api("GET", `/v1/apps/${encodeURIComponent(art.id)}/logs${logQuery}`)
          .then((res) => {
            state.logs = res;
            isOwner = true;
          })
          .catch(() => {
            state.logs = null;
          })
      );

      reqs.push(
        api("GET", `/v1/apps/${encodeURIComponent(art.id)}/grants`)
          .then((res) => {
            state.artifactGrants = (res && res.grants) || [];
          })
          .catch(() => {
            state.artifactGrants = [];
          })
      );
    }

    await Promise.all(reqs);
    renderArtifactDetail(art, isOwner);
  }

  function statusBadgeClass(status) {
    if (status === "live" || status === "active" || status === "running") return "badge-ok";
    if (status === "paused" || status === "sleeping" || status === "building") return "badge-warn";
    if (status === "failed" || status === "unhealthy") return "badge-err";
    return "";
  }

  function renderGrantCard(grant, showArtifactId) {
    const isPaused = grant.status === "paused";
    const toggleLabel = isPaused ? "Resume" : "Pause";
    const nextStatus = isPaused ? "active" : "paused";
    const artLabel = showArtifactId ? `<span class="mono">${escapeHtml(grant.artifact_id)}</span> · ` : "";

    return `
      <div class="grant-card" data-grant-id="${escapeHtml(grant.id)}" data-artifact-id="${escapeHtml(grant.artifact_id)}">
        <div class="grant-top">
          <div>
            <strong>${escapeHtml(grant.harness_label || "Agent Destination")}</strong>
            <span class="badge ${statusBadgeClass(grant.status)}">${escapeHtml(grant.status)}</span>
            <div class="muted mono">${artLabel}${escapeHtml(grant.id)} · session: ${escapeHtml(grant.target_session_id || "(new sessions allowed)")}</div>
          </div>
          <div class="control-group">
            <button type="button" class="btn btn-secondary btn-compact grant-toggle-btn" data-next-status="${nextStatus}">${toggleLabel}</button>
            <button type="button" class="btn btn-danger-outline btn-compact grant-delete-btn">Delete</button>
          </div>
        </div>
        <div class="grant-quotas">
          <div class="field">
            <label>Burst / min</label>
            <input type="number" min="1" class="input input-num grant-burst" value="${escapeHtml(grant.burst_limit)}">
          </div>
          <div class="field">
            <label>Hourly</label>
            <input type="number" min="1" class="input input-num grant-hourly" value="${escapeHtml(grant.hourly_limit)}">
          </div>
          <div class="field">
            <label>Daily</label>
            <input type="number" min="1" class="input input-num grant-daily" value="${escapeHtml(grant.daily_limit)}">
          </div>
          <button type="button" class="btn btn-secondary btn-compact grant-save-quotas-btn">Save Quotas</button>
        </div>
      </div>
    `;
  }

  function bindGrantCardActions(container, onReload) {
    container.querySelectorAll(".grant-card").forEach((card) => {
      const grantId = card.dataset.grantId;

      card.querySelector(".grant-toggle-btn").addEventListener("click", async (e) => {
        const nextStatus = e.currentTarget.dataset.nextStatus;
        try {
          await api("PATCH", `/v1/grants/${encodeURIComponent(grantId)}`, { status: nextStatus });
          showToast(`Session Grant ${nextStatus === "paused" ? "paused" : "resumed"}.`);
          await onReload();
        } catch (err) {
          showToast(`Failed to update Session Grant: ${err.message}`, "error");
        }
      });

      card.querySelector(".grant-save-quotas-btn").addEventListener("click", async () => {
        const burst = parseInt(card.querySelector(".grant-burst").value, 10);
        const hourly = parseInt(card.querySelector(".grant-hourly").value, 10);
        const daily = parseInt(card.querySelector(".grant-daily").value, 10);
        try {
          await api("PATCH", `/v1/grants/${encodeURIComponent(grantId)}`, {
            burst_limit: burst,
            hourly_limit: hourly,
            daily_limit: daily,
          });
          showToast("Session Grant quotas updated.");
          await onReload();
        } catch (err) {
          showToast(`Failed to update quotas: ${err.message}`, "error");
        }
      });

      card.querySelector(".grant-delete-btn").addEventListener("click", async () => {
        try {
          await api("DELETE", `/v1/grants/${encodeURIComponent(grantId)}`);
          showToast("Session Grant deleted.");
          await onReload();
        } catch (err) {
          showToast(`Failed to delete Session Grant: ${err.message}`, "error");
        }
      });
    });
  }

  function renderArtifactDetail(art, isOwner) {
    const releasesRows = state.releases
      .map((rel) => {
        const canRollback = isOwner && rel.id !== art.live_release_id && (rel.status === "superseded" || rel.status === "live");
        return `
          <tr>
            <td class="mono">v${escapeHtml(rel.version)}</td>
            <td class="mono">${escapeHtml(rel.id)}</td>
            <td><span class="badge">${escapeHtml(rel.mode)}</span></td>
            <td><span class="badge ${statusBadgeClass(rel.status)}">${escapeHtml(rel.status)}</span></td>
            <td>${escapeHtml(formatTime(rel.created_at))}</td>
            <td>
              <div class="control-group">
                <button type="button" class="btn btn-secondary btn-compact rel-logs-btn" data-release-id="${escapeHtml(rel.id)}">Logs</button>
                ${canRollback ? `<button type="button" class="btn btn-primary btn-compact rel-rollback-btn" data-release-id="${escapeHtml(rel.id)}">Rollback</button>` : ""}
              </div>
            </td>
          </tr>
        `;
      })
      .join("");

    const logsText = (() => {
      if (!state.logs) return "No logs available yet (deploy a Release or sign in as the Artifact owner).";
      const parts = [];
      if (state.logs.release_id) {
        parts.push(`Release: ${state.logs.release_id} (status=${state.logs.release_status || "-"}, runtime=${state.logs.runtime_status || "-"})`);
      }
      if (state.logs.error_message) {
        parts.push(`Error: ${state.logs.error_message}`);
      }
      if (state.logs.build_log) {
        parts.push("--- Build / Startup Log ---\n" + state.logs.build_log);
      }
      if (state.logs.runtime_log) {
        parts.push("--- Runtime Log ---\n" + state.logs.runtime_log);
      }
      return parts.length > 0 ? parts.join("\n\n") : "No log output recorded for this Release.";
    })();

    const defaultDevGrantToken = state.devContext && state.devContext.dev_mode
      ? `dev-grant-${art.slug}-${Date.now().toString(36)}`
      : "";

    const grantListHtml = state.artifactGrants.length > 0
      ? state.artifactGrants.map((g) => renderGrantCard(g, false)).join("")
      : `<p class="muted">No Session Grant configured for this Artifact under the active Visitor.</p>`;

    els.artifactDetail.innerHTML = `
      <div class="card">
        <div class="card-header">
          <div>
            <h3>${escapeHtml(art.title || art.slug)}</h3>
            <p class="muted">${escapeHtml(art.description || "No description")}</p>
          </div>
          <div class="control-group">
            ${art.visibility === "public" && state.token ? `<button id="fork-artifact-btn" type="button" class="btn btn-secondary btn-compact">Fork</button>` : ""}
            ${isOwner ? `<button id="delete-artifact-btn" type="button" class="btn btn-danger-outline btn-compact">Delete</button>` : ""}
          </div>
        </div>

        <div class="meta-grid">
          <div>
            <div class="meta-label">Artifact ID</div>
            <div class="meta-value mono">${escapeHtml(art.id)}</div>
          </div>
          <div>
            <div class="meta-label">Owner</div>
            <div class="meta-value mono">${escapeHtml(art.owner_id)}</div>
          </div>
          <div>
            <div class="meta-label">Mode</div>
            <div class="meta-value">${escapeHtml(art.mode || "undeployed")}</div>
          </div>
          <div>
            <div class="meta-label">Live Release</div>
            <div class="meta-value mono">${escapeHtml(art.live_release_id || "none")}</div>
          </div>
          <div>
            <div class="meta-label">Subdomain URL</div>
            <div class="meta-value mono">${art.url ? `<a href="${escapeHtml(art.url)}" target="_blank" rel="noopener">${escapeHtml(art.url)}</a>` : "-"}</div>
          </div>
        </div>

        ${isOwner ? `
          <details style="margin-top: 12px;">
            <summary class="muted" style="cursor: pointer; font-size: 13px;">Agent / Developer Info</summary>
            <div style="margin-top: 8px; font-size: 13px;" class="mono muted">
              <div>CLI Deploy: artifact-cli deploy ${escapeHtml(art.id)} ./dir</div>
              ${art.git_url ? `<div>Source URL: ${escapeHtml(art.git_url)}</div>` : ""}
            </div>
          </details>
        ` : ""}

        ${isOwner ? `
          <div class="settings-bar">
            <div class="control-group">
              <label for="detail-visibility" class="meta-label">Visibility</label>
              <select id="detail-visibility" class="input input-compact">
                <option value="private" ${art.visibility === "private" ? "selected" : ""}>private</option>
                <option value="friends" ${art.visibility === "friends" ? "selected" : ""}>friends</option>
                <option value="public" ${art.visibility === "public" ? "selected" : ""}>public</option>
              </select>
              <label class="checkbox-inline">
                <input id="detail-always-on" type="checkbox" ${art.always_on ? "checked" : ""}>
                <span>Always-On (disable 15m auto-sleep)</span>
              </label>
            </div>
            <button id="save-settings-btn" type="button" class="btn btn-primary btn-compact">Save Settings</button>
          </div>
        ` : ""}
      </div>

      ${isOwner ? `
        <div class="card">
          <div class="card-header">
            <h3>Releases</h3>
            <span class="badge">${state.releases.length}</span>
          </div>
          ${state.releases.length > 0 ? `
            <table class="table">
              <thead>
                <tr>
                  <th>Release</th>
                  <th>Release ID</th>
                  <th>Mode</th>
                  <th>Status</th>
                  <th>Created</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>${releasesRows}</tbody>
            </table>
          ` : `<p class="muted">No Releases deployed yet. Ask your Agent to publish the first Release.</p>`}
        </div>

        <div class="card">
          <div class="card-header">
            <h3>Logs</h3>
            <button id="refresh-logs-btn" type="button" class="btn btn-secondary btn-compact">Refresh Logs</button>
          </div>
          <pre class="log-box">${escapeHtml(logsText)}</pre>
        </div>
      ` : ""}

      <div class="card">
        <div class="card-header">
          <h3>Session Grant (Current Visitor)</h3>
        </div>
        <div id="artifact-grants-list" class="stack-sm">${grantListHtml}</div>

        ${state.token ? `
          <form id="create-grant-form" class="stack-sm" style="margin-top: 14px; padding-top: 14px; border-top: 1px solid var(--border);">
            <div class="card-title">Authorize / Update Session Grant</div>
            <div class="field-row">
              <div class="field grow">
                <label for="grant-token">Grant Token</label>
                <input id="grant-token" class="input mono" required value="${escapeHtml(defaultDevGrantToken)}" placeholder="Opaque CatsCompany grant_token">
              </div>
              <div class="field grow">
                <label for="grant-harness">Harness Label</label>
                <input id="grant-harness" class="input" value="Local Dev Agent" placeholder="e.g. XiaoBa / Claude Code">
              </div>
              <div class="field grow">
                <label for="grant-session">Target Session ID (optional)</label>
                <input id="grant-session" class="input mono" placeholder="sess_123 or blank">
              </div>
            </div>
            <div class="field-row">
              <div class="field">
                <label for="grant-burst">Burst / min</label>
                <input id="grant-burst" type="number" min="1" class="input input-num" value="5">
              </div>
              <div class="field">
                <label for="grant-hourly">Hourly</label>
                <input id="grant-hourly" type="number" min="1" class="input input-num" value="60">
              </div>
              <div class="field">
                <label for="grant-daily">Daily</label>
                <input id="grant-daily" type="number" min="1" class="input input-num" value="300">
              </div>
              <label class="checkbox-inline" style="margin-bottom: 6px;">
                <input id="grant-allow-create" type="checkbox" checked>
                <span>Allow creating new sessions</span>
              </label>
              <button type="submit" class="btn btn-primary btn-compact align-end">Save Grant</button>
            </div>
          </form>
        ` : `<p class="muted" style="margin-top: 10px;">Sign in or choose a dev account to manage Session Grants.</p>`}
      </div>
    `;

    const saveBtn = document.getElementById("save-settings-btn");
    if (saveBtn) {
      saveBtn.addEventListener("click", async () => {
        const visibility = document.getElementById("detail-visibility").value;
        const alwaysOn = document.getElementById("detail-always-on").checked;
        try {
          await api("PATCH", `/v1/apps/${encodeURIComponent(art.id)}`, {
            visibility,
            always_on: alwaysOn,
          });
          showToast("Artifact settings saved.");
          await loadArtifacts();
        } catch (err) {
          showToast(`Failed to update Artifact: ${err.message}`, "error");
        }
      });
    }

    const forkBtn = document.getElementById("fork-artifact-btn");
    if (forkBtn) {
      forkBtn.addEventListener("click", async () => {
        try {
          const forked = await api("POST", `/v1/apps/${encodeURIComponent(art.id)}/fork`, {});
          showToast(`Forked into ${forked.slug} (${forked.id}).`);
          state.selectedArtifactId = forked.id;
          await loadArtifacts();
        } catch (err) {
          showToast(`Failed to fork Artifact: ${err.message}`, "error");
        }
      });
    }

    const deleteBtn = document.getElementById("delete-artifact-btn");
    if (deleteBtn) {
      deleteBtn.addEventListener("click", async () => {
        try {
          await api("DELETE", `/v1/apps/${encodeURIComponent(art.id)}`);
          showToast(`Deleted Artifact ${art.slug}.`);
          state.selectedArtifactId = "";
          await loadArtifacts();
        } catch (err) {
          showToast(`Failed to delete Artifact: ${err.message}`, "error");
        }
      });
    }

    els.artifactDetail.querySelectorAll(".rel-logs-btn").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await loadSelectedArtifactDetails(btn.dataset.releaseId);
      });
    });

    els.artifactDetail.querySelectorAll(".rel-rollback-btn").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const releaseId = btn.dataset.releaseId;
        try {
          const res = await api("POST", `/v1/apps/${encodeURIComponent(art.id)}/rollback`, {
            release_id: releaseId,
          });
          showToast(`Rolled back ${art.slug} to ${res.release.id} (v${res.release.version}).`);
          await loadArtifacts();
        } catch (err) {
          showToast(`Rollback failed: ${err.message}`, "error");
        }
      });
    });

    const refreshLogsBtn = document.getElementById("refresh-logs-btn");
    if (refreshLogsBtn) {
      refreshLogsBtn.addEventListener("click", () => loadSelectedArtifactDetails());
    }

    const artGrantsList = document.getElementById("artifact-grants-list");
    if (artGrantsList) {
      bindGrantCardActions(artGrantsList, async () => {
        await loadSelectedArtifactDetails();
        await loadAllGrants();
      });
    }

    const createGrantForm = document.getElementById("create-grant-form");
    if (createGrantForm) {
      createGrantForm.addEventListener("submit", async (e) => {
        e.preventDefault();
        try {
          await api("POST", `/v1/apps/${encodeURIComponent(art.id)}/grants`, {
            grant_token: document.getElementById("grant-token").value.trim(),
            harness_label: document.getElementById("grant-harness").value.trim(),
            target_session_id: document.getElementById("grant-session").value.trim(),
            allow_create_session: document.getElementById("grant-allow-create").checked,
            burst_limit: parseInt(document.getElementById("grant-burst").value, 10),
            hourly_limit: parseInt(document.getElementById("grant-hourly").value, 10),
            daily_limit: parseInt(document.getElementById("grant-daily").value, 10),
          });
          showToast("Session Grant saved.");
          await loadSelectedArtifactDetails();
          await loadAllGrants();
        } catch (err) {
          showToast(`Failed to save Session Grant: ${err.message}`, "error");
        }
      });
    }
  }

  async function loadAllGrants() {
    if (!state.token) {
      state.allGrants = [];
      els.allGrantsContainer.innerHTML = `<div class="empty-state"><p class="empty-title">Sign in required</p><p class="empty-desc">Select a dev account or provide a Bearer token to inspect your Session Grants.</p></div>`;
      return;
    }
    try {
      const res = await api("GET", "/v1/grants");
      state.allGrants = (res && res.grants) || [];
    } catch (err) {
      state.allGrants = [];
      showToast(`Failed to load Session Grants: ${err.message}`, "error");
    }

    if (state.allGrants.length === 0) {
      els.allGrantsContainer.innerHTML = `<div class="empty-state"><p class="empty-title">No Session Grants</p><p class="empty-desc">Select an Artifact to authorize a new Session Grant.</p></div>`;
      return;
    }

    els.allGrantsContainer.innerHTML = state.allGrants.map((g) => renderGrantCard(g, true)).join("");
    bindGrantCardActions(els.allGrantsContainer, async () => {
      await loadAllGrants();
      if (state.selectedArtifactId) {
        await loadSelectedArtifactDetails();
      }
    });
  }

  async function loadInbox() {
    if (!state.devContext || !state.devContext.inbox_enabled) return;
    const params = new URLSearchParams();
    if (els.inboxFilterMe.checked) {
      const acct = currentDevAccount();
      if (acct) params.set("user_id", acct.user_id);
    }
    const qs = params.toString() ? `?${params.toString()}` : "";
    try {
      const data = await api("GET", `/v1/dev/inbox${qs}`);
      state.inbox = {
        sessions: (data && data.sessions) || [],
        messages: (data && data.messages) || [],
      };
    } catch (err) {
      showToast(`Failed to load Dev Inbox: ${err.message}`, "error");
      return;
    }

    const total = state.inbox.sessions.length + state.inbox.messages.length;
    els.inboxCount.textContent = String(total);
    els.inboxSessionsCount.textContent = String(state.inbox.sessions.length);
    els.inboxMessagesCount.textContent = String(state.inbox.messages.length);

    if (state.inbox.sessions.length === 0) {
      els.inboxSessionsList.innerHTML = `<p class="muted">No simulated sessions created yet.</p>`;
    } else {
      els.inboxSessionsList.innerHTML = state.inbox.sessions
        .slice()
        .reverse()
        .map(
          (s) => `
          <div class="inbox-entry">
            <div class="inbox-entry-head">
              <span class="mono">${escapeHtml(s.session_id)} · ${escapeHtml(s.user_id)}</span>
              <span>${escapeHtml(formatTime(s.created_at))}</span>
            </div>
            <div><strong>${escapeHtml(s.title || "(untitled session)")}</strong></div>
            <div class="inbox-entry-body">${escapeHtml(s.prompt || "")}</div>
            <div class="muted mono">artifact: ${escapeHtml(s.artifact_id)}</div>
          </div>
        `
        )
        .join("");
    }

    if (state.inbox.messages.length === 0) {
      els.inboxMessagesList.innerHTML = `<p class="muted">No simulated messages injected yet.</p>`;
    } else {
      els.inboxMessagesList.innerHTML = state.inbox.messages
        .slice()
        .reverse()
        .map(
          (m) => `
          <div class="inbox-entry">
            <div class="inbox-entry-head">
              <span class="mono">${escapeHtml(m.user_id)} -> ${escapeHtml(m.session_id || "default")}</span>
              <span>${escapeHtml(formatTime(m.created_at))}</span>
            </div>
            <div class="inbox-entry-body">${escapeHtml(m.message)}</div>
            <div class="muted mono">artifact: ${escapeHtml(m.artifact_id)} · msg: ${escapeHtml(m.message_id)}</div>
          </div>
        `
        )
        .join("");
    }
  }

  function switchTab(tabName) {
    state.activeTab = tabName;
    els.tabs.forEach((btn) => {
      const active = btn.dataset.tab === tabName;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-selected", active ? "true" : "false");
    });
    els.viewArtifacts.classList.toggle("hidden", tabName !== "artifacts");
    els.viewGrants.classList.toggle("hidden", tabName !== "grants");
    els.viewInbox.classList.toggle("hidden", tabName !== "inbox");

    if (tabName === "grants") loadAllGrants();
    if (tabName === "inbox") loadInbox();
  }

  async function refreshAll() {
    await loadArtifacts();
    if (state.activeTab === "grants") await loadAllGrants();
    if (state.devContext && state.devContext.inbox_enabled) await loadInbox();
  }

  function bindEvents() {
    els.tabs.forEach((btn) => {
      btn.addEventListener("click", () => switchTab(btn.dataset.tab));
    });

    els.accountSelect.addEventListener("change", async () => {
      setToken(els.accountSelect.value, true);
      state.selectedArtifactId = "";
      await refreshAll();
    });

    els.tokenApplyBtn.addEventListener("click", async () => {
      setToken(els.tokenInput.value, true);
      if (state.devContext && state.devContext.auth_dev_mode) {
        const match = currentDevAccount();
        els.accountSelect.value = match ? match.token : "";
      }
      state.selectedArtifactId = "";
      await refreshAll();
    });

    els.refreshAllBtn.addEventListener("click", () => refreshAll());

    els.filterAllBtn.addEventListener("click", async () => {
      state.filterMine = false;
      els.filterAllBtn.classList.add("active");
      els.filterMineBtn.classList.remove("active");
      await loadArtifacts();
    });

    els.filterMineBtn.addEventListener("click", async () => {
      state.filterMine = true;
      els.filterMineBtn.classList.add("active");
      els.filterAllBtn.classList.remove("active");
      await loadArtifacts();
    });

    els.createForm.addEventListener("submit", async (e) => {
      e.preventDefault();
      const fd = new FormData(els.createForm);
      try {
        const payload = {
          slug: String(fd.get("slug") || "").trim(),
          title: String(fd.get("title") || "").trim(),
          description: String(fd.get("description") || "").trim(),
          visibility: String(fd.get("visibility") || "private"),
        };
        const template = String(fd.get("template") || "").trim();
        if (template) {
          payload.template = template;
        }
        const created = await api("POST", "/v1/apps", payload);
        els.createForm.reset();
        state.selectedArtifactId = created.id;
        showToast(`Created Artifact ${created.slug} (${created.id}).`);
        await loadArtifacts();
      } catch (err) {
        showToast(`Create failed: ${err.message}`, "error");
      }
    });

    els.refreshGrantsBtn.addEventListener("click", () => loadAllGrants());
    els.refreshInboxBtn.addEventListener("click", () => loadInbox());
    els.inboxFilterMe.addEventListener("change", () => loadInbox());

    els.clearInboxBtn.addEventListener("click", async () => {
      try {
        await api("DELETE", "/v1/dev/inbox");
        showToast("Local dev inbox cleared.");
        await loadInbox();
      } catch (err) {
        showToast(`Failed to clear inbox: ${err.message}`, "error");
      }
    });
  }

  async function init() {
    els.tokenInput.value = state.token;
    bindEvents();
    await loadDevContext();
    renderVisitorSummary();
    await refreshAll();
  }

  init();
})();
