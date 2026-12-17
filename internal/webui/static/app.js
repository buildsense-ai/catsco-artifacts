(() => {
  "use strict";

  const STORAGE_TOKEN_KEY = "catsco_ui_token";
  const STORAGE_LANG_KEY = "catsco_ui_lang";

  const I18N = {
    zh: {
      page_title: "catsco-artifacts — 控制台",
      control_plane: "控制台",
      local_dev: "本地开发模式",
      visitor_account: "Visitor 账号",
      switch_account_title: "切换本地模拟 Visitor 账号",
      token_placeholder: "Bearer token（可选）",
      apply: "应用",
      refresh: "刷新",
      reload: "重新加载",
      tab_artifacts: "Artifacts",
      tab_grants: "Session Grants",
      tab_tokens: "API 密钥",
      tab_inbox: "本地收件箱",
      filter_visible: "全部可见",
      filter_mine: "我的",
      new_artifact: "新建 Artifact",
      slug_label: "Slug（子域名标识）",
      title_label: "标题",
      title_placeholder: "我的笔记",
      desc_label: "简介",
      desc_placeholder: "可选简短说明",
      template_label: "起始模板",
      tpl_blank: "空白（不使用模板）",
      tpl_static: "静态 HTML（免容器）",
      tpl_node: "Node.js（动态容器）",
      tpl_python: "Python 3（动态容器）",
      visibility_label: "可见性",
      vis_private: "private（仅自己）",
      vis_friends: "friends（好友可见）",
      vis_public: "public（社区公开）",
      create_btn: "创建",
      select_artifact_title: "选择一个 Artifact",
      select_artifact_desc: "从左侧列表选择或新建一个 Artifact，即可管理可见性、Always-On 防休眠、Release 回滚、日志与 Session Grant。",
      grants_desc: "当前 Visitor 授予指定 Artifact 的可撤销回调权限。点击暂停会立刻阻断注入，同时保留原有 Session Grant 配置。",
      inbox_title: "本地模拟 Agent 收件箱",
      inbox_desc: "通过 PLATFORM_API_URL 投递到本地模拟 ChatHub 的会话与注入消息。",
      inbox_current_only: "仅看当前账号",
      clear_inbox: "清空收件箱",
      created_sessions: "新建会话",
      injected_messages: "注入消息",
      anon_option: "匿名游客（无登录态）",
      visitor_anon: "当前身份：匿名游客",
      visitor_token: "当前身份：Bearer Token 已生效",
      visitor_user: (name, id, friends) => `当前身份：${name} (${id})${friends ? ` · 好友：${friends}` : ""}`,
      no_artifacts_title: "暂无 Artifact",
      no_artifacts_desc: "在上方新建一个 Artifact，或切换账号查看可见的 Artifact。",
      always_on_badge: "常驻运行",
      no_description: "暂无简介",
      fork_btn: "Fork 复制",
      delete_btn: "删除",
      artifact_id: "Artifact ID",
      owner: "所有者",
      mode: "运行模式",
      mode_undeployed: "未部署",
      live_release: "在线 Release",
      none: "无",
      subdomain_url: "子域名地址",
      open_app: "打开应用",
      open_as_user: (name) => `以 ${name} 身份打开`,
      open_as_anon: "以匿名身份打开",
      dev_info: "Agent / 开发者信息",
      always_on_label: "Always-On（关闭 15 分钟空闲自动休眠）",
      save_settings: "保存设置",
      releases_title: "Release 历史",
      col_release: "Release",
      col_release_id: "Release ID",
      col_mode: "模式",
      col_status: "状态",
      col_created: "创建时间",
      col_actions: "操作",
      logs_btn: "日志",
      rollback_btn: "回滚",
      no_releases: "尚未发布任何 Release，可以让你的 Agent 部署第一个版本。",
      logs_title: "构建与运行日志",
      refresh_logs: "刷新日志",
      no_logs_yet: "暂无日志（请先发布 Release，或切换为 Artifact 所有者账号查看）。",
      no_log_output: "该 Release 暂无日志输出。",
      build_log_hdr: "--- 构建 / 启动日志 ---",
      runtime_log_hdr: "--- 容器运行日志 ---",
      grant_section_title: "Session Grant（当前 Visitor）",
      no_grant_for_art: "当前 Visitor 尚未为该 Artifact 配置 Session Grant。",
      grant_form_title: "授权 / 更新 Session Grant",
      grant_token_label: "Grant Token",
      grant_token_placeholder: "CatsCompany 颁发的 opaque grant_token",
      grant_harness_label: "Harness 标签",
      grant_harness_placeholder: "例如：XiaoBa / Claude Code",
      grant_session_label: "目标会话 ID（可选）",
      grant_session_placeholder: "sess_123 或留空",
      burst_label: "突发上限 / 分钟",
      hourly_label: "每小时上限",
      daily_label: "每日上限",
      allow_create_session: "允许创建新任务会话",
      save_grant: "保存授权",
      sign_in_for_grants: "请先登录或选择一个本地开发账号以管理 Session Grant。",
      agent_destination: "Agent 目标",
      new_sessions_allowed: "（允许新建会话）",
      pause_btn: "暂停",
      resume_btn: "恢复",
      save_quotas: "保存配额",
      sign_in_required_title: "需要登录",
      sign_in_required_desc: "请选择一个本地开发账号或输入 Bearer token 以查看你的 Session Grants。",
      no_grants_title: "暂无 Session Grants",
      no_grants_desc: "选择一个 Artifact 即可创建新的 Session Grant 授权。",
      no_sessions_yet: "尚未收到模拟新建会话请求。",
      no_messages_yet: "尚未收到模拟注入消息。",
      untitled_session: "（无标题会话）",
      toast_mine_auth: "请先登录或选择本地开发账号再筛选“我的”。",
      toast_load_artifacts_err: (m) => `加载 Artifact 列表失败：${m}`,
      toast_grant_paused: "Session Grant 已暂停。",
      toast_grant_resumed: "Session Grant 已恢复。",
      toast_grant_update_err: (m) => `更新 Session Grant 失败：${m}`,
      toast_quotas_saved: "Session Grant 配额已更新。",
      toast_quotas_err: (m) => `更新配额失败：${m}`,
      toast_grant_deleted: "Session Grant 已删除。",
      toast_grant_delete_err: (m) => `删除 Session Grant 失败：${m}`,
      toast_settings_saved: "Artifact 设置已保存。",
      toast_settings_err: (m) => `更新 Artifact 失败：${m}`,
      toast_forked: (slug, id) => `已 Fork 为 ${slug} (${id})。`,
      toast_fork_err: (m) => `Fork 失败：${m}`,
      toast_deleted: (slug) => `已删除 Artifact ${slug}。`,
      toast_delete_err: (m) => `删除失败：${m}`,
      toast_rolled_back: (slug, id, ver) => `已将 ${slug} 回滚到 ${id} (v${ver})。`,
      toast_rollback_err: (m) => `回滚失败：${m}`,
      toast_grant_saved: "Session Grant 已保存。",
      toast_grant_save_err: (m) => `保存 Session Grant 失败：${m}`,
      toast_grants_load_err: (m) => `加载 Session Grants 失败：${m}`,
      toast_inbox_load_err: (m) => `加载本地收件箱失败：${m}`,
      toast_created: (slug, id) => `已创建 Artifact ${slug} (${id})。`,
      toast_create_err: (m) => `创建失败：${m}`,
      toast_inbox_cleared: "本地模拟收件箱已清空。",
      toast_inbox_clear_err: (m) => `清空收件箱失败：${m}`,
      tokens_desc: "为不同设备与 Agent Harness（如 XiaoBa、Claude Code、本地 artifact-cli）签发独立的 Personal API Key。完整密钥仅在创建时展示一次，可随时单独撤销。",
      create_token_title: "生成新 API 密钥",
      token_label_field: "设备 / 用途标签",
      token_label_placeholder: "例如：MacBook Pro / XiaoBa / Claude Code",
      create_token_btn: "生成密钥",
      token_once_title: "请立即复制保存你的新 API 密钥（仅显示这一次）",
      token_once_hint: "服务端仅保存 SHA-256 哈希，关闭后无法再次查看明文。如需在终端免复制登录，也可直接运行 artifact-cli login。",
      copy_btn: "复制密钥",
      dismiss_btn: "关闭",
      revoke_btn: "撤销",
      col_label: "标签",
      col_prefix: "密钥前缀",
      col_last_used: "最近使用",
      never_used: "尚未使用",
      no_tokens_title: "暂无 API 密钥",
      no_tokens_desc: "在上方生成一个 Personal API Key，或在终端运行 artifact-cli login 自动授权设备。",
      sign_in_tokens_desc: "请先登录账号、选择本地开发账号或输入 Bearer token 以管理你的 API 密钥。",
      toast_token_created: (label) => `已生成 API 密钥「${label}」。`,
      toast_token_create_err: (m) => `生成 API 密钥失败：${m}`,
      toast_token_revoked: "API 密钥已撤销，立即失效。",
      toast_token_revoke_err: (m) => `撤销 API 密钥失败：${m}`,
      toast_tokens_load_err: (m) => `加载 API 密钥失败：${m}`,
      toast_token_copied: "已复制到剪贴板。",
    },
    en: {
      page_title: "catsco-artifacts — Control Plane",
      control_plane: "Control Plane",
      local_dev: "Local Dev",
      visitor_account: "Visitor account",
      switch_account_title: "Switch simulated Visitor account",
      token_placeholder: "Bearer token (optional)",
      apply: "Apply",
      refresh: "Refresh",
      reload: "Reload",
      tab_artifacts: "Artifacts",
      tab_grants: "Session Grants",
      tab_tokens: "API Keys",
      tab_inbox: "Dev Inbox",
      filter_visible: "Visible",
      filter_mine: "Mine",
      new_artifact: "New Artifact",
      slug_label: "Slug",
      title_label: "Title",
      title_placeholder: "My Notes",
      desc_label: "Description",
      desc_placeholder: "Optional short summary",
      template_label: "Starter Template",
      tpl_blank: "Blank (no template)",
      tpl_static: "Static HTML",
      tpl_node: "Node.js (dynamic)",
      tpl_python: "Python 3 (dynamic)",
      visibility_label: "Visibility",
      vis_private: "private",
      vis_friends: "friends",
      vis_public: "public",
      create_btn: "Create",
      select_artifact_title: "Select an Artifact",
      select_artifact_desc: "Choose an Artifact from the list or create a new one to configure visibility, Always-On, Releases, logs, and Session Grants.",
      grants_desc: "Revocable permissions granted by the active Visitor to specific Artifacts. Pause freezes injections immediately without losing your Session Grant configuration.",
      inbox_title: "Local Dev Session Inbox",
      inbox_desc: "Simulated CatsCompany ChatHub deliveries received via PLATFORM_API_URL.",
      inbox_current_only: "Current account only",
      clear_inbox: "Clear Inbox",
      created_sessions: "Created Sessions",
      injected_messages: "Injected Messages",
      anon_option: "Anonymous (no token)",
      visitor_anon: "Visitor: Anonymous",
      visitor_token: "Visitor: Bearer token active",
      visitor_user: (name, id, friends) => `Visitor: ${name} (${id})${friends ? ` · friends: ${friends}` : ""}`,
      no_artifacts_title: "No Artifacts",
      no_artifacts_desc: "Create an Artifact above or switch accounts to inspect visible Artifacts.",
      always_on_badge: "always-on",
      no_description: "No description",
      fork_btn: "Fork",
      delete_btn: "Delete",
      artifact_id: "Artifact ID",
      owner: "Owner",
      mode: "Mode",
      mode_undeployed: "undeployed",
      live_release: "Live Release",
      none: "none",
      subdomain_url: "Subdomain URL",
      open_app: "Open",
      open_as_user: (name) => `Open as ${name}`,
      open_as_anon: "Open as Anonymous",
      dev_info: "Agent / Developer Info",
      always_on_label: "Always-On (disable 15m auto-sleep)",
      save_settings: "Save Settings",
      releases_title: "Releases",
      col_release: "Release",
      col_release_id: "Release ID",
      col_mode: "Mode",
      col_status: "Status",
      col_created: "Created",
      col_actions: "Actions",
      logs_btn: "Logs",
      rollback_btn: "Rollback",
      no_releases: "No Releases deployed yet. Ask your Agent to publish the first Release.",
      logs_title: "Logs",
      refresh_logs: "Refresh Logs",
      no_logs_yet: "No logs available yet (deploy a Release or sign in as the Artifact owner).",
      no_log_output: "No log output recorded for this Release.",
      build_log_hdr: "--- Build / Startup Log ---",
      runtime_log_hdr: "--- Runtime Log ---",
      grant_section_title: "Session Grant (Current Visitor)",
      no_grant_for_art: "No Session Grant configured for this Artifact under the active Visitor.",
      grant_form_title: "Authorize / Update Session Grant",
      grant_token_label: "Grant Token",
      grant_token_placeholder: "Opaque CatsCompany grant_token",
      grant_harness_label: "Harness Label",
      grant_harness_placeholder: "e.g. XiaoBa / Claude Code",
      grant_session_label: "Target Session ID (optional)",
      grant_session_placeholder: "sess_123 or blank",
      burst_label: "Burst / min",
      hourly_label: "Hourly",
      daily_label: "Daily",
      allow_create_session: "Allow creating new sessions",
      save_grant: "Save Grant",
      sign_in_for_grants: "Sign in or choose a dev account to manage Session Grants.",
      agent_destination: "Agent Destination",
      new_sessions_allowed: "(new sessions allowed)",
      pause_btn: "Pause",
      resume_btn: "Resume",
      save_quotas: "Save Quotas",
      sign_in_required_title: "Sign in required",
      sign_in_required_desc: "Select a dev account or provide a Bearer token to inspect your Session Grants.",
      no_grants_title: "No Session Grants",
      no_grants_desc: "Select an Artifact to authorize a new Session Grant.",
      no_sessions_yet: "No simulated sessions created yet.",
      no_messages_yet: "No simulated messages injected yet.",
      untitled_session: "(untitled session)",
      toast_mine_auth: "Sign in or select a dev account to filter by Mine.",
      toast_load_artifacts_err: (m) => `Failed to load Artifacts: ${m}`,
      toast_grant_paused: "Session Grant paused.",
      toast_grant_resumed: "Session Grant resumed.",
      toast_grant_update_err: (m) => `Failed to update Session Grant: ${m}`,
      toast_quotas_saved: "Session Grant quotas updated.",
      toast_quotas_err: (m) => `Failed to update quotas: ${m}`,
      toast_grant_deleted: "Session Grant deleted.",
      toast_grant_delete_err: (m) => `Failed to delete Session Grant: ${m}`,
      toast_settings_saved: "Artifact settings saved.",
      toast_settings_err: (m) => `Failed to update Artifact: ${m}`,
      toast_forked: (slug, id) => `Forked into ${slug} (${id}).`,
      toast_fork_err: (m) => `Failed to fork Artifact: ${m}`,
      toast_deleted: (slug) => `Deleted Artifact ${slug}.`,
      toast_delete_err: (m) => `Failed to delete Artifact: ${m}`,
      toast_rolled_back: (slug, id, ver) => `Rolled back ${slug} to ${id} (v${ver}).`,
      toast_rollback_err: (m) => `Rollback failed: ${m}`,
      toast_grant_saved: "Session Grant saved.",
      toast_grant_save_err: (m) => `Failed to save Session Grant: ${m}`,
      toast_grants_load_err: (m) => `Failed to load Session Grants: ${m}`,
      toast_inbox_load_err: (m) => `Failed to load Dev Inbox: ${m}`,
      toast_created: (slug, id) => `Created Artifact ${slug} (${id}).`,
      toast_create_err: (m) => `Create failed: ${m}`,
      toast_inbox_cleared: "Local dev inbox cleared.",
      toast_inbox_clear_err: (m) => `Failed to clear inbox: ${m}`,
      tokens_desc: "Issue independently revocable Personal API Keys for each device or Agent Harness (XiaoBa, Claude Code, local artifact-cli). Plaintext secrets are shown only once on creation.",
      create_token_title: "Create New API Key",
      token_label_field: "Device / Harness Label",
      token_label_placeholder: "e.g. MacBook Pro / XiaoBa / Claude Code",
      create_token_btn: "Create API Key",
      token_once_title: "Copy your new API Key now (shown only once)",
      token_once_hint: "Only a SHA-256 hash is stored on the server. For zero copy-paste CLI setup, run artifact-cli login.",
      copy_btn: "Copy Key",
      dismiss_btn: "Dismiss",
      revoke_btn: "Revoke",
      col_label: "Label",
      col_prefix: "Prefix",
      col_last_used: "Last Used",
      never_used: "Never",
      no_tokens_title: "No API Keys",
      no_tokens_desc: "Create a Personal API Key above or run artifact-cli login to authorize a device.",
      sign_in_tokens_desc: "Sign in, select a dev account, or provide a Bearer token to manage your API Keys.",
      toast_token_created: (label) => `Created API Key "${label}".`,
      toast_token_create_err: (m) => `Failed to create API Key: ${m}`,
      toast_token_revoked: "API Key revoked immediately.",
      toast_token_revoke_err: (m) => `Failed to revoke API Key: ${m}`,
      toast_tokens_load_err: (m) => `Failed to load API Keys: ${m}`,
      toast_token_copied: "Copied API Key to clipboard.",
    },
  };

  function initialLang() {
    const saved = localStorage.getItem(STORAGE_LANG_KEY);
    if (saved === "zh" || saved === "en") return saved;
    return "zh";
  }

  const state = {
    lang: initialLang(),
    devContext: null,
    whoami: null,
    token: localStorage.getItem(STORAGE_TOKEN_KEY) || "",
    activeTab: "artifacts",
    filterMine: false,
    artifacts: [],
    selectedArtifactId: "",
    selectedIsOwner: false,
    releases: [],
    logs: null,
    artifactGrants: [],
    allGrants: [],
    tokens: [],
    inbox: { sessions: [], messages: [] },
  };

  function t(key, ...args) {
    const dict = I18N[state.lang] || I18N.zh;
    const val = dict[key] !== undefined ? dict[key] : I18N.en[key];
    if (typeof val === "function") return val(...args);
    return val !== undefined ? val : key;
  }

  const els = {
    devBadge: document.getElementById("dev-badge"),
    devAccountControl: document.getElementById("dev-account-control"),
    accountSelect: document.getElementById("account-select"),
    manualTokenControl: document.getElementById("manual-token-control"),
    tokenInput: document.getElementById("token-input"),
    tokenApplyBtn: document.getElementById("token-apply-btn"),
    langZhBtn: document.getElementById("lang-zh-btn"),
    langEnBtn: document.getElementById("lang-en-btn"),
    refreshAllBtn: document.getElementById("refresh-all-btn"),
    visitorSummary: document.getElementById("visitor-summary"),
    toast: document.getElementById("toast"),
    tabs: Array.from(document.querySelectorAll(".tab")),
    tabInboxBtn: document.getElementById("tab-inbox-btn"),
    inboxCount: document.getElementById("inbox-count"),
    viewArtifacts: document.getElementById("view-artifacts"),
    viewGrants: document.getElementById("view-grants"),
    viewTokens: document.getElementById("view-tokens"),
    viewInbox: document.getElementById("view-inbox"),
    filterAllBtn: document.getElementById("filter-all-btn"),
    filterMineBtn: document.getElementById("filter-mine-btn"),
    createForm: document.getElementById("create-artifact-form"),
    artifactList: document.getElementById("artifact-list"),
    artifactDetail: document.getElementById("artifact-detail"),
    refreshGrantsBtn: document.getElementById("refresh-grants-btn"),
    allGrantsContainer: document.getElementById("all-grants-container"),
    refreshTokensBtn: document.getElementById("refresh-tokens-btn"),
    createTokenForm: document.getElementById("create-token-form"),
    createTokenLabel: document.getElementById("create-token-label"),
    createdTokenBanner: document.getElementById("created-token-banner"),
    createdTokenValue: document.getElementById("created-token-value"),
    copyTokenBtn: document.getElementById("copy-token-btn"),
    dismissTokenBannerBtn: document.getElementById("dismiss-token-banner-btn"),
    tokensList: document.getElementById("tokens-list"),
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
    return d.toLocaleString(state.lang === "zh" ? "zh-CN" : "en-US");
  }

  function currentDevAccount() {
    if (!state.devContext || !Array.isArray(state.devContext.accounts)) return null;
    return state.devContext.accounts.find((a) => a.token === state.token) || null;
  }

  function buildSubdomainOpenUrl(art) {
    if (!art || !art.url) return "";
    if (state.devContext && state.devContext.auth_dev_mode) {
      const clean = art.url.replace(/\/+$/, "");
      return `${clean}/__catsco_dev_login?token=${encodeURIComponent(state.token || "")}`;
    }
    if (art.id) {
      return `/v1/apps/${encodeURIComponent(art.id)}/open`;
    }
    return art.url;
  }

  function applyStaticI18n() {
    document.documentElement.lang = state.lang === "zh" ? "zh-CN" : "en";
    document.title = t("page_title");
    els.langZhBtn.classList.toggle("active", state.lang === "zh");
    els.langEnBtn.classList.toggle("active", state.lang === "en");

    document.querySelectorAll("[data-i18n]").forEach((el) => {
      const key = el.dataset.i18n;
      if (key === "inbox_desc") {
        el.innerHTML = state.lang === "zh"
          ? '通过 <span class="mono">PLATFORM_API_URL</span> 投递到本地模拟 ChatHub 的会话与注入消息。'
          : 'Simulated CatsCompany ChatHub deliveries received via <span class="mono">PLATFORM_API_URL</span>.';
      } else {
        el.textContent = t(key);
      }
    });
    document.querySelectorAll("[data-i18n-placeholder]").forEach((el) => {
      el.setAttribute("placeholder", t(el.dataset.i18nPlaceholder));
    });
    document.querySelectorAll("[data-i18n-title]").forEach((el) => {
      el.setAttribute("title", t(el.dataset.i18nTitle));
    });

    if (els.accountSelect && els.accountSelect.options.length > 0 && els.accountSelect.options[0].value === "") {
      els.accountSelect.options[0].textContent = t("anon_option");
    }
  }

  function setLang(lang) {
    if (lang !== "zh" && lang !== "en") return;
    state.lang = lang;
    localStorage.setItem(STORAGE_LANG_KEY, lang);
    applyStaticI18n();
    renderVisitorSummary();
    renderArtifactList();
    const art = state.artifacts.find((a) => a.id === state.selectedArtifactId);
    if (art) {
      renderArtifactDetail(art, state.selectedIsOwner);
    } else {
      renderEmptyDetail();
    }
    if (state.activeTab === "grants") renderAllGrants();
    if (state.activeTab === "tokens") renderTokens();
    if (state.devContext && state.devContext.inbox_enabled) renderInbox();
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

  function isSignedIn() {
    return Boolean(state.token || (state.whoami && state.whoami.authenticated));
  }

  function renderVisitorSummary() {
    const acct = currentDevAccount();
    if (acct) {
      const friends = acct.friends && acct.friends.length ? acct.friends.join(", ") : "";
      els.visitorSummary.textContent = t("visitor_user", acct.display_name, acct.user_id, friends);
    } else if (state.whoami && state.whoami.authenticated) {
      els.visitorSummary.textContent = t("visitor_user", state.whoami.display_name || state.whoami.user_id, state.whoami.user_id, "");
    } else if (state.token) {
      els.visitorSummary.textContent = t("visitor_token");
    } else {
      els.visitorSummary.textContent = t("visitor_anon");
    }
  }

  async function loadWhoAmI() {
    try {
      state.whoami = await api("GET", "/v1/whoami");
    } catch {
      state.whoami = null;
    }
    renderVisitorSummary();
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
        anonOpt.textContent = t("anon_option");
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
        showToast(t("toast_mine_auth"), "error");
      } else {
        showToast(t("toast_load_artifacts_err", err.message), "error");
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
      els.artifactList.innerHTML = `<div class="empty-state"><p class="empty-title">${escapeHtml(t("no_artifacts_title"))}</p><p class="empty-desc">${escapeHtml(t("no_artifacts_desc"))}</p></div>`;
      return;
    }

    els.artifactList.innerHTML = state.artifacts
      .map((art) => {
        const selected = art.id === state.selectedArtifactId ? "selected" : "";
        const modeBadge = art.mode ? `<span class="badge">${escapeHtml(art.mode)}</span>` : "";
        const aoBadge = art.always_on ? `<span class="badge badge-ok">${escapeHtml(t("always_on_badge"))}</span>` : "";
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
        <p class="empty-title">${escapeHtml(t("select_artifact_title"))}</p>
        <p class="empty-desc">${escapeHtml(t("select_artifact_desc"))}</p>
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
    } else if (state.whoami && state.whoami.authenticated) {
      isOwner = state.whoami.user_id === art.owner_id;
    }

    const reqs = [];
    if (isSignedIn()) {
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
    state.selectedIsOwner = isOwner;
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
    const toggleLabel = isPaused ? t("resume_btn") : t("pause_btn");
    const nextStatus = isPaused ? "active" : "paused";
    const artLabel = showArtifactId ? `<span class="mono">${escapeHtml(grant.artifact_id)}</span> · ` : "";

    return `
      <div class="grant-card" data-grant-id="${escapeHtml(grant.id)}" data-artifact-id="${escapeHtml(grant.artifact_id)}">
        <div class="grant-top">
          <div>
            <strong>${escapeHtml(grant.harness_label || t("agent_destination"))}</strong>
            <span class="badge ${statusBadgeClass(grant.status)}">${escapeHtml(grant.status)}</span>
            <div class="muted mono">${artLabel}${escapeHtml(grant.id)} · session: ${escapeHtml(grant.target_session_id || t("new_sessions_allowed"))}</div>
          </div>
          <div class="control-group">
            <button type="button" class="btn btn-secondary btn-compact grant-toggle-btn" data-next-status="${nextStatus}">${escapeHtml(toggleLabel)}</button>
            <button type="button" class="btn btn-danger-outline btn-compact grant-delete-btn">${escapeHtml(t("delete_btn"))}</button>
          </div>
        </div>
        <div class="grant-quotas">
          <div class="field">
            <label>${escapeHtml(t("burst_label"))}</label>
            <input type="number" min="1" class="input input-num grant-burst" value="${escapeHtml(grant.burst_limit)}">
          </div>
          <div class="field">
            <label>${escapeHtml(t("hourly_label"))}</label>
            <input type="number" min="1" class="input input-num grant-hourly" value="${escapeHtml(grant.hourly_limit)}">
          </div>
          <div class="field">
            <label>${escapeHtml(t("daily_label"))}</label>
            <input type="number" min="1" class="input input-num grant-daily" value="${escapeHtml(grant.daily_limit)}">
          </div>
          <button type="button" class="btn btn-secondary btn-compact grant-save-quotas-btn">${escapeHtml(t("save_quotas"))}</button>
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
          showToast(nextStatus === "paused" ? t("toast_grant_paused") : t("toast_grant_resumed"));
          await onReload();
        } catch (err) {
          showToast(t("toast_grant_update_err", err.message), "error");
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
          showToast(t("toast_quotas_saved"));
          await onReload();
        } catch (err) {
          showToast(t("toast_quotas_err", err.message), "error");
        }
      });

      card.querySelector(".grant-delete-btn").addEventListener("click", async () => {
        try {
          await api("DELETE", `/v1/grants/${encodeURIComponent(grantId)}`);
          showToast(t("toast_grant_deleted"));
          await onReload();
        } catch (err) {
          showToast(t("toast_grant_delete_err", err.message), "error");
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
                <button type="button" class="btn btn-secondary btn-compact rel-logs-btn" data-release-id="${escapeHtml(rel.id)}">${escapeHtml(t("logs_btn"))}</button>
                ${canRollback ? `<button type="button" class="btn btn-primary btn-compact rel-rollback-btn" data-release-id="${escapeHtml(rel.id)}">${escapeHtml(t("rollback_btn"))}</button>` : ""}
              </div>
            </td>
          </tr>
        `;
      })
      .join("");

    const logsText = (() => {
      if (!state.logs) return t("no_logs_yet");
      const parts = [];
      if (state.logs.release_id) {
        const liveExtra =
          state.logs.live_release_id && state.logs.live_release_id !== state.logs.release_id
            ? `, live=${state.logs.live_release_id} (v${state.logs.live_version || "?"})`
            : "";
        parts.push(`Release: ${state.logs.release_id} (status=${state.logs.release_status || "-"}, runtime=${state.logs.runtime_status || "-"}${liveExtra})`);
      }
      if (state.logs.error_message) {
        parts.push(`Error: ${state.logs.error_message}`);
      }
      if (state.logs.build_log) {
        parts.push(`${t("build_log_hdr")}\n${state.logs.build_log}`);
      }
      if (state.logs.runtime_log) {
        parts.push(`${t("runtime_log_hdr")}\n${state.logs.runtime_log}`);
      }
      return parts.length > 0 ? parts.join("\n\n") : t("no_log_output");
    })();

    const defaultDevGrantToken = state.devContext && state.devContext.dev_mode
      ? `dev-grant-${art.slug}-${Date.now().toString(36)}`
      : "";

    const grantListHtml = state.artifactGrants.length > 0
      ? state.artifactGrants.map((g) => renderGrantCard(g, false)).join("")
      : `<p class="muted">${escapeHtml(t("no_grant_for_art"))}</p>`;

    const acct = currentDevAccount();
    const openUrl = buildSubdomainOpenUrl(art);
    const openBtnLabel =
      state.devContext && state.devContext.auth_dev_mode
        ? (acct ? t("open_as_user", acct.display_name) : t("open_as_anon"))
        : t("open_app");

    els.artifactDetail.innerHTML = `
      <div class="card">
        <div class="card-header">
          <div>
            <h3>${escapeHtml(art.title || art.slug)}</h3>
            <p class="muted">${escapeHtml(art.description || t("no_description"))}</p>
          </div>
          <div class="control-group">
            ${art.visibility === "public" && isSignedIn() ? `<button id="fork-artifact-btn" type="button" class="btn btn-secondary btn-compact">${escapeHtml(t("fork_btn"))}</button>` : ""}
            ${isOwner ? `<button id="delete-artifact-btn" type="button" class="btn btn-danger-outline btn-compact">${escapeHtml(t("delete_btn"))}</button>` : ""}
          </div>
        </div>

        <div class="meta-grid">
          <div>
            <div class="meta-label">${escapeHtml(t("artifact_id"))}</div>
            <div class="meta-value mono">${escapeHtml(art.id)}</div>
          </div>
          <div>
            <div class="meta-label">${escapeHtml(t("owner"))}</div>
            <div class="meta-value mono">${escapeHtml(art.owner_id)}</div>
          </div>
          <div>
            <div class="meta-label">${escapeHtml(t("mode"))}</div>
            <div class="meta-value">${escapeHtml(art.mode || t("mode_undeployed"))}</div>
          </div>
          <div>
            <div class="meta-label">${escapeHtml(t("live_release"))}</div>
            <div class="meta-value mono">${escapeHtml(art.live_release_id || t("none"))}</div>
          </div>
          <div class="meta-item-full">
            <div class="meta-label">${escapeHtml(t("subdomain_url"))}</div>
            <div class="meta-value mono meta-url-row">
              ${art.url ? `<a class="meta-url-link" href="${escapeHtml(openUrl)}" target="_blank" rel="noopener">${escapeHtml(art.url)}</a>` : "-"}
              ${art.url ? `<a class="btn btn-secondary btn-compact" href="${escapeHtml(openUrl)}" target="_blank" rel="noopener">${escapeHtml(openBtnLabel)}</a>` : ""}
            </div>
          </div>
        </div>

        ${isOwner ? `
          <details style="margin-top: 12px;">
            <summary class="muted" style="cursor: pointer; font-size: 13px;">${escapeHtml(t("dev_info"))}</summary>
            <div style="margin-top: 8px; font-size: 13px;" class="mono muted">
              <div>CLI Deploy: artifact-cli deploy ${escapeHtml(art.id)} ./dir</div>
              ${art.git_url ? `<div>Source URL: ${escapeHtml(art.git_url)}</div>` : ""}
            </div>
          </details>
        ` : ""}

        ${isOwner ? `
          <div class="settings-bar">
            <div class="control-group">
              <label for="detail-visibility" class="meta-label">${escapeHtml(t("visibility_label"))}</label>
              <select id="detail-visibility" class="input input-compact">
                <option value="private" ${art.visibility === "private" ? "selected" : ""}>${escapeHtml(t("vis_private"))}</option>
                <option value="friends" ${art.visibility === "friends" ? "selected" : ""}>${escapeHtml(t("vis_friends"))}</option>
                <option value="public" ${art.visibility === "public" ? "selected" : ""}>${escapeHtml(t("vis_public"))}</option>
              </select>
              <label class="checkbox-inline">
                <input id="detail-always-on" type="checkbox" ${art.always_on ? "checked" : ""}>
                <span>${escapeHtml(t("always_on_label"))}</span>
              </label>
            </div>
            <button id="save-settings-btn" type="button" class="btn btn-primary btn-compact">${escapeHtml(t("save_settings"))}</button>
          </div>
        ` : ""}
      </div>

      ${isOwner ? `
        <div class="card">
          <div class="card-header">
            <h3>${escapeHtml(t("releases_title"))}</h3>
            <span class="badge">${state.releases.length}</span>
          </div>
          ${state.releases.length > 0 ? `
            <table class="table">
              <thead>
                <tr>
                  <th>${escapeHtml(t("col_release"))}</th>
                  <th>${escapeHtml(t("col_release_id"))}</th>
                  <th>${escapeHtml(t("col_mode"))}</th>
                  <th>${escapeHtml(t("col_status"))}</th>
                  <th>${escapeHtml(t("col_created"))}</th>
                  <th>${escapeHtml(t("col_actions"))}</th>
                </tr>
              </thead>
              <tbody>${releasesRows}</tbody>
            </table>
          ` : `<p class="muted">${escapeHtml(t("no_releases"))}</p>`}
        </div>

        <div class="card">
          <div class="card-header">
            <h3>${escapeHtml(t("logs_title"))}</h3>
            <button id="refresh-logs-btn" type="button" class="btn btn-secondary btn-compact">${escapeHtml(t("refresh_logs"))}</button>
          </div>
          <pre class="log-box">${escapeHtml(logsText)}</pre>
        </div>
      ` : ""}

      <div class="card">
        <div class="card-header">
          <h3>${escapeHtml(t("grant_section_title"))}</h3>
        </div>
        <div id="artifact-grants-list" class="stack-sm">${grantListHtml}</div>

        ${isSignedIn() ? `
          <form id="create-grant-form" class="stack-sm" style="margin-top: 14px; padding-top: 14px; border-top: 1px solid var(--border);">
            <div class="card-title">${escapeHtml(t("grant_form_title"))}</div>
            <div class="field-row">
              <div class="field grow">
                <label for="grant-token">${escapeHtml(t("grant_token_label"))}</label>
                <input id="grant-token" class="input mono" required value="${escapeHtml(defaultDevGrantToken)}" placeholder="${escapeHtml(t("grant_token_placeholder"))}">
              </div>
              <div class="field grow">
                <label for="grant-harness">${escapeHtml(t("grant_harness_label"))}</label>
                <input id="grant-harness" class="input" value="Local Dev Agent" placeholder="${escapeHtml(t("grant_harness_placeholder"))}">
              </div>
              <div class="field grow">
                <label for="grant-session">${escapeHtml(t("grant_session_label"))}</label>
                <input id="grant-session" class="input mono" placeholder="${escapeHtml(t("grant_session_placeholder"))}">
              </div>
            </div>
            <div class="field-row">
              <div class="field">
                <label for="grant-burst">${escapeHtml(t("burst_label"))}</label>
                <input id="grant-burst" type="number" min="1" class="input input-num" value="5">
              </div>
              <div class="field">
                <label for="grant-hourly">${escapeHtml(t("hourly_label"))}</label>
                <input id="grant-hourly" type="number" min="1" class="input input-num" value="60">
              </div>
              <div class="field">
                <label for="grant-daily">${escapeHtml(t("daily_label"))}</label>
                <input id="grant-daily" type="number" min="1" class="input input-num" value="300">
              </div>
              <label class="checkbox-inline" style="margin-bottom: 6px;">
                <input id="grant-allow-create" type="checkbox" checked>
                <span>${escapeHtml(t("allow_create_session"))}</span>
              </label>
              <button type="submit" class="btn btn-primary btn-compact align-end">${escapeHtml(t("save_grant"))}</button>
            </div>
          </form>
        ` : `<p class="muted" style="margin-top: 10px;">${escapeHtml(t("sign_in_for_grants"))}</p>`}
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
          showToast(t("toast_settings_saved"));
          await loadArtifacts();
        } catch (err) {
          showToast(t("toast_settings_err", err.message), "error");
        }
      });
    }

    const forkBtn = document.getElementById("fork-artifact-btn");
    if (forkBtn) {
      forkBtn.addEventListener("click", async () => {
        try {
          const forked = await api("POST", `/v1/apps/${encodeURIComponent(art.id)}/fork`, {});
          showToast(t("toast_forked", forked.slug, forked.id));
          state.selectedArtifactId = forked.id;
          await loadArtifacts();
        } catch (err) {
          showToast(t("toast_fork_err", err.message), "error");
        }
      });
    }

    const deleteBtn = document.getElementById("delete-artifact-btn");
    if (deleteBtn) {
      deleteBtn.addEventListener("click", async () => {
        try {
          await api("DELETE", `/v1/apps/${encodeURIComponent(art.id)}`);
          showToast(t("toast_deleted", art.slug));
          state.selectedArtifactId = "";
          await loadArtifacts();
        } catch (err) {
          showToast(t("toast_delete_err", err.message), "error");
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
          showToast(t("toast_rolled_back", art.slug, res.release.id, res.release.version));
          await loadArtifacts();
        } catch (err) {
          showToast(t("toast_rollback_err", err.message), "error");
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
          showToast(t("toast_grant_saved"));
          await loadSelectedArtifactDetails();
          await loadAllGrants();
        } catch (err) {
          showToast(t("toast_grant_save_err", err.message), "error");
        }
      });
    }
  }

  function renderAllGrants() {
    if (!isSignedIn()) {
      els.allGrantsContainer.innerHTML = `<div class="empty-state"><p class="empty-title">${escapeHtml(t("sign_in_required_title"))}</p><p class="empty-desc">${escapeHtml(t("sign_in_required_desc"))}</p></div>`;
      return;
    }
    if (state.allGrants.length === 0) {
      els.allGrantsContainer.innerHTML = `<div class="empty-state"><p class="empty-title">${escapeHtml(t("no_grants_title"))}</p><p class="empty-desc">${escapeHtml(t("no_grants_desc"))}</p></div>`;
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

  async function loadAllGrants() {
    if (!isSignedIn()) {
      state.allGrants = [];
      renderAllGrants();
      return;
    }
    try {
      const res = await api("GET", "/v1/grants");
      state.allGrants = (res && res.grants) || [];
    } catch (err) {
      state.allGrants = [];
      showToast(t("toast_grants_load_err", err.message), "error");
    }
    renderAllGrants();
  }

  function renderTokens() {
    if (!isSignedIn()) {
      els.tokensList.innerHTML = `<div class="empty-state"><p class="empty-title">${escapeHtml(t("sign_in_required_title"))}</p><p class="empty-desc">${escapeHtml(t("sign_in_tokens_desc"))}</p></div>`;
      return;
    }
    if (state.tokens.length === 0) {
      els.tokensList.innerHTML = `<div class="empty-state"><p class="empty-title">${escapeHtml(t("no_tokens_title"))}</p><p class="empty-desc">${escapeHtml(t("no_tokens_desc"))}</p></div>`;
      return;
    }

    const rows = state.tokens
      .map(
        (tok) => `
          <tr>
            <td><strong>${escapeHtml(tok.label)}</strong></td>
            <td class="mono">${escapeHtml(tok.token_prefix)}...</td>
            <td>${escapeHtml(formatTime(tok.created_at))}</td>
            <td>${escapeHtml(tok.last_used_at ? formatTime(tok.last_used_at) : t("never_used"))}</td>
            <td>
              <button type="button" class="btn btn-danger-outline btn-compact token-revoke-btn" data-token-id="${escapeHtml(tok.id)}">${escapeHtml(t("revoke_btn"))}</button>
            </td>
          </tr>
        `
      )
      .join("");

    els.tokensList.innerHTML = `
      <div class="card">
        <table class="table">
          <thead>
            <tr>
              <th>${escapeHtml(t("col_label"))}</th>
              <th>${escapeHtml(t("col_prefix"))}</th>
              <th>${escapeHtml(t("col_created"))}</th>
              <th>${escapeHtml(t("col_last_used"))}</th>
              <th>${escapeHtml(t("col_actions"))}</th>
            </tr>
          </thead>
          <tbody>${rows}</tbody>
        </table>
      </div>
    `;

    els.tokensList.querySelectorAll(".token-revoke-btn").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const tokenId = btn.dataset.tokenId;
        try {
          await api("DELETE", `/v1/tokens/${encodeURIComponent(tokenId)}`);
          showToast(t("toast_token_revoked"));
          await loadTokens();
        } catch (err) {
          showToast(t("toast_token_revoke_err", err.message), "error");
        }
      });
    });
  }

  async function loadTokens() {
    if (!isSignedIn()) {
      state.tokens = [];
      renderTokens();
      return;
    }
    try {
      const res = await api("GET", "/v1/tokens");
      state.tokens = (res && res.tokens) || [];
    } catch (err) {
      state.tokens = [];
      showToast(t("toast_tokens_load_err", err.message), "error");
    }
    renderTokens();
  }

  function renderInbox() {
    const total = state.inbox.sessions.length + state.inbox.messages.length;
    els.inboxCount.textContent = String(total);
    els.inboxSessionsCount.textContent = String(state.inbox.sessions.length);
    els.inboxMessagesCount.textContent = String(state.inbox.messages.length);

    if (state.inbox.sessions.length === 0) {
      els.inboxSessionsList.innerHTML = `<p class="muted">${escapeHtml(t("no_sessions_yet"))}</p>`;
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
            <div><strong>${escapeHtml(s.title || t("untitled_session"))}</strong></div>
            <div class="inbox-entry-body">${escapeHtml(s.prompt || "")}</div>
            <div class="muted mono">artifact: ${escapeHtml(s.artifact_id)}</div>
          </div>
        `
        )
        .join("");
    }

    if (state.inbox.messages.length === 0) {
      els.inboxMessagesList.innerHTML = `<p class="muted">${escapeHtml(t("no_messages_yet"))}</p>`;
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
      showToast(t("toast_inbox_load_err", err.message), "error");
      return;
    }
    renderInbox();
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
    els.viewTokens.classList.toggle("hidden", tabName !== "tokens");
    els.viewInbox.classList.toggle("hidden", tabName !== "inbox");

    if (tabName === "grants") loadAllGrants();
    if (tabName === "tokens") loadTokens();
    if (tabName === "inbox") loadInbox();
  }

  async function refreshAll() {
    await loadWhoAmI();
    await loadArtifacts();
    if (state.activeTab === "grants") await loadAllGrants();
    if (state.activeTab === "tokens") await loadTokens();
    if (state.devContext && state.devContext.inbox_enabled) await loadInbox();
  }

  function bindEvents() {
    els.tabs.forEach((btn) => {
      btn.addEventListener("click", () => switchTab(btn.dataset.tab));
    });

    els.langZhBtn.addEventListener("click", () => setLang("zh"));
    els.langEnBtn.addEventListener("click", () => setLang("en"));

    els.accountSelect.addEventListener("change", async () => {
      setToken(els.accountSelect.value, true);
      els.createdTokenValue.textContent = "";
      els.createdTokenBanner.classList.add("hidden");
      state.selectedArtifactId = "";
      await refreshAll();
    });

    els.tokenApplyBtn.addEventListener("click", async () => {
      setToken(els.tokenInput.value, true);
      els.createdTokenValue.textContent = "";
      els.createdTokenBanner.classList.add("hidden");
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
        showToast(t("toast_created", created.slug, created.id));
        await loadArtifacts();
      } catch (err) {
        showToast(t("toast_create_err", err.message), "error");
      }
    });

    els.refreshGrantsBtn.addEventListener("click", () => loadAllGrants());
    els.refreshTokensBtn.addEventListener("click", () => loadTokens());
    els.createTokenForm.addEventListener("submit", async (e) => {
      e.preventDefault();
      const label = els.createTokenLabel.value.trim();
      if (!label) return;
      try {
        const created = await api("POST", "/v1/tokens", { label });
        els.createTokenForm.reset();
        els.createdTokenValue.textContent = created.token;
        els.createdTokenBanner.classList.remove("hidden");
        showToast(t("toast_token_created", created.label));
        await loadTokens();
      } catch (err) {
        showToast(t("toast_token_create_err", err.message), "error");
      }
    });
    els.copyTokenBtn.addEventListener("click", async () => {
      const secret = els.createdTokenValue.textContent.trim();
      if (!secret) return;
      try {
        await navigator.clipboard.writeText(secret);
        showToast(t("toast_token_copied"));
      } catch {
        showToast(secret);
      }
    });
    els.dismissTokenBannerBtn.addEventListener("click", () => {
      els.createdTokenValue.textContent = "";
      els.createdTokenBanner.classList.add("hidden");
    });
    els.refreshInboxBtn.addEventListener("click", () => loadInbox());
    els.inboxFilterMe.addEventListener("change", () => loadInbox());

    els.clearInboxBtn.addEventListener("click", async () => {
      try {
        await api("DELETE", "/v1/dev/inbox");
        showToast(t("toast_inbox_cleared"));
        await loadInbox();
      } catch (err) {
        showToast(t("toast_inbox_clear_err", err.message), "error");
      }
    });
  }

  async function init() {
    els.tokenInput.value = state.token;
    applyStaticI18n();
    bindEvents();
    await loadDevContext();
    applyStaticI18n();
    renderVisitorSummary();
    await refreshAll();
  }

  init();
})();
