(() => {
  "use strict";

  const UI = window.CatscoUI;

  const I18N = {
    zh: {
      page_title: "catsco-artifacts — CLI 设备授权",
      cli_auth_subtitle: "CLI 设备授权",
      local_dev: "本地开发模式",
      visitor_account: "Visitor 账号",
      signin_catscompany: "登录 CatsCompany",
      signin_domain_note: "提示：app.catsco.cc 与 app.catsco.cn 的登录 Cookie 相互隔离。若已在另一域名登录，请切换到对应域名的控制台（artifacts.catsco.cc / artifacts.catsco.cn）或在当前域名登录 CatsCompany。",
      back_to_console: "返回控制台",
      heading: "授权 CLI / Agent 设备",
      subheading: "核对终端显示的验证码后点击批准，系统将为当前登录账号签发一个可独立撤销的 Personal API Key。",
      code_label: "设备验证码",
      label_label: "设备名称（可选）",
      label_placeholder: "例如：MacBook Pro / Claude Code / XiaoBa",
      manual_token_label: "Bearer Token（未检测到浏览器会话时使用）",
      manual_token_placeholder: "粘贴现有 Bearer token 或会话凭据",
      verify_btn: "验证身份",
      approve_btn: "批准授权",
      approving_btn: "正在批准...",
      cancel_btn: "取消",
      approved_title: "已批准授权",
      approved_desc: "终端将自动接收新的 Personal API Key。你现在可以关闭此页面，或前往控制台的“API 密钥”页面随时撤销该密钥。",
      anon_option: "匿名游客（未登录）",
      signed_in_as: (name, id) => `当前登录账号：${name || id} (${id})`,
      not_signed_in: "当前未检测到登录态。请先登录 CatsCompany 账号，或在下方选择开发账号 / 输入 Bearer token。",
      approved_meta: (label, prefix, userId) => `标签：${label} · 前缀：${prefix}... · 账号：${userId}`,
      err_code_required: "请输入终端显示的设备验证码。",
      err_sign_in_required: "请先登录账号后再批准 CLI 设备授权。",
      err_expired: "验证码已过期，请回到终端重新运行 artifact-cli login。",
      err_already_used: "该验证码已被批准或消费，无法重复使用。",
      err_not_found: "未找到该验证码，请核对终端输出是否正确。",
      err_generic: (m) => `批准失败：${m}`,
    },
    en: {
      page_title: "catsco-artifacts — Authorize CLI Device",
      cli_auth_subtitle: "CLI Device Auth",
      local_dev: "Local Dev",
      visitor_account: "Visitor account",
      signin_catscompany: "Sign in via CatsCompany",
      signin_domain_note: "Note: Login cookies are isolated between app.catsco.cc and app.catsco.cn. If you signed in on the other domain, open the matching Control Plane (artifacts.catsco.cc / artifacts.catsco.cn) or sign in on this domain.",
      back_to_console: "Control Plane",
      heading: "Authorize CLI / Agent Device",
      subheading: "Confirm the code shown in your terminal and click Approve to mint an independently revocable Personal API Key for your account.",
      code_label: "Verification Code",
      label_label: "Device Label (optional)",
      label_placeholder: "e.g. MacBook Pro / Claude Code / XiaoBa",
      manual_token_label: "Bearer Token (when no browser session cookie is present)",
      manual_token_placeholder: "Paste an existing Bearer token",
      verify_btn: "Verify",
      approve_btn: "Approve Device",
      approving_btn: "Approving...",
      cancel_btn: "Cancel",
      approved_title: "Device Approved",
      approved_desc: "Your terminal will receive the new Personal API Key automatically. You can close this tab or revoke the key anytime under API Keys in the Control Plane.",
      anon_option: "Anonymous (not signed in)",
      signed_in_as: (name, id) => `Signed in as ${name || id} (${id})`,
      not_signed_in: "You are not signed in yet. Sign in to CatsCompany first, or select a local dev account / provide a Bearer token below.",
      approved_meta: (label, prefix, userId) => `Label: ${label} · Prefix: ${prefix}... · Account: ${userId}`,
      err_code_required: "Please enter the verification code shown in your terminal.",
      err_sign_in_required: "Please sign in before approving a CLI device.",
      err_expired: "This verification code has expired. Run artifact-cli login again.",
      err_already_used: "This verification code has already been approved or consumed.",
      err_not_found: "Verification code not found. Double-check the code shown in your terminal.",
      err_generic: (m) => `Approval failed: ${m}`,
    },
  };

  const state = {
    lang: UI.initialLang(),
    token: UI.loadToken(),
    devContext: null,
    uiConfig: { sign_in_origin: "" },
    whoami: null,
    whoamiLoaded: false,
    approvedResult: null,
  };

  const t = UI.createTranslator(I18N, () => state.lang);

  const els = {
    devBadge: document.getElementById("dev-badge"),
    devAccountControl: document.getElementById("dev-account-control"),
    accountSelect: document.getElementById("account-select"),
    catscompanySignInLink: document.getElementById("catscompany-signin-link"),
    signinNotice: document.getElementById("signin-notice"),
    langZhBtn: document.getElementById("lang-zh-btn"),
    langEnBtn: document.getElementById("lang-en-btn"),
    identityBox: document.getElementById("auth-identity-box"),
    alert: document.getElementById("auth-alert"),
    form: document.getElementById("device-approve-form"),
    codeInput: document.getElementById("device-code-input"),
    labelInput: document.getElementById("device-label-input"),
    manualTokenBox: document.getElementById("manual-token-box"),
    manualTokenInput: document.getElementById("manual-token-input"),
    manualTokenApplyBtn: document.getElementById("manual-token-apply-btn"),
    approveBtn: document.getElementById("approve-btn"),
    successBox: document.getElementById("approve-success"),
    approvedMeta: document.getElementById("approved-meta"),
  };

  function showAlert(msg, kind = "error") {
    if (!msg) {
      els.alert.className = "toast hidden";
      els.alert.textContent = "";
      return;
    }
    els.alert.textContent = msg;
    els.alert.className = `toast ${kind}`;
  }

  function setToken(newToken, syncCookie) {
    state.token = UI.persistToken(newToken, state.devContext, syncCookie);
    els.manualTokenInput.value = state.token;
  }

  function applyI18n() {
    UI.applyI18nDOM(state.lang, t, els);
    renderIdentity();
    if (state.approvedResult) {
      const r = state.approvedResult;
      els.approvedMeta.textContent = t("approved_meta", r.label, r.token_prefix, r.user_id);
    }
  }

  function renderIdentity() {
    const authenticated = Boolean(state.whoami && state.whoami.authenticated);
    if (authenticated) {
      els.identityBox.className = "auth-identity-box auth-identity-ok";
      els.identityBox.textContent = t("signed_in_as", state.whoami.display_name, state.whoami.user_id);
      els.manualTokenBox.classList.add("hidden");
      els.approveBtn.disabled = false;
    } else {
      els.identityBox.className = "auth-identity-box auth-identity-warn";
      els.identityBox.textContent = t("not_signed_in");
      els.manualTokenBox.classList.remove("hidden");
      els.approveBtn.disabled = false;
    }
    UI.applySignInCTA({
      linkEl: els.catscompanySignInLink,
      noticeEl: els.signinNotice,
      authenticated,
      devMode: Boolean(state.devContext && state.devContext.dev_mode),
      whoamiLoaded: state.whoamiLoaded,
      hostname: window.location.hostname,
      configuredOrigin: state.uiConfig && state.uiConfig.sign_in_origin,
    });
  }

  async function loadDevContext() {
    await UI.loadDevContext({
      els,
      getToken: () => state.token,
      setToken,
      t,
      onDevContext: (ctx) => {
        state.devContext = ctx;
      },
    });
  }

  async function loadWhoAmI() {
    try {
      const resp = await fetch("/v1/whoami", { headers: UI.authHeaders(state.token) });
      if (!resp.ok) {
        state.whoami = null;
      } else {
        state.whoami = await resp.json();
      }
    } catch {
      state.whoami = null;
    } finally {
      state.whoamiLoaded = true;
    }
    renderIdentity();
  }

  function bindEvents() {
    els.langZhBtn.addEventListener("click", () => {
      state.lang = "zh";
      UI.saveLang("zh");
      applyI18n();
    });
    els.langEnBtn.addEventListener("click", () => {
      state.lang = "en";
      UI.saveLang("en");
      applyI18n();
    });
    els.accountSelect.addEventListener("change", async () => {
      setToken(els.accountSelect.value, true);
      showAlert("");
      await loadWhoAmI();
    });
    els.manualTokenApplyBtn.addEventListener("click", async () => {
      setToken(els.manualTokenInput.value, true);
      showAlert("");
      await loadWhoAmI();
    });

    els.form.addEventListener("submit", async (e) => {
      e.preventDefault();
      showAlert("");
      const userCode = els.codeInput.value.trim();
      if (!userCode) {
        showAlert(t("err_code_required"));
        return;
      }
      if (!state.whoami || !state.whoami.authenticated) {
        showAlert(t("err_sign_in_required"));
        return;
      }

      els.approveBtn.disabled = true;
      els.approveBtn.textContent = t("approving_btn");
      try {
        const headers = UI.authHeaders(state.token);
        headers["Content-Type"] = "application/json";
        const resp = await fetch("/v1/auth/device/approve", {
          method: "POST",
          headers,
          body: JSON.stringify({
            user_code: userCode,
            label: els.labelInput.value.trim(),
          }),
        });
        const payload = await resp.json().catch(() => ({}));
        if (!resp.ok) {
          if (payload.code === "device_code_expired") {
            showAlert(t("err_expired"));
          } else if (payload.code === "already_used") {
            showAlert(t("err_already_used"));
          } else if (payload.code === "not_found") {
            showAlert(t("err_not_found"));
          } else if (resp.status === 401) {
            showAlert(t("err_sign_in_required"));
          } else {
            showAlert(t("err_generic", payload.error || `HTTP ${resp.status}`));
          }
          els.approveBtn.disabled = false;
          els.approveBtn.textContent = t("approve_btn");
          return;
        }

        state.approvedResult = payload;
        els.form.classList.add("hidden");
        els.successBox.classList.remove("hidden");
        els.approvedMeta.textContent = t("approved_meta", payload.label, payload.token_prefix, payload.user_id);
      } catch (err) {
        showAlert(t("err_generic", err.message));
        els.approveBtn.disabled = false;
        els.approveBtn.textContent = t("approve_btn");
      }
    });
  }

  async function init() {
    const params = new URLSearchParams(window.location.search);
    const code = (params.get("code") || "").trim();
    if (code) {
      els.codeInput.value = code.toUpperCase();
    }
    els.manualTokenInput.value = state.token;
    applyI18n();
    bindEvents();
    const [, uiConfig] = await Promise.all([loadDevContext(), UI.loadUIConfig()]);
    state.uiConfig = uiConfig || { sign_in_origin: "" };
    await loadWhoAmI();
    applyI18n();
  }

  init();
})();
