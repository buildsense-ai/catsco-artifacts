/*
 * Artifact UI Bridge Probe (artifact.ui-bridge.v1)
 *
 * Host-agnostic, zero-dependency in-page probe.
 * Config injection seam for edge gateway:
 *   Option A (recommended): prepend
 *     window.__ARTIFACT_UI_BRIDGE_CONFIG__ = {"allowedOrigins":["https://host.example"]};
 *   Option B: replace the inline DEFAULT_ALLOWED_ORIGINS token marker with a JSON array.
 * If neither is supplied, allowedOrigins defaults to [] and the probe stays dormant.
 */
(function () {
  'use strict';

  var root = typeof globalThis !== 'undefined' ? globalThis : window;
  if (!root || !root.window || !root.document) return;
  if (root.__ARTIFACT_UI_BRIDGE_LOADED__) return;
  root.__ARTIFACT_UI_BRIDGE_LOADED__ = true;

  var PROTOCOL = 'artifact.ui-bridge.v1';
  var DEFAULT_ALLOWED_ORIGINS = /*__ARTIFACT_UI_BRIDGE_ALLOWED_ORIGINS__*/[]/*/__ARTIFACT_UI_BRIDGE_ALLOWED_ORIGINS__*/;
  var OVERLAY_ROOT_ID = '__artifact_ui_bridge_root';
  var OVERLAY_ATTR = 'data-artifact-ui-bridge-overlay';
  var MAX_SNAPSHOT_BYTES = 12288;
  var MAX_SELECT_OPTIONS = 25;
  var INTERACTIVE_ROLES = {
    button: true,
    link: true,
    tab: true,
    menuitem: true,
    option: true,
    checkbox: true,
    radio: true,
    switch: true,
    combobox: true,
    textbox: true,
  };
  var INTERACTIVE_SELECTOR =
    'a[href], button, input, textarea, select, ' +
    '[role="button"], [role="link"], [role="tab"], [role="menuitem"], [role="option"], ' +
    '[role="checkbox"], [role="radio"], [role="switch"], [role="combobox"], [role="textbox"], ' +
    '[contenteditable="true"], [contenteditable=""], [tabindex]';

  var SETTLE_QUIET_MS = 180;
  var SETTLE_MAX_MS = 1200;
  var SMOOTH_GLIDE_MS = 300;
  var FAST_FADE_MS = 150;
  var MAX_DIAGNOSTICS = 20;
  var MAX_DIAG_TEXT = 300;
  var CUSTOM_OPTION_SELECTOR = '[role="option"], .ant-select-item-option, .el-select-dropdown__item';

  var textEncoder = typeof TextEncoder === 'function' ? new TextEncoder() : null;
  var refMap = new Map();
  var diagnosticsBuffer = [];
  var activeOp = null;
  var overlayState = null;
  var overlayFadeTimer = null;
  var lastKnownUrl = '';

  function normalizeAllowedOrigins(raw) {
    if (!Array.isArray(raw)) return [];
    var seen = Object.create(null);
    var out = [];
    for (var i = 0; i < raw.length; i++) {
      var item = raw[i];
      if (typeof item !== 'string') continue;
      var trimmed = item.trim();
      if (!trimmed || trimmed === '*') continue;
      try {
        var parsed = new URL(trimmed);
        if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') continue;
        if (parsed.origin !== trimmed) continue;
        if (!seen[trimmed]) {
          seen[trimmed] = true;
          out.push(trimmed);
        }
      } catch (_err) {
        // Ignore invalid origin entries.
      }
    }
    return out;
  }

  function resolveAllowedOrigins() {
    var cfg = root.__ARTIFACT_UI_BRIDGE_CONFIG__ || (window && window.__ARTIFACT_UI_BRIDGE_CONFIG__);
    if (cfg && Array.isArray(cfg.allowedOrigins)) {
      return normalizeAllowedOrigins(cfg.allowedOrigins);
    }
    return normalizeAllowedOrigins(DEFAULT_ALLOWED_ORIGINS);
  }

  var allowedOrigins = resolveAllowedOrigins();
  var isEmbedded = Boolean(window.parent && window.parent !== window);
  if (!isEmbedded || allowedOrigins.length === 0) return;

  var trustedOrigin = null;
  var sessionNonce = null;
  var motionMode = 'smooth';
  var actorLabel = '';

  function getCurrentUrl() {
    return String((window.location && window.location.href) || '');
  }

  function getCurrentTitle() {
    return String((document && document.title) || '');
  }

  function isValidNonce(val) {
    return typeof val === 'string' && /^[0-9a-fA-F]{32,128}$/.test(val);
  }

  function postToParent(payload, targetOrigin) {
    if (!targetOrigin || targetOrigin === '*') return;
    try {
      window.parent.postMessage(payload, targetOrigin);
    } catch (_err) {
      // Ignore cross-origin postMessage rejection for non-matching parent origin.
    }
  }

  function postSessionMessage(payload) {
    if (!trustedOrigin || !sessionNonce) return;
    payload.protocol = PROTOCOL;
    payload.nonce = sessionNonce;
    postToParent(payload, trustedOrigin);
  }

  function announce() {
    var payload = {
      protocol: PROTOCOL,
      type: 'bridge.announce',
      title: getCurrentTitle(),
      url: getCurrentUrl(),
    };
    for (var i = 0; i < allowedOrigins.length; i++) {
      postToParent(payload, allowedOrigins[i]);
    }
  }

  function utf8ByteLength(str) {
    if (textEncoder) return textEncoder.encode(str).length;
    var bytes = 0;
    for (var i = 0; i < str.length; i++) {
      var c = str.charCodeAt(i);
      if (c < 0x80) bytes += 1;
      else if (c < 0x800) bytes += 2;
      else if (c >= 0xd800 && c <= 0xdbff) {
        bytes += 4;
        i++;
      } else bytes += 3;
    }
    return bytes;
  }

  function normalizeText(str) {
    return String(str == null ? '' : str).replace(/\s+/g, ' ').trim();
  }

  function truncate(str, maxLen) {
    var s = String(str == null ? '' : str);
    if (s.length <= maxLen) return s;
    return s.slice(0, maxLen);
  }

  function storeRef(ref, el) {
    if (typeof WeakRef === 'function') {
      refMap.set(ref, new WeakRef(el));
    } else {
      refMap.set(ref, { deref: function () { return el; } });
    }
  }

  function derefElement(ref) {
    var entry = refMap.get(ref);
    if (!entry) return null;
    var el = entry.deref();
    return el || null;
  }

  function isOverlayNode(el) {
    var cur = el;
    while (cur && cur.nodeType === 1) {
      if (cur.id === OVERLAY_ROOT_ID) return true;
      if (cur.hasAttribute && cur.hasAttribute(OVERLAY_ATTR)) return true;
      cur = cur.parentNode;
    }
    return false;
  }

  function isElementVisible(el) {
    if (!el || el.nodeType !== 1) return false;
    if (el.isConnected === false) return false;
    if (isOverlayNode(el)) return false;
    if (el.tagName === 'INPUT' && String(el.type || '').toLowerCase() === 'hidden') return false;

    var cur = el;
    while (cur && cur.nodeType === 1) {
      if (cur.hidden === true || (cur.hasAttribute && cur.hasAttribute('hidden'))) return false;
      if (typeof window.getComputedStyle === 'function') {
        var cs = window.getComputedStyle(cur);
        if (cs) {
          if (cs.display === 'none') return false;
          if (cs.visibility === 'hidden' || cs.visibility === 'collapse') return false;
          if (parseFloat(cs.opacity) === 0) return false;
        }
      }
      cur = cur.parentNode;
    }

    if (typeof el.getBoundingClientRect === 'function') {
      var rect = el.getBoundingClientRect();
      if (!rect || rect.width <= 0 || rect.height <= 0) return false;
    }
    return true;
  }

  function isInteractiveElement(el) {
    var tag = el.tagName;
    if (tag === 'BUTTON' || tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
    if (tag === 'A' && el.hasAttribute && el.hasAttribute('href')) return true;
    var role = el.getAttribute ? String(el.getAttribute('role') || '').toLowerCase() : '';
    if (role && INTERACTIVE_ROLES[role]) return true;
    var ce = el.getAttribute ? el.getAttribute('contenteditable') : null;
    if (ce === '' || ce === 'true') return true;
    if (tag !== 'HTML' && tag !== 'BODY' && el.hasAttribute && el.hasAttribute('tabindex')) {
      var ti = parseInt(el.getAttribute('tabindex'), 10);
      if (!isNaN(ti) && ti >= 0) return true;
    }
    return false;
  }

  function getAssociatedLabelText(el) {
    if (el.id && document.querySelectorAll) {
      var labels = document.querySelectorAll('label[for]');
      for (var i = 0; i < labels.length; i++) {
        if (labels[i].getAttribute('for') === el.id) {
          var t = normalizeText(labels[i].textContent);
          if (t) return t;
        }
      }
    }
    if (typeof el.closest === 'function') {
      var parentLabel = el.closest('label');
      if (parentLabel) {
        var pt = normalizeText(parentLabel.textContent);
        if (pt) return pt;
      }
    }
    return '';
  }

  function getElementLabel(el) {
    var ariaLabel = el.getAttribute ? normalizeText(el.getAttribute('aria-label')) : '';
    if (ariaLabel) return truncate(ariaLabel, 80);

    var labelledBy = el.getAttribute ? normalizeText(el.getAttribute('aria-labelledby')) : '';
    if (labelledBy && document.getElementById) {
      var ids = labelledBy.split(/\s+/);
      var parts = [];
      for (var i = 0; i < ids.length; i++) {
        var refEl = document.getElementById(ids[i]);
        if (refEl) {
          var txt = normalizeText(refEl.textContent);
          if (txt) parts.push(txt);
        }
      }
      if (parts.length > 0) return truncate(parts.join(' '), 80);
    }

    var assocLabel = getAssociatedLabelText(el);
    if (assocLabel) return truncate(assocLabel, 80);

    var placeholder = el.getAttribute ? normalizeText(el.getAttribute('placeholder')) : '';
    if (placeholder) return truncate(placeholder, 80);

    var titleAttr = el.getAttribute ? normalizeText(el.getAttribute('title')) : '';
    if (titleAttr) return truncate(titleAttr, 80);

    var tag = el.tagName;
    if (tag !== 'INPUT' && tag !== 'TEXTAREA' && tag !== 'SELECT') {
      var inner = normalizeText(el.innerText || el.textContent || '');
      if (inner) return truncate(inner, 80);
    }
    return '';
  }

  function collectUniqueTexts(selector, maxCount, maxLen) {
    var out = [];
    var seen = Object.create(null);
    if (!document.querySelectorAll) return out;
    var nodes = document.querySelectorAll(selector);
    for (var i = 0; i < nodes.length && out.length < maxCount; i++) {
      var node = nodes[i];
      if (!isElementVisible(node)) continue;
      var text = truncate(normalizeText(node.innerText || node.textContent || ''), maxLen);
      if (!text || seen[text]) continue;
      seen[text] = true;
      out.push(text);
    }
    return out;
  }

  function serializeElement(el, ref) {
    var tag = String(el.tagName || '').toLowerCase();
    var item = { ref: ref, tag: tag };

    var role = el.getAttribute ? String(el.getAttribute('role') || '').toLowerCase() : '';
    if (role) item.role = role;

    var inputType = tag === 'input' ? String(el.type || 'text').toLowerCase() : '';
    if (inputType) item.type = inputType;

    var label = getElementLabel(el);
    if (label) item.label = label;

    var isContentEditable =
      el.getAttribute && (el.getAttribute('contenteditable') === 'true' || el.getAttribute('contenteditable') === '');

    if (tag === 'input') {
      if (inputType === 'password') {
        item.value = el.value && String(el.value).length > 0 ? '***' : '';
      } else if (inputType === 'checkbox' || inputType === 'radio') {
        item.checked = Boolean(el.checked);
      } else if (inputType !== 'submit' && inputType !== 'button' && inputType !== 'reset') {
        if (el.value != null && String(el.value) !== '') {
          item.value = truncate(String(el.value), 200);
        }
      }
    } else if (tag === 'textarea') {
      if (el.value != null && String(el.value) !== '') {
        item.value = truncate(String(el.value), 200);
      }
    } else if (tag === 'select') {
      if (el.value != null && String(el.value) !== '') {
        item.value = truncate(String(el.value), 120);
      }
      var opts = el.options || [];
      var serializedOpts = [];
      for (var i = 0; i < opts.length && serializedOpts.length < MAX_SELECT_OPTIONS; i++) {
        var opt = opts[i];
        if (opt.hidden) continue;
        var optObj = {
          value: truncate(String(opt.value != null ? opt.value : ''), 80),
          label: truncate(normalizeText(opt.textContent || opt.label || ''), 80),
        };
        if (opt.value === el.value) optObj.selected = true;
        serializedOpts.push(optObj);
      }
      if (serializedOpts.length > 0) item.options = serializedOpts;
    } else if (isContentEditable) {
      var ceText = normalizeText(el.innerText || el.textContent || '');
      if (ceText) item.value = truncate(ceText, 200);
    }

    if (tag === 'a') {
      var href = el.getAttribute ? String(el.getAttribute('href') || '').trim() : '';
      if (href && href.toLowerCase().indexOf('javascript:') !== 0) {
        item.href = truncate(href, 120);
      }
    }

    var ariaChecked = el.getAttribute ? el.getAttribute('aria-checked') : null;
    if (ariaChecked === 'true' || ariaChecked === 'false') {
      item.checked = ariaChecked === 'true';
    }

    var ariaSelected = el.getAttribute ? el.getAttribute('aria-selected') : null;
    if (ariaSelected === 'true') {
      item.selected = true;
    }

    var isDisabled = Boolean(el.disabled) || (el.getAttribute && el.getAttribute('aria-disabled') === 'true');
    if (isDisabled) item.disabled = true;

    return item;
  }

  function takeSnapshot() {
    refMap.clear();
    var snapshot = {
      url: getCurrentUrl(),
      title: getCurrentTitle(),
      headings: collectUniqueTexts('h1, h2, h3', 10, 100),
      alerts: collectUniqueTexts('[role="alert"], [role="status"], .ant-message, .ant-alert, .el-message, .el-alert', 10, 160),
      elements: [],
      truncated: false,
    };

    var candidates = document.querySelectorAll ? document.querySelectorAll(INTERACTIVE_SELECTOR) : [];
    var seenNodes = new Set();
    var refIdx = 0;

    for (var i = 0; i < candidates.length; i++) {
      var el = candidates[i];
      if (seenNodes.has(el)) continue;
      seenNodes.add(el);
      if (!isInteractiveElement(el)) continue;
      if (!isElementVisible(el)) continue;

      refIdx += 1;
      var ref = 'e' + refIdx;
      var serialized = serializeElement(el, ref);

      snapshot.elements.push(serialized);
      // Reserve headroom for "truncated":true when checking byte budget
      var probeCopy = Object.assign({}, snapshot, { truncated: true });
      if (utf8ByteLength(JSON.stringify(probeCopy)) > MAX_SNAPSHOT_BYTES) {
        snapshot.elements.pop();
        snapshot.truncated = true;
        break;
      }
      storeRef(ref, el);
    }

    // Final safety guarantee in case headings/alerts/url alone approached cap
    while (utf8ByteLength(JSON.stringify(snapshot)) > MAX_SNAPSHOT_BYTES) {
      snapshot.truncated = true;
      if (snapshot.elements.length > 0) {
        var dropped = snapshot.elements.pop();
        refMap.delete(dropped.ref);
      } else if (snapshot.alerts.length > 0) {
        snapshot.alerts.pop();
      } else if (snapshot.headings.length > 0) {
        snapshot.headings.pop();
      } else {
        snapshot.url = truncate(snapshot.url, 256);
        snapshot.title = truncate(snapshot.title, 128);
        break;
      }
    }

    return snapshot;
  }

  function sanitizePathname(rawUrl) {
    if (!rawUrl) return '';
    try {
      var parsed = new URL(String(rawUrl), getCurrentUrl() || 'https://localhost/');
      return truncate(parsed.pathname || '/', 200);
    } catch (_err) {
      return truncate(String(rawUrl).split(/[?#]/)[0], 200);
    }
  }

  function formatDiagValue(val) {
    if (val == null) return '';
    if (typeof val === 'string') return val;
    if (val instanceof Error || (typeof val === 'object' && typeof val.message === 'string')) {
      return String(val.message);
    }
    try {
      return JSON.stringify(val);
    } catch (_err) {
      return String(val);
    }
  }

  function pushDiagnostic(entry) {
    entry.timestamp = Date.now();
    diagnosticsBuffer.push(entry);
    while (diagnosticsBuffer.length > MAX_DIAGNOSTICS) {
      diagnosticsBuffer.shift();
    }
  }

  function isReadableBodyType(contentType) {
    if (!contentType) return true;
    var ct = String(contentType).toLowerCase();
    return (
      ct.indexOf('text/') !== -1 ||
      ct.indexOf('json') !== -1 ||
      ct.indexOf('xml') !== -1 ||
      ct.indexOf('javascript') !== -1
    );
  }

  function installDiagnostics() {
    window.addEventListener('error', function (ev) {
      if (!ev) return;
      var entry = {
        kind: 'error',
        message: truncate(ev.message || formatDiagValue(ev.error) || 'Script error', MAX_DIAG_TEXT),
      };
      if (ev.filename) entry.source = sanitizePathname(ev.filename);
      if (typeof ev.lineno === 'number') entry.line = ev.lineno;
      if (typeof ev.colno === 'number') entry.col = ev.colno;
      pushDiagnostic(entry);
    });

    window.addEventListener('unhandledrejection', function (ev) {
      pushDiagnostic({
        kind: 'unhandledrejection',
        message: truncate(formatDiagValue(ev && ev.reason) || 'Unhandled rejection', MAX_DIAG_TEXT),
      });
    });

    if (window.console && typeof window.console.error === 'function') {
      var origConsoleError = window.console.error;
      window.console.error = function () {
        var parts = [];
        for (var i = 0; i < arguments.length; i++) {
          parts.push(formatDiagValue(arguments[i]));
        }
        pushDiagnostic({
          kind: 'console.error',
          message: truncate(parts.join(' '), MAX_DIAG_TEXT),
        });
        return origConsoleError.apply(window.console, arguments);
      };
    }

    if (typeof window.fetch === 'function') {
      var origFetch = window.fetch;
      window.fetch = function (input, init) {
        var fetchArgs = arguments;
        var rawUrl =
          typeof input === 'string'
            ? input
            : input && typeof input === 'object'
              ? input.url || input.href || ''
              : '';
        var method = String((init && init.method) || (input && input.method) || 'GET').toUpperCase();
        var pathname = sanitizePathname(rawUrl);

        return Promise.resolve()
          .then(function () {
            return origFetch.apply(window, fetchArgs);
          })
          .then(
            function (res) {
              if (res && typeof res.status === 'number' && res.status >= 400) {
                var ct = res.headers && typeof res.headers.get === 'function' ? res.headers.get('content-type') : '';
                if (typeof res.clone === 'function' && isReadableBodyType(ct)) {
                  try {
                    Promise.resolve(res.clone().text()).then(
                      function (txt) {
                        pushDiagnostic({
                          kind: 'fetch',
                          method: method,
                          pathname: pathname,
                          status: res.status,
                          body: truncate(String(txt || ''), MAX_DIAG_TEXT),
                        });
                      },
                      function () {
                        pushDiagnostic({
                          kind: 'fetch',
                          method: method,
                          pathname: pathname,
                          status: res.status,
                          body: '',
                        });
                      }
                    );
                  } catch (_e) {
                    pushDiagnostic({
                      kind: 'fetch',
                      method: method,
                      pathname: pathname,
                      status: res.status,
                      body: '',
                    });
                  }
                } else {
                  pushDiagnostic({
                    kind: 'fetch',
                    method: method,
                    pathname: pathname,
                    status: res.status,
                    body: '',
                  });
                }
              }
              return res;
            },
            function (err) {
              pushDiagnostic({
                kind: 'fetch',
                method: method,
                pathname: pathname,
                status: 0,
                body: truncate(formatDiagValue(err), MAX_DIAG_TEXT),
              });
              throw err;
            }
          );
      };
    }

    if (typeof window.XMLHttpRequest === 'function' && window.XMLHttpRequest.prototype) {
      var xhrMeta = new WeakMap();
      var xhrWired = typeof WeakSet === 'function' ? new WeakSet() : null;
      var origOpen = window.XMLHttpRequest.prototype.open;
      var origSend = window.XMLHttpRequest.prototype.send;
      if (typeof origOpen === 'function' && typeof origSend === 'function') {
        window.XMLHttpRequest.prototype.open = function (method, url) {
          xhrMeta.set(this, {
            method: String(method || 'GET').toUpperCase(),
            pathname: sanitizePathname(url),
            recorded: false,
          });
          return origOpen.apply(this, arguments);
        };
        window.XMLHttpRequest.prototype.send = function () {
          var xhr = this;
          var alreadyWired = xhrWired ? xhrWired.has(xhr) : false;
          if (!alreadyWired && typeof xhr.addEventListener === 'function') {
            if (xhrWired) xhrWired.add(xhr);
            xhr.addEventListener('loadend', function () {
              var meta = xhrMeta.get(xhr);
              if (!meta || meta.recorded) return;
              var status = typeof xhr.status === 'number' ? xhr.status : 0;
              if (status >= 400 || status === 0) {
                meta.recorded = true;
                var bodyText = '';
                try {
                  if (!xhr.responseType || xhr.responseType === 'text') {
                    bodyText = String(xhr.responseText || '');
                  }
                } catch (_e) {
                  bodyText = '';
                }
                pushDiagnostic({
                  kind: 'xhr',
                  method: meta.method,
                  pathname: meta.pathname,
                  status: status,
                  body: truncate(bodyText, MAX_DIAG_TEXT),
                });
              }
            });
          }
          return origSend.apply(this, arguments);
        };
      }
    }
  }

  function getDiagnostics() {
    return {
      entries: diagnosticsBuffer.slice(),
      count: diagnosticsBuffer.length,
    };
  }

  function ensureOverlay() {
    if (overlayState && overlayState.host && overlayState.host.isConnected !== false) {
      return overlayState;
    }
    var container = document.documentElement || document.body;
    if (!container || typeof document.createElement !== 'function') return null;

    var host = document.createElement('div');
    host.id = OVERLAY_ROOT_ID;
    host.setAttribute(OVERLAY_ATTR, 'true');
    host.style.position = 'fixed';
    host.style.top = '0';
    host.style.left = '0';
    host.style.right = '0';
    host.style.bottom = '0';
    host.style.pointerEvents = 'none';
    host.style.zIndex = '2147483647';
    host.style.overflow = 'hidden';

    var shadow = typeof host.attachShadow === 'function' ? host.attachShadow({ mode: 'open' }) : host;

    var styleEl = document.createElement('style');
    styleEl.textContent =
      '.aub-ring{position:fixed;box-sizing:border-box;border:2px solid #2563eb;border-radius:6px;' +
      'background:rgba(37,99,235,0.08);box-shadow:0 0 0 2px rgba(37,99,235,0.2);' +
      'transition:opacity 150ms ease,transform 150ms ease;opacity:0;pointer-events:none;}' +
      '.aub-cursor{position:fixed;top:0;left:0;width:18px;height:18px;margin:-2px 0 0 -2px;' +
      'border-radius:50% 50% 50% 2px;background:#2563eb;border:2px solid #fff;' +
      'box-shadow:0 2px 8px rgba(0,0,0,0.28);transform:translate3d(-40px,-40px,0) rotate(-45deg);' +
      'transition:transform 300ms cubic-bezier(0.22,1,0.36,1),opacity 150ms ease;opacity:0;pointer-events:none;}' +
      '.aub-ripple{position:fixed;width:28px;height:28px;margin:-14px 0 0 -14px;border-radius:50%;' +
      'border:2px solid #2563eb;opacity:0;transform:scale(0.3);' +
      'transition:transform 280ms ease-out,opacity 280ms ease-out;pointer-events:none;}' +
      '.aub-tag{position:fixed;padding:2px 8px;border-radius:999px;background:#1e293b;color:#fff;' +
      'font:500 11px/1.4 -apple-system,BlinkMacSystemFont,sans-serif;white-space:nowrap;' +
      'box-shadow:0 2px 6px rgba(0,0,0,0.2);opacity:0;transition:opacity 150ms ease;pointer-events:none;}';

    var ring = document.createElement('div');
    ring.className = 'aub-ring';
    var cursor = document.createElement('div');
    cursor.className = 'aub-cursor';
    var ripple = document.createElement('div');
    ripple.className = 'aub-ripple';
    var tag = document.createElement('div');
    tag.className = 'aub-tag';

    shadow.appendChild(styleEl);
    shadow.appendChild(ring);
    shadow.appendChild(ripple);
    shadow.appendChild(cursor);
    shadow.appendChild(tag);
    container.appendChild(host);

    overlayState = { host: host, shadow: shadow, ring: ring, cursor: cursor, ripple: ripple, tag: tag };
    return overlayState;
  }

  function hideOverlay() {
    if (overlayFadeTimer) {
      clearTimeout(overlayFadeTimer);
      overlayFadeTimer = null;
    }
    if (!overlayState) return;
    overlayState.ring.style.opacity = '0';
    overlayState.cursor.style.opacity = '0';
    overlayState.ripple.style.opacity = '0';
    overlayState.tag.style.opacity = '0';
  }

  function triggerRipple(cx, cy) {
    var ov = ensureOverlay();
    if (!ov) return;
    ov.ripple.style.left = Math.round(cx) + 'px';
    ov.ripple.style.top = Math.round(cy) + 'px';
    ov.ripple.style.opacity = '0.9';
    ov.ripple.style.transform = 'scale(1.35)';
  }

  function animateVisualTarget(el, statusText, withRipple, op) {
    var ov = ensureOverlay();
    if (!ov) return Promise.resolve();
    if (overlayFadeTimer) {
      clearTimeout(overlayFadeTimer);
      overlayFadeTimer = null;
    }

    var rect = typeof el.getBoundingClientRect === 'function' ? el.getBoundingClientRect() : { left: 0, top: 0, width: 24, height: 24 };
    var cx = rect.left + rect.width / 2;
    var cy = rect.top + rect.height / 2;

    ov.ring.style.left = Math.round(rect.left - 3) + 'px';
    ov.ring.style.top = Math.round(rect.top - 3) + 'px';
    ov.ring.style.width = Math.round(rect.width + 6) + 'px';
    ov.ring.style.height = Math.round(rect.height + 6) + 'px';
    ov.ring.style.opacity = '1';

    if (motionMode === 'fast') {
      ov.cursor.style.opacity = '0';
      ov.tag.style.opacity = '0';
      ov.ripple.style.opacity = '0';
      overlayFadeTimer = setTimeout(function () {
        if (overlayState) overlayState.ring.style.opacity = '0';
        overlayFadeTimer = null;
      }, FAST_FADE_MS);
      return Promise.resolve();
    }

    ov.cursor.style.opacity = '1';
    ov.cursor.style.transform = 'translate3d(' + Math.round(cx) + 'px,' + Math.round(cy) + 'px,0) rotate(-45deg)';
    if (statusText) {
      ov.tag.textContent = statusText;
      ov.tag.style.left = Math.round(Math.max(8, rect.left)) + 'px';
      ov.tag.style.top = Math.round(Math.max(8, rect.top - 26)) + 'px';
      ov.tag.style.opacity = '1';
    } else {
      ov.tag.style.opacity = '0';
    }

    return sleepAbortable(SMOOTH_GLIDE_MS, op).then(function () {
      if (withRipple) triggerRipple(cx, cy);
    });
  }

  function onTrustedUserInput(ev) {
    if (!activeOp || !ev || ev.isTrusted !== true) return;
    abortActive('user_takeover');
    postSessionMessage({
      type: 'bridge.state_changed',
      event: 'user_takeover',
      title: getCurrentTitle(),
      url: getCurrentUrl(),
    });
  }

  function attachTakeoverListeners() {
    window.addEventListener('pointerdown', onTrustedUserInput, { capture: true, passive: true });
    window.addEventListener('keydown', onTrustedUserInput, { capture: true, passive: true });
  }

  function detachTakeoverListeners() {
    window.removeEventListener('pointerdown', onTrustedUserInput, { capture: true });
    window.removeEventListener('keydown', onTrustedUserInput, { capture: true });
  }

  function abortActive(reason) {
    hideOverlay();
    detachTakeoverListeners();
    var op = activeOp;
    if (!op || op.finished) return;
    op.aborted = true;
    op.abortReason = reason || 'user_takeover';
    op.finished = true;
    activeOp = null;
    runCleanups(op);
    var err = makeAbortError(op.abortReason);
    postSessionMessage({
      type: 'bridge.result',
      call_id: op.callId,
      ok: false,
      error: { code: err.code, message: err.message },
    });
  }

  function installNavigationWatcher() {
    lastKnownUrl = getCurrentUrl();
    function notifyIfNavigated() {
      var nextUrl = getCurrentUrl();
      if (nextUrl === lastKnownUrl) return;
      lastKnownUrl = nextUrl;
      postSessionMessage({
        type: 'bridge.state_changed',
        event: 'navigation',
        title: getCurrentTitle(),
        url: nextUrl,
      });
    }

    if (window.history) {
      if (typeof window.history.pushState === 'function') {
        var origPush = window.history.pushState;
        window.history.pushState = function () {
          var ret = origPush.apply(window.history, arguments);
          notifyIfNavigated();
          return ret;
        };
      }
      if (typeof window.history.replaceState === 'function') {
        var origReplace = window.history.replaceState;
        window.history.replaceState = function () {
          var ret = origReplace.apply(window.history, arguments);
          notifyIfNavigated();
          return ret;
        };
      }
    }
    window.addEventListener('popstate', notifyIfNavigated);
    window.addEventListener('hashchange', notifyIfNavigated);
  }

  function makeAbortError(reason) {
    var err = new Error(reason === 'host_cancel' ? 'Aborted by host' : 'Stopped by user takeover');
    err.code = 'aborted';
    return err;
  }

  function makeActionError(code, message, includeSnapshot) {
    var err = new Error(message);
    err.code = code;
    err.includeSnapshot = Boolean(includeSnapshot);
    return err;
  }

  function registerCleanup(op, fn) {
    if (!op) return;
    op.cleanups.push(fn);
  }

  function runCleanups(op) {
    if (!op) return;
    while (op.cleanups.length > 0) {
      var fn = op.cleanups.pop();
      try {
        fn();
      } catch (_err) {
        // Ignore cleanup errors.
      }
    }
  }

  function sleepAbortable(ms, op) {
    if (ms <= 0) {
      return op && op.aborted ? Promise.reject(makeAbortError(op.abortReason)) : Promise.resolve();
    }
    return new Promise(function (resolve, reject) {
      if (op && op.aborted) {
        reject(makeAbortError(op.abortReason));
        return;
      }
      var settled = false;
      var timer = setTimeout(function () {
        if (settled) return;
        settled = true;
        resolve();
      }, ms);
      registerCleanup(op, function () {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        reject(makeAbortError(op ? op.abortReason : 'user_takeover'));
      });
    });
  }

  function waitForSettle(op) {
    return new Promise(function (resolve, reject) {
      if (op && op.aborted) {
        reject(makeAbortError(op.abortReason));
        return;
      }
      var done = false;
      var observer = null;
      var quietTimer = null;
      var maxTimer = null;

      function finish(err) {
        if (done) return;
        done = true;
        if (quietTimer) clearTimeout(quietTimer);
        if (maxTimer) clearTimeout(maxTimer);
        if (observer) {
          try {
            observer.disconnect();
          } catch (_e) {}
        }
        if (err) reject(err);
        else resolve();
      }

      function armQuiet() {
        if (quietTimer) clearTimeout(quietTimer);
        quietTimer = setTimeout(function () {
          finish(null);
        }, SETTLE_QUIET_MS);
      }

      if (typeof window.MutationObserver === 'function' && document.documentElement) {
        observer = new window.MutationObserver(function (records) {
          for (var i = 0; i < records.length; i++) {
            var target = records[i] && records[i].target;
            if (!target || !isOverlayNode(target)) {
              armQuiet();
              return;
            }
          }
        });
        try {
          observer.observe(document.documentElement, {
            childList: true,
            subtree: true,
            attributes: true,
            characterData: true,
          });
        } catch (_e) {
          observer = null;
        }
      }

      armQuiet();
      maxTimer = setTimeout(function () {
        finish(null);
      }, SETTLE_MAX_MS);

      registerCleanup(op, function () {
        finish(makeAbortError(op ? op.abortReason : 'user_takeover'));
      });
    });
  }

  function waitForText(text, timeoutMs, op) {
    var needle = String(text || '');
    function hasText() {
      var bodyText = String((document.body && (document.body.innerText || document.body.textContent)) || '');
      return bodyText.indexOf(needle) !== -1;
    }
    if (hasText()) return Promise.resolve();

    return new Promise(function (resolve, reject) {
      if (op && op.aborted) {
        reject(makeAbortError(op.abortReason));
        return;
      }
      var done = false;
      var observer = null;
      var timer = null;

      function finish(err) {
        if (done) return;
        done = true;
        if (timer) clearTimeout(timer);
        if (observer) {
          try {
            observer.disconnect();
          } catch (_e) {}
        }
        if (err) reject(err);
        else resolve();
      }

      if (typeof window.MutationObserver === 'function' && document.documentElement) {
        observer = new window.MutationObserver(function () {
          if (hasText()) finish(null);
        });
        try {
          observer.observe(document.documentElement, {
            childList: true,
            subtree: true,
            characterData: true,
          });
        } catch (_e) {
          observer = null;
        }
      }

      timer = setTimeout(function () {
        if (hasText()) finish(null);
        else finish(makeActionError('wait_timeout', 'Timed out waiting for text: ' + truncate(needle, 80), true));
      }, timeoutMs);

      registerCleanup(op, function () {
        finish(makeAbortError(op ? op.abortReason : 'user_takeover'));
      });
    });
  }

  function resolveActiveElement(ref) {
    if (typeof ref !== 'string' || !ref) {
      throw makeActionError('invalid_params', 'Missing required element ref', false);
    }
    var el = derefElement(ref);
    if (!el || !isElementVisible(el)) {
      throw makeActionError('stale_ref', 'Element ref is stale or no longer visible: ' + ref, true);
    }
    return el;
  }

  function createEvent(ctorName, type, init) {
    var Ctor = window[ctorName] || window.Event;
    try {
      return new Ctor(type, init);
    } catch (_e) {
      return new window.Event(type, init);
    }
  }

  function dispatchPointerClick(el) {
    var rect = typeof el.getBoundingClientRect === 'function' ? el.getBoundingClientRect() : { left: 0, top: 0, width: 0, height: 0 };
    var cx = rect.left + rect.width / 2;
    var cy = rect.top + rect.height / 2;
    var ptrInit = { bubbles: true, cancelable: true, clientX: cx, clientY: cy, button: 0 };
    el.dispatchEvent(createEvent('PointerEvent', 'pointerdown', ptrInit));
    el.dispatchEvent(createEvent('MouseEvent', 'mousedown', ptrInit));
    if (typeof el.focus === 'function') el.focus();
    el.dispatchEvent(createEvent('PointerEvent', 'pointerup', ptrInit));
    el.dispatchEvent(createEvent('MouseEvent', 'mouseup', ptrInit));
    if (typeof el.click === 'function') {
      el.click();
    } else {
      el.dispatchEvent(createEvent('MouseEvent', 'click', ptrInit));
    }
  }

  function setNativeValue(el, nextValue) {
    var proto = null;
    if (el.tagName === 'INPUT' && typeof window.HTMLInputElement === 'function') {
      proto = window.HTMLInputElement.prototype;
    } else if (el.tagName === 'TEXTAREA' && typeof window.HTMLTextAreaElement === 'function') {
      proto = window.HTMLTextAreaElement.prototype;
    } else if (el.tagName === 'SELECT' && typeof window.HTMLSelectElement === 'function') {
      proto = window.HTMLSelectElement.prototype;
    }
    var desc = proto ? Object.getOwnPropertyDescriptor(proto, 'value') : null;
    if (desc && typeof desc.set === 'function') {
      desc.set.call(el, nextValue);
    } else {
      el.value = nextValue;
    }
  }

  function dispatchKey(target, key) {
    var code = key === 'Enter' ? 'Enter' : key === 'Escape' ? 'Escape' : key === 'Tab' ? 'Tab' : key;
    var keyCode = key === 'Enter' ? 13 : key === 'Escape' ? 27 : key === 'Tab' ? 9 : 0;
    var init = { key: key, code: code, keyCode: keyCode, which: keyCode, bubbles: true, cancelable: true };
    target.dispatchEvent(createEvent('KeyboardEvent', 'keydown', init));
    target.dispatchEvent(createEvent('KeyboardEvent', 'keyup', init));
  }

  function findCustomOption(targetValue) {
    if (!document.querySelectorAll) return null;
    var nodes = document.querySelectorAll(CUSTOM_OPTION_SELECTOR);
    var lower = targetValue.toLowerCase();
    var looseMatch = null;
    for (var i = 0; i < nodes.length; i++) {
      var node = nodes[i];
      if (!isElementVisible(node)) continue;
      var text = normalizeText(node.innerText || node.textContent || '');
      var dataVal = node.getAttribute ? String(node.getAttribute('data-value') || '') : '';
      var titleVal = node.getAttribute ? String(node.getAttribute('title') || '') : '';
      if (text === targetValue || dataVal === targetValue || titleVal === targetValue) {
        return node;
      }
      if (!looseMatch && (text.toLowerCase() === lower || dataVal.toLowerCase() === lower || titleVal.toLowerCase() === lower)) {
        looseMatch = node;
      }
    }
    return looseMatch;
  }

  function scrollTarget(el, direction, amount) {
    var dir = direction || 'down';
    var delta = typeof amount === 'number' && !isNaN(amount) ? amount : 400;
    if (el) {
      if (dir === 'top') {
        if (typeof el.scrollTo === 'function') el.scrollTo({ top: 0 });
        else el.scrollTop = 0;
      } else if (dir === 'bottom') {
        var h = el.scrollHeight || 0;
        if (typeof el.scrollTo === 'function') el.scrollTo({ top: h });
        else el.scrollTop = h;
      } else {
        var dy = dir === 'up' ? -delta : delta;
        if (typeof el.scrollBy === 'function') el.scrollBy({ top: dy });
        else el.scrollTop = (el.scrollTop || 0) + dy;
      }
      return;
    }

    if (dir === 'top') {
      if (typeof window.scrollTo === 'function') window.scrollTo(0, 0);
    } else if (dir === 'bottom') {
      var docHeight = (document.documentElement && document.documentElement.scrollHeight) || (document.body && document.body.scrollHeight) || 10000;
      if (typeof window.scrollTo === 'function') window.scrollTo(0, docHeight);
    } else {
      var winDy = dir === 'up' ? -delta : delta;
      if (typeof window.scrollBy === 'function') window.scrollBy(0, winDy);
    }
  }

  function executeAct(params, op) {
    if (!params || typeof params !== 'object') {
      return Promise.reject(makeActionError('invalid_params', 'Missing ui.act params', false));
    }
    var action = String(params.action || '');

    return Promise.resolve().then(function () {
      if (action === 'click') {
        var clickEl = resolveActiveElement(params.ref);
        if (typeof clickEl.scrollIntoView === 'function') {
          clickEl.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
        }
        return animateVisualTarget(clickEl, '点击', true, op).then(function () {
          dispatchPointerClick(clickEl);
          return waitForSettle(op);
        });
      }

      if (action === 'type') {
        var typeEl = resolveActiveElement(params.ref);
        if (typeof typeEl.scrollIntoView === 'function') {
          typeEl.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
        }
        return animateVisualTarget(typeEl, '正在输入...', false, op).then(function () {
          if (typeof typeEl.focus === 'function') typeEl.focus();
          var incoming = params.value == null ? '' : String(params.value);
          var shouldClear = params.clear !== false;
          var isCe =
            typeEl.getAttribute &&
            (typeEl.getAttribute('contenteditable') === 'true' || typeEl.getAttribute('contenteditable') === '');

          if (isCe) {
            var prevCe = String(typeEl.textContent || '');
            typeEl.textContent = shouldClear ? incoming : prevCe + incoming;
          } else {
            var prevVal = String(typeEl.value == null ? '' : typeEl.value);
            var nextVal = shouldClear ? incoming : prevVal + incoming;
            setNativeValue(typeEl, nextVal);
          }

          typeEl.dispatchEvent(
            createEvent('InputEvent', 'input', {
              bubbles: true,
              cancelable: false,
              data: incoming,
              inputType: 'insertText',
            })
          );
          typeEl.dispatchEvent(createEvent('Event', 'change', { bubbles: true }));
          if (params.submit === true) {
            dispatchKey(typeEl, 'Enter');
          }
          return waitForSettle(op);
        });
      }

      if (action === 'select') {
        var selEl = resolveActiveElement(params.ref);
        var targetVal = params.value == null ? '' : String(params.value);
        if (typeof selEl.scrollIntoView === 'function') {
          selEl.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
        }

        if (selEl.tagName === 'SELECT') {
          return animateVisualTarget(selEl, '选择', false, op).then(function () {
            var opts = selEl.options || [];
            var matched = null;
            var lowerTarget = targetVal.toLowerCase();
            for (var i = 0; i < opts.length; i++) {
              var opt = opts[i];
              var optLabel = normalizeText(opt.textContent || opt.label || '');
              if (opt.value === targetVal || optLabel === targetVal) {
                matched = opt;
                break;
              }
              if (!matched && (String(opt.value || '').toLowerCase() === lowerTarget || optLabel.toLowerCase() === lowerTarget)) {
                matched = opt;
              }
            }
            if (!matched) {
              throw makeActionError('option_not_found', 'Select option not found: ' + truncate(targetVal, 80), true);
            }
            if (typeof selEl.focus === 'function') selEl.focus();
            setNativeValue(selEl, matched.value);
            selEl.dispatchEvent(createEvent('Event', 'input', { bubbles: true }));
            selEl.dispatchEvent(createEvent('Event', 'change', { bubbles: true }));
            return waitForSettle(op);
          });
        }

        // Custom ARIA / AntD / ElementUI dropdown
        return animateVisualTarget(selEl, '选择', true, op).then(function () {
          dispatchPointerClick(selEl);
          function waitForOption(attemptsLeft) {
            var found = findCustomOption(targetVal);
            if (found) return Promise.resolve(found);
            if (attemptsLeft <= 0) return Promise.resolve(null);
            return sleepAbortable(60, op).then(function () {
              return waitForOption(attemptsLeft - 1);
            });
          }
          return waitForOption(5).then(function (optionNode) {
            if (!optionNode) {
              throw makeActionError('option_not_found', 'Dropdown option not found: ' + truncate(targetVal, 80), true);
            }
            return animateVisualTarget(optionNode, '选择', true, op).then(function () {
              dispatchPointerClick(optionNode);
              return waitForSettle(op);
            });
          });
        });
      }

      if (action === 'hover') {
        var hoverEl = resolveActiveElement(params.ref);
        if (typeof hoverEl.scrollIntoView === 'function') {
          hoverEl.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
        }
        return animateVisualTarget(hoverEl, '悬停', false, op).then(function () {
          hoverEl.dispatchEvent(createEvent('PointerEvent', 'pointerover', { bubbles: true }));
          hoverEl.dispatchEvent(createEvent('MouseEvent', 'mouseover', { bubbles: true }));
          hoverEl.dispatchEvent(createEvent('MouseEvent', 'mouseenter', { bubbles: false }));
          return waitForSettle(op);
        });
      }

      if (action === 'scroll') {
        var scrollEl = params.ref ? resolveActiveElement(params.ref) : null;
        scrollTarget(scrollEl, params.direction, params.amount);
        return waitForSettle(op);
      }

      if (action === 'press_key') {
        var key = typeof params.key === 'string' ? params.key : '';
        if (!key) throw makeActionError('invalid_params', 'Missing key for press_key', false);
        var keyEl = params.ref ? resolveActiveElement(params.ref) : document.activeElement || document.body;
        if (params.ref && typeof keyEl.focus === 'function') keyEl.focus();
        dispatchKey(keyEl, key);
        return waitForSettle(op);
      }

      if (action === 'wait') {
        if (typeof params.text === 'string' && params.text.length > 0) {
          var timeout = typeof params.timeout_ms === 'number' ? Math.max(50, Math.min(30000, params.timeout_ms)) : 5000;
          return waitForText(params.text, timeout, op);
        }
        var waitMs = typeof params.ms === 'number' ? Math.max(0, Math.min(30000, params.ms)) : 500;
        return sleepAbortable(waitMs, op);
      }

      throw makeActionError('invalid_action', 'Unsupported ui.act action: ' + action, false);
    }).then(function () {
      if (op.aborted) throw makeAbortError(op.abortReason);
      return {
        action: action,
        snapshot: takeSnapshot(),
      };
    });
  }

  function handleActCall(callId, params) {
    if (activeOp) {
      postSessionMessage({
        type: 'bridge.result',
        call_id: callId,
        ok: false,
        error: { code: 'busy', message: 'Another UI action is already in progress' },
      });
      return;
    }

    var op = {
      callId: callId,
      aborted: false,
      abortReason: '',
      cleanups: [],
      finished: false,
    };
    activeOp = op;
    attachTakeoverListeners();

    executeAct(params, op).then(
      function (data) {
        if (op.finished) return;
        op.finished = true;
        detachTakeoverListeners();
        if (motionMode === 'smooth') hideOverlay();
        runCleanups(op);
        if (activeOp === op) activeOp = null;
        postSessionMessage({
          type: 'bridge.result',
          call_id: callId,
          ok: true,
          data: data,
        });
      },
      function (err) {
        if (op.finished) return;
        op.finished = true;
        detachTakeoverListeners();
        hideOverlay();
        runCleanups(op);
        if (activeOp === op) activeOp = null;
        var code = (err && err.code) || 'action_failed';
        var message = (err && err.message) || 'Action execution failed';
        var payload = {
          type: 'bridge.result',
          call_id: callId,
          ok: false,
          error: { code: code, message: message },
        };
        if (err && err.includeSnapshot) {
          payload.data = { snapshot: takeSnapshot() };
        }
        postSessionMessage(payload);
      }
    );
  }

  function handleMessage(event) {
    if (!event || event.source !== window.parent) return;
    var msg = event.data;
    if (!msg || typeof msg !== 'object' || msg.protocol !== PROTOCOL) return;
    if (allowedOrigins.indexOf(event.origin) === -1) return;

    if (msg.type === 'bridge.connect') {
      if (!isValidNonce(msg.nonce)) return;
      if (activeOp) abortActive('host_cancel');
      trustedOrigin = event.origin;
      sessionNonce = msg.nonce;
      motionMode = msg.motion_mode === 'fast' ? 'fast' : 'smooth';
      actorLabel = typeof msg.actor_label === 'string' ? msg.actor_label.slice(0, 80) : '';
      lastKnownUrl = getCurrentUrl();
      postSessionMessage({
        type: 'bridge.ready',
        title: getCurrentTitle(),
        url: getCurrentUrl(),
        capabilities: ['ui.snapshot', 'ui.act', 'ui.diagnostics'],
      });
      return;
    }

    if (!trustedOrigin || !sessionNonce) return;
    if (event.origin !== trustedOrigin) return;
    if (msg.nonce !== sessionNonce) return;

    if (msg.type === 'bridge.config') {
      if (msg.motion_mode === 'smooth' || msg.motion_mode === 'fast') {
        motionMode = msg.motion_mode;
      }
      if (typeof msg.actor_label === 'string') {
        actorLabel = msg.actor_label.slice(0, 80);
      }
      return;
    }

    if (msg.type === 'bridge.abort') {
      abortActive(msg.reason || 'user_takeover');
      return;
    }

    if (msg.type === 'bridge.call') {
      if (typeof msg.call_id !== 'string' || !msg.call_id) return;
      if (msg.method === 'ui.snapshot') {
        postSessionMessage({
          type: 'bridge.result',
          call_id: msg.call_id,
          ok: true,
          data: takeSnapshot(msg.params),
        });
        return;
      }
      if (msg.method === 'ui.act') {
        handleActCall(msg.call_id, msg.params);
        return;
      }
      if (msg.method === 'ui.diagnostics') {
        postSessionMessage({
          type: 'bridge.result',
          call_id: msg.call_id,
          ok: true,
          data: getDiagnostics(msg.params),
        });
        return;
      }
      postSessionMessage({
        type: 'bridge.result',
        call_id: msg.call_id,
        ok: false,
        error: { code: 'unknown_method', message: 'Unsupported method: ' + String(msg.method) },
      });
    }
  }

  installDiagnostics();
  installNavigationWatcher();
  window.addEventListener('message', handleMessage);
  announce();
  if (document.readyState === 'loading' && typeof document.addEventListener === 'function') {
    document.addEventListener('DOMContentLoaded', function () {
      if (!trustedOrigin) announce();
    });
  }
})();
