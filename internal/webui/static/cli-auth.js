(() => {
  "use strict";

  const STORAGE_TOKEN_KEY = "catsco_ui_token";
  const STORAGE_LANG_KEY = "catsco_ui_lang";

  const I18N = {
    zh: {
      page_title: "catsco-artifacts — CLI 设备授权",
      cli_auth_subtitle: "CLI 设备授权",
      local_dev: "本地开发模式",
      visitor_account: "Visitor 账号",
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

  function initialLang() {
    const saved = localStorage.getItem(STORAGE_LANG_KEY);
    return saved === "en" || saved === "zh" ? saved : "zh";
  }

  const state = {
    lang: initialLang(),
    token: localStorage.getItem(STORAGE_TOKEN_KEY) || "",
    devContext: null,
    whoami: null,
    approvedResult: null,
  };

  function t(key, ...args) {
    const dict = I18N[state.lang] || I18N.zh;
    const val = dict[key] !== undefined ? dict[key] : I18N.en[key];
    return typeof val === "function" ? val(...args) : val !== undefined ? val : key;
  }

  const els = {
    devBadge: document.getElementById("dev-badge"),
    devAccountControl: document.getElementById("dev-account-control"),
    accountSelect: document.getElementById("account-select"),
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

  function authHeaders() {
    const headers = { Accept: "application/json" };
    if (state.token) {
      headers.Authorization = `Bearer ${state.token}`;
    }
    return headers;
  }

  function setToken(newToken, syncCookie) {
    state.token = (newToken || "").trim();
    if (state.token) {
      localStorage.setItem(STORAGE_TOKEN_KEY, state.token);
    } else {
      localStorage.removeItem(STORAGE_TOKEN_KEY);
    }
    els.manualTokenInput.value = state.token;
    if (syncCookie && state.devContext && state.devContext.auth_dev_mode) {
      if (state.token) {
        document.cookie = `catsco_session=${encodeURIComponent(state.token)}; Path=/; SameSite=Lax`;
      } else {
        document.cookie = "catsco_session=; Path=/; Max-Age=0; SameSite=Lax";
      }
    }
  }

  function applyI18n() {
    document.documentElement.lang = state.lang === "zh" ? "zh-CN" : "en";
    document.title = t("page_title");
    els.langZhBtn.classList.toggle("active", state.lang === "zh");
    els.langEnBtn.classList.toggle("active", state.lang === "en");
    document.querySelectorAll("[data-i18n]").forEach((el) => {
      el.textContent = t(el.dataset.i18n);
    });
    document.querySelectorAll("[data-i18n-placeholder]").forEach((el) => {
      el.setAttribute("placeholder", t(el.dataset.i18nPlaceholder));
    });
    if (els.accountSelect && els.accountSelect.options.length > 0 && els.accountSelect.options[0].value === "") {
      els.accountSelect.options[0].textContent = t("anon_option");
    }
    renderIdentity();
    if (state.approvedResult) {
      const r = state.approvedResult;
      els.approvedMeta.textContent = t("approved_meta", r.label, r.token_prefix, r.user_id);
    }
  }

  function renderIdentity() {
    if (state.whoami && state.whoami.authenticated) {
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
  }

  async function loadDevContext() {
    try {
      const resp = await fetch("/v1/dev/context", { headers: { Accept: "application/json" } });
      if (!resp.ok) return;
      const data = await resp.json();
      if (!data || !data.dev_mode) return;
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
    } catch {
      state.devContext = null;
    }
  }

  async function loadWhoAmI() {
    try {
      const resp = await fetch("/v1/whoami", { headers: authHeaders() });
      if (!resp.ok) {
        state.whoami = null;
      } else {
        state.whoami = await resp.json();
      }
    } catch {
      state.whoami = null;
    }
    renderIdentity();
  }

  function bindEvents() {
    els.langZhBtn.addEventListener("click", () => {
      state.lang = "zh";
      localStorage.setItem(STORAGE_LANG_KEY, "zh");
      applyI18n();
    });
    els.langEnBtn.addEventListener("click", () => {
      state.lang = "en";
      localStorage.setItem(STORAGE_LANG_KEY, "en");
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
        const headers = authHeaders();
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
    await loadDevContext();
    await loadWhoAmI();
    applyI18n();
  }

  init();
})();
