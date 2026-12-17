(() => {
  "use strict";

  const STORAGE_TOKEN_KEY = "catsco_ui_token";
  const STORAGE_LANG_KEY = "catsco_ui_lang";

  function initialLang() {
    const saved = localStorage.getItem(STORAGE_LANG_KEY);
    return saved === "zh" || saved === "en" ? saved : "zh";
  }

  function saveLang(lang) {
    if (lang !== "zh" && lang !== "en") return;
    localStorage.setItem(STORAGE_LANG_KEY, lang);
  }

  function createTranslator(i18nMap, getLang) {
    return function t(key, ...args) {
      const dict = i18nMap[getLang()] || i18nMap.zh;
      const val = dict[key] !== undefined ? dict[key] : i18nMap.en[key];
      if (typeof val === "function") return val(...args);
      return val !== undefined ? val : key;
    };
  }

  function loadToken() {
    return localStorage.getItem(STORAGE_TOKEN_KEY) || "";
  }

  function persistToken(newToken, devContext, syncCookie) {
    const token = (newToken || "").trim();
    if (token) {
      localStorage.setItem(STORAGE_TOKEN_KEY, token);
    } else {
      localStorage.removeItem(STORAGE_TOKEN_KEY);
    }
    if (syncCookie && devContext && devContext.auth_dev_mode) {
      if (token) {
        document.cookie = `catsco_session=${encodeURIComponent(token)}; Path=/; SameSite=Lax`;
      } else {
        document.cookie = "catsco_session=; Path=/; Max-Age=0; SameSite=Lax";
      }
    }
    return token;
  }

  function authHeaders(token) {
    const headers = { Accept: "application/json" };
    if (token) {
      headers.Authorization = `Bearer ${token}`;
    }
    return headers;
  }

  function applyI18nDOM(lang, t, els, customElementHandler) {
    document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
    document.title = t("page_title");
    if (els.langZhBtn) els.langZhBtn.classList.toggle("active", lang === "zh");
    if (els.langEnBtn) els.langEnBtn.classList.toggle("active", lang === "en");

    document.querySelectorAll("[data-i18n]").forEach((el) => {
      const key = el.dataset.i18n;
      if (customElementHandler && customElementHandler(el, key, lang)) {
        return;
      }
      el.textContent = t(key);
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

  async function loadDevContext(opts) {
    const { els, getToken, setToken, t, onDevContext } = opts;
    try {
      const resp = await fetch("/v1/dev/context", { headers: { Accept: "application/json" } });
      if (!resp.ok) {
        onDevContext(null);
        return null;
      }
      const data = await resp.json();
      if (!data || !data.dev_mode) {
        onDevContext(null);
        return null;
      }
      onDevContext(data);
      if (els.devBadge) els.devBadge.classList.remove("hidden");

      if (data.auth_dev_mode && Array.isArray(data.accounts) && data.accounts.length > 0) {
        if (els.devAccountControl) els.devAccountControl.classList.remove("hidden");
        if (els.accountSelect) {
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

          const current = getToken();
          if (!current) {
            setToken(data.accounts[0].token, true);
          } else {
            setToken(current, true);
          }
          els.accountSelect.value = getToken();
        }
      }
      return data;
    } catch {
      onDevContext(null);
      return null;
    }
  }

  function resolveSignInOrigin(hostname, configuredOrigin) {
    const host = String(hostname || "").trim().toLowerCase().replace(/\.+$/, "");
    if (host === "catsco.cc" || host.endsWith(".catsco.cc")) {
      return "https://app.catsco.cc";
    }
    if (host === "catsco.cn" || host.endsWith(".catsco.cn")) {
      return "https://app.catsco.cn";
    }
    const raw = String(configuredOrigin || "").trim();
    if (raw) {
      try {
        const parsed = new URL(raw);
        if ((parsed.protocol === "http:" || parsed.protocol === "https:") && parsed.host) {
          return parsed.origin;
        }
      } catch {
        // Ignore invalid configured origin and fall back to default.
      }
    }
    return "https://app.catsco.cc";
  }

  function shouldShowSignInCTA(opts) {
    const { authenticated, devMode, whoamiLoaded } = opts || {};
    if (whoamiLoaded === false) {
      return false;
    }
    return Boolean(!authenticated && !devMode);
  }

  function applySignInCTA(opts) {
    const {
      linkEl,
      noticeEl,
      authenticated,
      devMode,
      whoamiLoaded,
      hostname,
      configuredOrigin,
    } = opts || {};
    const show = shouldShowSignInCTA({ authenticated, devMode, whoamiLoaded });
    const origin = resolveSignInOrigin(
      hostname !== undefined ? hostname : (window.location && window.location.hostname) || "",
      configuredOrigin
    );
    if (linkEl) {
      linkEl.href = origin;
      linkEl.classList.toggle("hidden", !show);
    }
    if (noticeEl) {
      noticeEl.classList.toggle("hidden", !show);
    }
    return { show, origin };
  }

  async function loadUIConfig() {
    try {
      const resp = await fetch("/v1/ui/config", { headers: { Accept: "application/json" } });
      if (!resp.ok) {
        return { sign_in_origin: "" };
      }
      const data = await resp.json();
      return {
        sign_in_origin: (data && typeof data.sign_in_origin === "string" && data.sign_in_origin) || "",
      };
    } catch {
      return { sign_in_origin: "" };
    }
  }

  window.CatscoUI = {
    STORAGE_TOKEN_KEY,
    STORAGE_LANG_KEY,
    initialLang,
    saveLang,
    createTranslator,
    loadToken,
    persistToken,
    authHeaders,
    applyI18nDOM,
    loadDevContext,
    resolveSignInOrigin,
    shouldShowSignInCTA,
    applySignInCTA,
    loadUIConfig,
  };
})();
