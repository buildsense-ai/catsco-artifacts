import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const BRIDGE_PATH = path.join(__dirname, 'ui-bridge.js');

const PROTOCOL = 'artifact.ui-bridge.v1';
const VALID_ORIGIN = 'https://host.example.com';
const OTHER_ORIGIN = 'https://evil.example.net';
const VALID_NONCE = '0123456789abcdef0123456789abcdef';

/**
 * Lightweight, zero-dependency DOM + Window harness running inside node:vm
 * to exercise ui-bridge.js strictly through its browser globals and postMessage seam.
 */
function createBrowserEnv(options = {}) {
  const {
    url = 'https://demo.app.example.test/dashboard?secret=keep-out',
    title = 'Demo App',
    isIframe = true,
    config = undefined,
    fetchImpl = null,
  } = options;

  const postedMessages = [];
  const listeners = new Map();
  const consoleErrors = [];
  const mutationObservers = new Set();

  function emitWindowEvent(type, event) {
    const captureList = listeners.get(type + ':capture') || [];
    const bubbleList = listeners.get(type + ':bubble') || [];
    for (const fn of [...captureList, ...bubbleList]) {
      fn(event);
    }
  }

  class FakeEvent {
    constructor(type, init = {}) {
      this.type = type;
      this.bubbles = Boolean(init.bubbles);
      this.cancelable = Boolean(init.cancelable);
      this.isTrusted = Boolean(init.isTrusted);
      this.defaultPrevented = false;
      this.target = null;
      this.currentTarget = null;
      Object.assign(this, init);
    }
    preventDefault() {
      if (this.cancelable) this.defaultPrevented = true;
    }
    stopPropagation() {
      this._stopped = true;
    }
  }

  class FakeMouseEvent extends FakeEvent {}
  class FakePointerEvent extends FakeEvent {}
  class FakeKeyboardEvent extends FakeEvent {}
  class FakeInputEvent extends FakeEvent {}

  class FakeElement {
    constructor(tagName, ownerDocument) {
      this.nodeType = 1;
      this.tagName = tagName.toUpperCase();
      this.ownerDocument = ownerDocument;
      this.parentNode = null;
      this.children = [];
      this.attributes = new Map();
      this.styleWrites = [];
      this.style = new Proxy(
        {},
        {
          set: (target, prop, value) => {
            target[prop] = value;
            this.styleWrites.push({ prop, value });
            return true;
          },
        }
      );
      this.computedStyle = {
        display: 'block',
        visibility: 'visible',
        opacity: '1',
      };
      this.rect = { left: 10, top: 20, width: 120, height: 32, right: 130, bottom: 52 };
      this._textContent = '';
      this._value = '';
      this.checked = false;
      this.disabled = false;
      this.hidden = false;
      this.scrollTop = 0;
      this.scrollLeft = 0;
      this.scrollHeight = 1000;
      this.shadowRoot = null;
      this._listeners = new Map();
      this.eventsLog = [];
      this.scrolledIntoView = false;
      this.focused = false;
    }

    get isConnected() {
      let cur = this;
      while (cur) {
        if (cur === this.ownerDocument.documentElement) return true;
        cur = cur.parentNode;
      }
      return false;
    }

    get id() {
      return this.attributes.get('id') || '';
    }
    set id(val) {
      this.setAttribute('id', String(val));
    }

    get className() {
      return this.attributes.get('class') || '';
    }
    set className(val) {
      this.setAttribute('class', String(val));
    }

    get type() {
      return (this.attributes.get('type') || '').toLowerCase();
    }
    set type(val) {
      this.setAttribute('type', String(val));
    }

    get href() {
      return this.attributes.get('href') || '';
    }
    set href(val) {
      this.setAttribute('href', String(val));
    }

    get placeholder() {
      return this.attributes.get('placeholder') || '';
    }
    set placeholder(val) {
      this.setAttribute('placeholder', String(val));
    }

    get title() {
      return this.attributes.get('title') || '';
    }
    set title(val) {
      this.setAttribute('title', String(val));
    }

    get value() {
      return this._value;
    }
    set value(v) {
      this._value = String(v == null ? '' : v);
    }

    get textContent() {
      if (this.children.length === 0) return this._textContent;
      return this._textContent + this.children.map((c) => c.textContent).join('');
    }
    set textContent(v) {
      this._textContent = String(v == null ? '' : v);
      this.children = [];
      notifyMutations(this);
    }

    get innerText() {
      return this.textContent;
    }
    set innerText(v) {
      this.textContent = v;
    }

    set innerHTML(html) {
      this._innerHTML = String(html);
      notifyMutations(this);
    }
    get innerHTML() {
      return this._innerHTML || '';
    }

    get options() {
      if (this.tagName !== 'SELECT') return undefined;
      return this.children.filter((c) => c.tagName === 'OPTION');
    }

    get selectedIndex() {
      if (this.tagName !== 'SELECT') return -1;
      return this.options.findIndex((o) => o.value === this._value);
    }

    setAttribute(name, value) {
      const k = String(name).toLowerCase();
      this.attributes.set(k, String(value));
      if (k === 'disabled') this.disabled = true;
      if (k === 'hidden') this.hidden = true;
      if (k === 'value') this._value = String(value);
      notifyMutations(this);
    }

    getAttribute(name) {
      const k = String(name).toLowerCase();
      return this.attributes.has(k) ? this.attributes.get(k) : null;
    }

    hasAttribute(name) {
      return this.attributes.has(String(name).toLowerCase());
    }

    removeAttribute(name) {
      const k = String(name).toLowerCase();
      this.attributes.delete(k);
      if (k === 'disabled') this.disabled = false;
      if (k === 'hidden') this.hidden = false;
      notifyMutations(this);
    }

    appendChild(child) {
      if (child.parentNode) child.parentNode.removeChild(child);
      child.parentNode = this;
      this.children.push(child);
      notifyMutations(this);
      return child;
    }

    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) {
        this.children.splice(idx, 1);
        child.parentNode = null;
        notifyMutations(this);
      }
      return child;
    }

    remove() {
      if (this.parentNode) this.parentNode.removeChild(this);
    }

    contains(other) {
      let cur = other;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    }

    attachShadow({ mode }) {
      const root = new FakeElement('#shadow-root', this.ownerDocument);
      root.mode = mode;
      root.host = this;
      this.shadowRoot = root;
      return root;
    }

    getBoundingClientRect() {
      return { ...this.rect };
    }

    get offsetWidth() {
      return this.rect.width;
    }

    scrollIntoView() {
      this.scrolledIntoView = true;
    }

    scrollBy(dx, dy) {
      if (typeof dx === 'object' && dx !== null) {
        this.scrollTop += dx.top || 0;
        this.scrollLeft += dx.left || 0;
      } else {
        this.scrollLeft += dx || 0;
        this.scrollTop += dy || 0;
      }
    }

    scrollTo(x, y) {
      if (typeof x === 'object' && x !== null) {
        if (typeof x.top === 'number') this.scrollTop = x.top;
        if (typeof x.left === 'number') this.scrollLeft = x.left;
      } else {
        this.scrollLeft = x || 0;
        this.scrollTop = y || 0;
      }
    }

    focus() {
      this.focused = true;
      this.ownerDocument.activeElement = this;
      this.dispatchEvent(new FakeEvent('focus', { bubbles: false }));
    }

    click() {
      if (this.tagName === 'INPUT' && this.type === 'checkbox') {
        this.checked = !this.checked;
      } else if (this.tagName === 'INPUT' && this.type === 'radio') {
        this.checked = true;
      }
      this.dispatchEvent(new FakeMouseEvent('click', { bubbles: true, cancelable: true }));
    }

    addEventListener(type, fn) {
      if (!this._listeners.has(type)) this._listeners.set(type, []);
      this._listeners.get(type).push(fn);
    }

    removeEventListener(type, fn) {
      const list = this._listeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    }

    dispatchEvent(event) {
      event.target = event.target || this;
      let cur = this;
      while (cur) {
        event.currentTarget = cur;
        cur.eventsLog.push({ type: event.type, key: event.key, isTrusted: event.isTrusted });
        const list = cur._listeners.get(event.type) || [];
        for (const fn of [...list]) fn(event);
        if (!event.bubbles || event._stopped) break;
        cur = cur.parentNode;
      }
      return !event.defaultPrevented;
    }

    matches(selector) {
      return matchesSelector(this, selector);
    }

    closest(selector) {
      let cur = this;
      while (cur && cur.nodeType === 1) {
        if (matchesSelector(cur, selector)) return cur;
        cur = cur.parentNode;
      }
      return null;
    }

    querySelectorAll(selector) {
      const out = [];
      walk(this, (el) => {
        if (el !== this && matchesSelector(el, selector)) out.push(el);
      });
      return out;
    }

    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  }

  class FakeHTMLInputElement extends FakeElement {
    constructor(ownerDocument) {
      super('input', ownerDocument);
    }
  }
  const inputNativeSetterCalls = [];
  Object.defineProperty(FakeHTMLInputElement.prototype, 'value', {
    configurable: true,
    get() {
      return this._value;
    },
    set(v) {
      inputNativeSetterCalls.push({ el: this, value: String(v == null ? '' : v) });
      this._value = String(v == null ? '' : v);
    },
  });

  class FakeHTMLTextAreaElement extends FakeElement {
    constructor(ownerDocument) {
      super('textarea', ownerDocument);
    }
  }
  const textareaNativeSetterCalls = [];
  Object.defineProperty(FakeHTMLTextAreaElement.prototype, 'value', {
    configurable: true,
    get() {
      return this._value;
    },
    set(v) {
      textareaNativeSetterCalls.push({ el: this, value: String(v == null ? '' : v) });
      this._value = String(v == null ? '' : v);
    },
  });

  class FakeHTMLSelectElement extends FakeElement {
    constructor(ownerDocument) {
      super('select', ownerDocument);
    }
  }
  const selectNativeSetterCalls = [];
  Object.defineProperty(FakeHTMLSelectElement.prototype, 'value', {
    configurable: true,
    get() {
      return this._value;
    },
    set(v) {
      selectNativeSetterCalls.push({ el: this, value: String(v == null ? '' : v) });
      this._value = String(v == null ? '' : v);
    },
  });

  function walk(node, fn) {
    fn(node);
    for (const child of node.children) {
      walk(child, fn);
    }
  }

  function matchesSingleSelector(el, rawSel) {
    const sel = rawSel.trim();
    if (!sel) return false;
    if (sel === '*') return true;

    // Parse simple selector parts: tag, #id, .class, [attr], [attr="val"]
    let rest = sel;
    const tagMatch = rest.match(/^[a-zA-Z][a-zA-Z0-9-]*/);
    if (tagMatch) {
      if (el.tagName !== tagMatch[0].toUpperCase()) return false;
      rest = rest.slice(tagMatch[0].length);
    }
    while (rest.length > 0) {
      if (rest[0] === '#') {
        const m = rest.match(/^#([a-zA-Z0-9_-]+)/);
        if (!m || el.id !== m[1]) return false;
        rest = rest.slice(m[0].length);
      } else if (rest[0] === '.') {
        const m = rest.match(/^\.([a-zA-Z0-9_-]+)/);
        if (!m) return false;
        const classes = el.className.split(/\s+/).filter(Boolean);
        if (!classes.includes(m[1])) return false;
        rest = rest.slice(m[0].length);
      } else if (rest[0] === '[') {
        const m = rest.match(/^\[([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\]]*)))?\]/);
        if (!m) return false;
        const attr = m[1];
        const expected = m[2] ?? m[3] ?? m[4];
        if (!el.hasAttribute(attr)) return false;
        if (expected !== undefined && el.getAttribute(attr) !== expected) return false;
        rest = rest.slice(m[0].length);
      } else {
        return false;
      }
    }
    return true;
  }

  function matchesSelector(el, selector) {
    return selector.split(',').some((part) => matchesSingleSelector(el, part));
  }

  function notifyMutations(target) {
    for (const mo of mutationObservers) {
      if (mo._target && (mo._target === target || mo._target.contains(target))) {
        mo._schedule([{ target }]);
      }
    }
  }

  class FakeMutationObserver {
    constructor(callback) {
      this._callback = callback;
      this._target = null;
      this._pending = false;
    }
    observe(target) {
      this._target = target;
      mutationObservers.add(this);
    }
    disconnect() {
      this._target = null;
      mutationObservers.delete(this);
    }
    _schedule(records) {
      if (this._pending) return;
      this._pending = true;
      queueMicrotask(() => {
        this._pending = false;
        if (this._target) this._callback(records, this);
      });
    }
  }

  class FakeXMLHttpRequest {
    constructor() {
      this.status = 0;
      this.responseType = '';
      this._responseText = '';
      this.response = null;
      this.readyState = 0;
      this._listeners = new Map();
      this._headers = {};
    }
    get responseText() {
      if (this.responseType && this.responseType !== 'text') {
        throw new Error("InvalidStateError: Failed to read 'responseText' when responseType is not '' or 'text'");
      }
      return this._responseText;
    }
    set responseText(v) {
      this._responseText = v;
    }
    open(method, reqUrl) {
      this._method = method;
      this._url = reqUrl;
      this.readyState = 1;
    }
    setRequestHeader(k, v) {
      this._headers[k] = v;
    }
    addEventListener(type, fn) {
      if (!this._listeners.has(type)) this._listeners.set(type, []);
      this._listeners.get(type).push(fn);
    }
    send() {
      FakeXMLHttpRequest.lastInstance = this;
    }
    _complete(status, body) {
      this.status = status;
      if (this.responseType === 'json') {
        this.response = body;
      } else {
        this._responseText = body;
        this.response = body;
      }
      this.readyState = 4;
      for (const fn of this._listeners.get('loadend') || []) fn();
    }
    _fail() {
      this.status = 0;
      this._responseText = '';
      this.response = null;
      this.readyState = 4;
      for (const fn of this._listeners.get('error') || []) fn();
      for (const fn of this._listeners.get('loadend') || []) fn();
    }
  }

  const document = {
    title,
    readyState: 'complete',
    activeElement: null,
    createElement(tag) {
      const lower = String(tag).toLowerCase();
      if (lower === 'input') return new FakeHTMLInputElement(document);
      if (lower === 'textarea') return new FakeHTMLTextAreaElement(document);
      if (lower === 'select') return new FakeHTMLSelectElement(document);
      return new FakeElement(lower, document);
    },
    getElementById(id) {
      let found = null;
      walk(document.documentElement, (el) => {
        if (!found && el.id === id) found = el;
      });
      return found;
    },
    querySelectorAll(sel) {
      return document.documentElement.querySelectorAll(sel);
    },
    querySelector(sel) {
      return document.documentElement.querySelector(sel);
    },
  };

  document.documentElement = new FakeElement('html', document);
  document.head = new FakeElement('head', document);
  document.body = new FakeElement('body', document);
  document.documentElement.appendChild(document.head);
  document.documentElement.appendChild(document.body);

  let currentHref = url;
  const locationObj = {
    get href() {
      return currentHref;
    },
    set href(v) {
      currentHref = new URL(v, currentHref).href;
    },
    get pathname() {
      return new URL(currentHref).pathname;
    },
    get origin() {
      return new URL(currentHref).origin;
    },
  };

  const historyObj = {
    pushState(_state, _title, nextUrl) {
      if (nextUrl != null) currentHref = new URL(String(nextUrl), currentHref).href;
    },
    replaceState(_state, _title, nextUrl) {
      if (nextUrl != null) currentHref = new URL(String(nextUrl), currentHref).href;
    },
  };

  const parentWindow = {
    postMessage(data, targetOrigin) {
      postedMessages.push({ data: JSON.parse(JSON.stringify(data)), targetOrigin });
    },
  };

  const windowScroll = { x: 0, y: 0 };

  const sandbox = {
    URL,
    TextEncoder,
    WeakRef,
    WeakMap,
    WeakSet,
    Map,
    Set,
    Promise,
    JSON,
    Math,
    Date,
    RegExp,
    Error,
    Object,
    Array,
    Number,
    String,
    Boolean,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    queueMicrotask,
    requestAnimationFrame: (cb) => setTimeout(() => cb(Date.now()), 0),
    cancelAnimationFrame: (id) => clearTimeout(id),
    Event: FakeEvent,
    MouseEvent: FakeMouseEvent,
    PointerEvent: FakePointerEvent,
    KeyboardEvent: FakeKeyboardEvent,
    InputEvent: FakeInputEvent,
    Element: FakeElement,
    HTMLElement: FakeElement,
    HTMLInputElement: FakeHTMLInputElement,
    HTMLTextAreaElement: FakeHTMLTextAreaElement,
    HTMLSelectElement: FakeHTMLSelectElement,
    MutationObserver: FakeMutationObserver,
    XMLHttpRequest: FakeXMLHttpRequest,
    document,
    location: locationObj,
    history: historyObj,
    scrollX: 0,
    scrollY: 0,
    innerWidth: 1280,
    innerHeight: 800,
    scrollBy(dx, dy) {
      if (typeof dx === 'object' && dx !== null) {
        windowScroll.x += dx.left || 0;
        windowScroll.y += dx.top || 0;
      } else {
        windowScroll.x += dx || 0;
        windowScroll.y += dy || 0;
      }
      sandbox.scrollX = windowScroll.x;
      sandbox.scrollY = windowScroll.y;
    },
    scrollTo(x, y) {
      if (typeof x === 'object' && x !== null) {
        if (typeof x.left === 'number') windowScroll.x = x.left;
        if (typeof x.top === 'number') windowScroll.y = x.top;
      } else {
        windowScroll.x = x || 0;
        windowScroll.y = y || 0;
      }
      sandbox.scrollX = windowScroll.x;
      sandbox.scrollY = windowScroll.y;
    },
    getComputedStyle(el) {
      return {
        display: el.style.display || el.computedStyle.display || 'block',
        visibility: el.style.visibility || el.computedStyle.visibility || 'visible',
        opacity: el.style.opacity != null ? String(el.style.opacity) : el.computedStyle.opacity || '1',
      };
    },
    addEventListener(type, fn, opts) {
      const capture = typeof opts === 'boolean' ? opts : Boolean(opts && opts.capture);
      const key = type + (capture ? ':capture' : ':bubble');
      if (!listeners.has(key)) listeners.set(key, []);
      listeners.get(key).push(fn);
    },
    removeEventListener(type, fn, opts) {
      const capture = typeof opts === 'boolean' ? opts : Boolean(opts && opts.capture);
      const key = type + (capture ? ':capture' : ':bubble');
      const list = listeners.get(key);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    fetch:
      fetchImpl ||
      (async () => ({
        status: 200,
        ok: true,
        headers: { get: () => 'application/json' },
        clone() {
          return { text: async () => '{"ok":true}' };
        },
      })),
    console: {
      error(...args) {
        consoleErrors.push(args);
      },
      warn() {},
      log() {},
    },
  };

  sandbox.window = sandbox;
  sandbox.self = sandbox;
  sandbox.globalThis = sandbox;
  sandbox.parent = isIframe ? parentWindow : sandbox;

  if (config !== undefined) {
    sandbox.__ARTIFACT_UI_BRIDGE_CONFIG__ = config;
  }

  function loadBridge() {
    const source = fs.readFileSync(BRIDGE_PATH, 'utf8');
    const context = vm.createContext(sandbox);
    vm.runInContext(source, context, { filename: 'ui-bridge.js' });
  }

  function sendFromParent(data, { origin = VALID_ORIGIN, source = parentWindow } = {}) {
    emitWindowEvent('message', { origin, source, data });
  }

  function connect({ origin = VALID_ORIGIN, nonce = VALID_NONCE, motion_mode = 'fast', actor_label } = {}) {
    const before = postedMessages.length;
    sendFromParent(
      { protocol: PROTOCOL, type: 'bridge.connect', nonce, motion_mode, actor_label },
      { origin }
    );
    return postedMessages.slice(before);
  }

  async function callBridge(method, params = {}, { call_id = 'call_1', nonce = VALID_NONCE, origin = VALID_ORIGIN } = {}) {
    const startIdx = postedMessages.length;
    sendFromParent(
      { protocol: PROTOCOL, type: 'bridge.call', nonce, call_id, method, params },
      { origin }
    );
    const deadline = Date.now() + 4000;
    while (Date.now() < deadline) {
      for (let i = startIdx; i < postedMessages.length; i++) {
        const msg = postedMessages[i];
        if (msg.data && msg.data.type === 'bridge.result' && msg.data.call_id === call_id) {
          return msg;
        }
      }
      await new Promise((r) => setTimeout(r, 10));
    }
    throw new Error(`Timed out waiting for bridge.result (${call_id})`);
  }

  return {
    sandbox,
    document,
    parentWindow,
    postedMessages,
    consoleErrors,
    windowScroll,
    inputNativeSetterCalls,
    textareaNativeSetterCalls,
    selectNativeSetterCalls,
    FakeEvent,
    FakePointerEvent,
    FakeKeyboardEvent,
    FakeXMLHttpRequest,
    loadBridge,
    sendFromParent,
    emitWindowEvent,
    connect,
    callBridge,
  };
}

test('Slice 1: ui-bridge.js has zero host-specific legacy identifiers and uses LF endings', () => {
  const src = fs.readFileSync(BRIDGE_PATH, 'utf8');
  assert.equal(src.includes('\r\n'), false, 'ui-bridge.js must use LF line endings');
  const banned = [
    new RegExp(['open', 'ref'].join('_'), 'i'),
    new RegExp(['cats', 'co'].join(''), 'i'),
    new RegExp(['cats', 'company'].join('-'), 'i'),
    new RegExp(['web', 'mcp'].join(''), 'i'),
    new RegExp(['topic', 'id'].join('_'), 'i'),
    new RegExp(['bot', 'id'].join('_'), 'i'),
    new RegExp(['xiao', 'ba'].join(''), 'i'),
    new RegExp('\u5c0f\u516b'),
  ];
  for (const re of banned) {
    assert.equal(re.test(src), false, `ui-bridge.js must not contain legacy identifier matching ${re}`);
  }
});

test('Slice 1: boot announces only to allowlisted origins, never "*", and stays silent when standalone or empty config', () => {
  // 1. Standalone top-level window -> no announce
  const standalone = createBrowserEnv({
    isIframe: false,
    config: { allowedOrigins: [VALID_ORIGIN] },
  });
  standalone.loadBridge();
  assert.equal(standalone.postedMessages.length, 0);

  // 2. Unsubstituted default config (empty allowedOrigins) -> no announce
  const emptyCfg = createBrowserEnv({ isIframe: true });
  emptyCfg.loadBridge();
  assert.equal(emptyCfg.postedMessages.length, 0);

  // 3. Valid allowlisted origins via globalThis.__ARTIFACT_UI_BRIDGE_CONFIG__
  const env = createBrowserEnv({
    isIframe: true,
    config: { allowedOrigins: [VALID_ORIGIN, 'https://second.example.com', '*'] },
  });
  env.loadBridge();
  assert.equal(env.postedMessages.length, 2);
  assert.deepEqual(
    env.postedMessages.map((m) => m.targetOrigin),
    [VALID_ORIGIN, 'https://second.example.com']
  );
  assert.equal(env.postedMessages[0].data.protocol, PROTOCOL);
  assert.equal(env.postedMessages[0].data.type, 'bridge.announce');
  assert.equal(env.postedMessages[0].data.title, 'Demo App');
});

test('Slice 1: strict origin, source, and 128-bit nonce enforcement on handshake and post-connect messages', () => {
  const env = createBrowserEnv({
    config: { allowedOrigins: [VALID_ORIGIN] },
  });
  env.loadBridge();
  const initialCount = env.postedMessages.length;

  // Reject unallowlisted origin
  env.sendFromParent(
    { protocol: PROTOCOL, type: 'bridge.connect', nonce: VALID_NONCE, motion_mode: 'smooth' },
    { origin: OTHER_ORIGIN }
  );
  assert.equal(env.postedMessages.length, initialCount);

  // Reject wrong event.source
  env.sendFromParent(
    { protocol: PROTOCOL, type: 'bridge.connect', nonce: VALID_NONCE, motion_mode: 'smooth' },
    { origin: VALID_ORIGIN, source: {} }
  );
  assert.equal(env.postedMessages.length, initialCount);

  // Reject short/non-hex nonce
  env.sendFromParent(
    { protocol: PROTOCOL, type: 'bridge.connect', nonce: 'short', motion_mode: 'smooth' },
    { origin: VALID_ORIGIN }
  );
  assert.equal(env.postedMessages.length, initialCount);

  // Valid connect -> replies bridge.ready to exact trustedOrigin
  const replies = env.connect({ origin: VALID_ORIGIN, nonce: VALID_NONCE, motion_mode: 'smooth' });
  assert.equal(replies.length, 1);
  assert.equal(replies[0].targetOrigin, VALID_ORIGIN);
  assert.deepEqual(replies[0].data, {
    protocol: PROTOCOL,
    type: 'bridge.ready',
    nonce: VALID_NONCE,
    title: 'Demo App',
    url: 'https://demo.app.example.test/dashboard?secret=keep-out',
    capabilities: ['ui.snapshot', 'ui.act', 'ui.diagnostics'],
  });

  // Wrong nonce on bridge.call -> silently dropped
  const beforeBadCall = env.postedMessages.length;
  env.sendFromParent(
    {
      protocol: PROTOCOL,
      type: 'bridge.call',
      nonce: 'ffffffffffffffffffffffffffffffff',
      call_id: 'bad_1',
      method: 'ui.snapshot',
      params: {},
    },
    { origin: VALID_ORIGIN }
  );
  assert.equal(env.postedMessages.length, beforeBadCall);

  // Wrong origin on bridge.call even with valid nonce -> silently dropped
  env.sendFromParent(
    {
      protocol: PROTOCOL,
      type: 'bridge.call',
      nonce: VALID_NONCE,
      call_id: 'bad_2',
      method: 'ui.snapshot',
      params: {},
    },
    { origin: OTHER_ORIGIN }
  );
  assert.equal(env.postedMessages.length, beforeBadCall);
});

test('Slice 2: ui.snapshot extracts visible interactive elements, masks passwords, gathers headings/alerts, excludes hidden & overlay, without mutating DOM', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const h1 = document.createElement('h1');
  h1.textContent = 'Leave Approval';
  document.body.appendChild(h1);

  const toast = document.createElement('div');
  toast.className = 'ant-message';
  toast.textContent = 'Form validation failed';
  document.body.appendChild(toast);

  const elToast = document.createElement('div');
  elToast.className = 'el-message';
  elToast.textContent = 'Saved draft';
  document.body.appendChild(elToast);

  const alertBox = document.createElement('div');
  alertBox.setAttribute('role', 'alert');
  alertBox.textContent = 'Missing reason';
  document.body.appendChild(alertBox);

  // Label priority: <label for="email">
  const lbl = document.createElement('label');
  lbl.setAttribute('for', 'email');
  lbl.textContent = 'Work Email';
  document.body.appendChild(lbl);

  const emailInput = document.createElement('input');
  emailInput.id = 'email';
  emailInput.type = 'email';
  emailInput.placeholder = 'fallback@example.com';
  emailInput.value = 'alice@example.com';
  document.body.appendChild(emailInput);

  // Password field MUST be masked as "***"
  const pwdInput = document.createElement('input');
  pwdInput.type = 'password';
  pwdInput.setAttribute('aria-label', 'Account Password');
  pwdInput.value = 'SuperSecret99!';
  document.body.appendChild(pwdInput);

  // Hidden elements that MUST be excluded
  const hiddenType = document.createElement('input');
  hiddenType.type = 'hidden';
  hiddenType.value = 'csrf_123';
  document.body.appendChild(hiddenType);

  const displayNoneBtn = document.createElement('button');
  displayNoneBtn.textContent = 'Hidden Display';
  displayNoneBtn.style.display = 'none';
  document.body.appendChild(displayNoneBtn);

  const visHiddenBtn = document.createElement('button');
  visHiddenBtn.textContent = 'Hidden Visibility';
  visHiddenBtn.style.visibility = 'hidden';
  document.body.appendChild(visHiddenBtn);

  const opacityZeroBtn = document.createElement('button');
  opacityZeroBtn.textContent = 'Zero Opacity';
  opacityZeroBtn.style.opacity = '0';
  document.body.appendChild(opacityZeroBtn);

  const zeroRectBtn = document.createElement('button');
  zeroRectBtn.textContent = 'Zero Box';
  zeroRectBtn.rect = { left: 0, top: 0, width: 0, height: 0, right: 0, bottom: 0 };
  document.body.appendChild(zeroRectBtn);

  const overlayRoot = document.createElement('div');
  overlayRoot.id = '__artifact_ui_bridge_root';
  overlayRoot.setAttribute('data-artifact-ui-bridge-overlay', 'true');
  const overlayBtn = document.createElement('button');
  overlayBtn.textContent = 'Overlay Button';
  overlayRoot.appendChild(overlayBtn);
  document.body.appendChild(overlayRoot);

  // Select with 30 options (capped at 25)
  const select = document.createElement('select');
  select.setAttribute('title', 'Leave Type');
  for (let i = 1; i <= 30; i++) {
    const opt = document.createElement('option');
    opt.value = 'opt_' + i;
    opt.textContent = 'Option ' + i;
    select.appendChild(opt);
  }
  select.value = 'opt_2';
  document.body.appendChild(select);

  // ARIA tab, contenteditable, tabindex >= 0, disabled button, link
  const tab = document.createElement('div');
  tab.setAttribute('role', 'tab');
  tab.setAttribute('aria-selected', 'true');
  tab.textContent = 'Pending';
  document.body.appendChild(tab);

  const editor = document.createElement('div');
  editor.setAttribute('contenteditable', 'true');
  editor.setAttribute('aria-label', 'Notes');
  editor.textContent = 'Hello notes';
  document.body.appendChild(editor);

  const clickableCard = document.createElement('div');
  clickableCard.setAttribute('tabindex', '0');
  clickableCard.textContent = 'A'.repeat(120);
  document.body.appendChild(clickableCard);

  const submitBtn = document.createElement('button');
  submitBtn.textContent = 'Submit';
  submitBtn.disabled = true;
  document.body.appendChild(submitBtn);

  const link = document.createElement('a');
  link.href = '/history';
  link.textContent = 'View History';
  document.body.appendChild(link);

  // Input button types should surface their value as label (not as item.value)
  const inputSubmit = document.createElement('input');
  inputSubmit.type = 'submit';
  inputSubmit.value = '提交';
  document.body.appendChild(inputSubmit);

  const inputButton = document.createElement('input');
  inputButton.type = 'button';
  inputButton.setAttribute('value', '取消');
  document.body.appendChild(inputButton);

  const inputReset = document.createElement('input');
  inputReset.type = 'reset';
  inputReset.value = '重置';
  document.body.appendChild(inputReset);

  env.loadBridge();
  env.connect();

  const res = await env.callBridge('ui.snapshot', {}, { call_id: 'snap_1' });
  assert.equal(res.targetOrigin, VALID_ORIGIN);
  assert.equal(res.data.ok, true);
  const snap = res.data.data;

  assert.equal(snap.title, 'Demo App');
  assert.deepEqual(snap.headings, ['Leave Approval']);
  assert.deepEqual(snap.alerts, ['Form validation failed', 'Saved draft', 'Missing reason']);
  assert.equal(snap.truncated, false);

  const labels = snap.elements.map((e) => e.label);
  assert.equal(labels.includes('Hidden Display'), false);
  assert.equal(labels.includes('Hidden Visibility'), false);
  assert.equal(labels.includes('Zero Opacity'), false);
  assert.equal(labels.includes('Zero Box'), false);
  assert.equal(labels.includes('Overlay Button'), false);

  const emailEl = snap.elements.find((e) => e.label === 'Work Email');
  assert.ok(emailEl);
  assert.equal(emailEl.ref, 'e1');
  assert.equal(emailEl.value, 'alice@example.com');
  // Business DOM must NOT be mutated with ref attributes
  assert.equal(emailInput.attributes.size, 3); // id, type, placeholder

  const pwdEl = snap.elements.find((e) => e.label === 'Account Password');
  assert.ok(pwdEl);
  assert.equal(pwdEl.type, 'password');
  assert.equal(pwdEl.value, '***');
  assert.equal(JSON.stringify(snap).includes('SuperSecret99!'), false);

  const selectEl = snap.elements.find((e) => e.tag === 'select');
  assert.ok(selectEl);
  assert.equal(selectEl.label, 'Leave Type');
  assert.equal(selectEl.value, 'opt_2');
  assert.equal(selectEl.options.length, 25);

  const tabEl = snap.elements.find((e) => e.role === 'tab');
  assert.ok(tabEl);
  assert.equal(tabEl.selected, true);

  const editorEl = snap.elements.find((e) => e.label === 'Notes');
  assert.ok(editorEl);
  assert.equal(editorEl.value, 'Hello notes');

  const cardEl = snap.elements.find((e) => e.label.startsWith('AAAA'));
  assert.ok(cardEl);
  assert.ok(cardEl.label.length <= 80);

  const btnEl = snap.elements.find((e) => e.label === 'Submit');
  assert.ok(btnEl);
  assert.equal(btnEl.disabled, true);

  const linkEl = snap.elements.find((e) => e.tag === 'a');
  assert.ok(linkEl);
  assert.equal(linkEl.href, '/history');

  const inputSubmitEl = snap.elements.find((e) => e.tag === 'input' && e.type === 'submit');
  assert.ok(inputSubmitEl);
  assert.equal(inputSubmitEl.label, '提交');
  assert.equal('value' in inputSubmitEl, false);

  const inputButtonEl = snap.elements.find((e) => e.tag === 'input' && e.type === 'button');
  assert.ok(inputButtonEl);
  assert.equal(inputButtonEl.label, '取消');
  assert.equal('value' in inputButtonEl, false);

  const inputResetEl = snap.elements.find((e) => e.tag === 'input' && e.type === 'reset');
  assert.ok(inputResetEl);
  assert.equal(inputResetEl.label, '重置');
  assert.equal('value' in inputResetEl, false);
});

test('Slice 2: ui.snapshot hard-caps serialized UTF-8 output at <= 12 KiB with truncated: true', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  for (let i = 0; i < 260; i++) {
    const btn = document.createElement('button');
    btn.textContent = `审批操作按钮_${i}_请假流程明细记录_${'中'.repeat(20)}`;
    document.body.appendChild(btn);
  }

  env.loadBridge();
  env.connect();

  const res = await env.callBridge('ui.snapshot', {}, { call_id: 'snap_big' });
  assert.equal(res.data.ok, true);
  const snap = res.data.data;
  const byteLen = Buffer.byteLength(JSON.stringify(snap), 'utf8');
  assert.equal(snap.truncated, true);
  assert.ok(byteLen <= 12288, `Expected snapshot <= 12288 bytes, got ${byteLen}`);
  assert.ok(snap.elements.length > 0 && snap.elements.length < 260);
});

test('Slice 3: ui.act click dispatches full pointer/mouse/focus sequence and auto-settles DOM mutations', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const btn = document.createElement('button');
  btn.textContent = 'Approve';
  btn.addEventListener('click', () => {
    setTimeout(() => {
      const doneAlert = document.createElement('div');
      doneAlert.setAttribute('role', 'alert');
      doneAlert.textContent = 'Approved!';
      document.body.appendChild(doneAlert);
    }, 30);
  });
  document.body.appendChild(btn);

  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  const snapRes = await env.callBridge('ui.snapshot', {}, { call_id: 's1' });
  const btnRef = snapRes.data.data.elements[0].ref;

  const actRes = await env.callBridge('ui.act', { action: 'click', ref: btnRef }, { call_id: 'a1' });
  assert.equal(actRes.data.ok, true);
  assert.equal(actRes.data.data.action, 'click');
  assert.equal(btn.scrolledIntoView, true);

  const eventTypes = btn.eventsLog.map((e) => e.type);
  for (const expected of ['pointerdown', 'mousedown', 'focus', 'pointerup', 'mouseup', 'click']) {
    assert.ok(eventTypes.includes(expected), `Expected ${expected} in ${eventTypes.join(',')}`);
  }
  assert.ok(
    actRes.data.data.snapshot.alerts.includes('Approved!'),
    'Post-action snapshot should include async DOM mutation after settle'
  );
});

test('Slice 3: ui.act type uses native prototype value setter for React/Vue inputs, supports clear/submit/contenteditable', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const input = document.createElement('input');
  input.setAttribute('aria-label', 'Title');
  input.value = 'Old';
  document.body.appendChild(input);

  const area = document.createElement('textarea');
  area.setAttribute('aria-label', 'Reason');
  area.value = 'Hello ';
  document.body.appendChild(area);

  const editor = document.createElement('div');
  editor.setAttribute('contenteditable', 'true');
  editor.setAttribute('aria-label', 'RichNote');
  editor.textContent = 'Init';
  document.body.appendChild(editor);

  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  const snap = (await env.callBridge('ui.snapshot', {}, { call_id: 's_type' })).data.data;
  const inputRef = snap.elements.find((e) => e.label === 'Title').ref;
  const areaRef = snap.elements.find((e) => e.label === 'Reason').ref;
  const editorRef = snap.elements.find((e) => e.label === 'RichNote').ref;

  // Replace with clear=true (default) + submit=true
  env.inputNativeSetterCalls.length = 0;
  const r1 = await env.callBridge(
    'ui.act',
    { action: 'type', ref: inputRef, value: 'Annual Leave', submit: true },
    { call_id: 't1' }
  );
  assert.equal(r1.data.ok, true);
  assert.equal(input.value, 'Annual Leave');
  assert.ok(env.inputNativeSetterCalls.some((c) => c.el === input && c.value === 'Annual Leave'));
  const inputEvents = input.eventsLog.map((e) => e.type);
  assert.ok(inputEvents.includes('input'));
  assert.ok(inputEvents.includes('change'));
  assert.ok(input.eventsLog.some((e) => e.type === 'keydown' && e.key === 'Enter'));
  assert.ok(input.eventsLog.some((e) => e.type === 'keyup' && e.key === 'Enter'));

  // Append to textarea with clear=false
  env.textareaNativeSetterCalls.length = 0;
  const r2 = await env.callBridge(
    'ui.act',
    { action: 'type', ref: areaRef, value: 'World', clear: false },
    { call_id: 't2' }
  );
  assert.equal(r2.data.ok, true);
  assert.equal(area.value, 'Hello World');
  assert.ok(env.textareaNativeSetterCalls.some((c) => c.el === area && c.value === 'Hello World'));

  // Contenteditable update
  const r3 = await env.callBridge(
    'ui.act',
    { action: 'type', ref: editorRef, value: 'Updated rich text' },
    { call_id: 't3' }
  );
  assert.equal(r3.data.ok, true);
  assert.equal(editor.textContent, 'Updated rich text');
});

test('Slice 3: ui.act select supports native <select> and custom ARIA/AntD/ElementUI dropdowns', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const nativeSelect = document.createElement('select');
  nativeSelect.setAttribute('aria-label', 'Category');
  for (const [v, label] of [
    ['sick', 'Sick Leave'],
    ['annual', 'Annual Leave'],
  ]) {
    const opt = document.createElement('option');
    opt.value = v;
    opt.textContent = label;
    nativeSelect.appendChild(opt);
  }
  nativeSelect.value = 'sick';
  document.body.appendChild(nativeSelect);

  // Custom AntD-like combobox that spawns dropdown options on click
  let selectedCustom = '';
  const combobox = document.createElement('div');
  combobox.setAttribute('role', 'combobox');
  combobox.setAttribute('aria-label', 'Approver');
  combobox.addEventListener('click', () => {
    const opt1 = document.createElement('div');
    opt1.className = 'ant-select-item-option';
    opt1.setAttribute('role', 'option');
    opt1.textContent = 'Alice';
    opt1.addEventListener('click', () => {
      selectedCustom = 'Alice';
      combobox.textContent = 'Alice';
    });
    const opt2 = document.createElement('div');
    opt2.className = 'ant-select-item-option';
    opt2.setAttribute('role', 'option');
    opt2.textContent = 'Bob';
    opt2.addEventListener('click', () => {
      selectedCustom = 'Bob';
      combobox.textContent = 'Bob';
    });
    document.body.appendChild(opt1);
    document.body.appendChild(opt2);
  });
  document.body.appendChild(combobox);

  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  const snap = (await env.callBridge('ui.snapshot', {}, { call_id: 's_sel' })).data.data;
  const nativeRef = snap.elements.find((e) => e.label === 'Category').ref;
  const customRef = snap.elements.find((e) => e.label === 'Approver').ref;

  // Match native <select> by visible option label
  env.selectNativeSetterCalls.length = 0;
  const r1 = await env.callBridge(
    'ui.act',
    { action: 'select', ref: nativeRef, value: 'Annual Leave' },
    { call_id: 'sel_1' }
  );
  assert.equal(r1.data.ok, true);
  assert.equal(nativeSelect.value, 'annual');
  assert.ok(env.selectNativeSetterCalls.some((c) => c.el === nativeSelect && c.value === 'annual'));
  assert.ok(nativeSelect.eventsLog.some((e) => e.type === 'change'));

  // Match custom ARIA/AntD dropdown option
  const r2 = await env.callBridge(
    'ui.act',
    { action: 'select', ref: customRef, value: 'Bob' },
    { call_id: 'sel_2' }
  );
  assert.equal(r2.data.ok, true);
  assert.equal(selectedCustom, 'Bob');
});

test('Slice 3: ui.act hover, scroll, press_key, wait (ms and text), and stale_ref recovery', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const card = document.createElement('div');
  card.setAttribute('tabindex', '0');
  card.setAttribute('aria-label', 'Scrollable Card');
  document.body.appendChild(card);

  const ephemeralBtn = document.createElement('button');
  ephemeralBtn.textContent = 'Disappearing Button';
  document.body.appendChild(ephemeralBtn);

  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  const snap = (await env.callBridge('ui.snapshot', {}, { call_id: 's_misc' })).data.data;
  const cardRef = snap.elements.find((e) => e.label === 'Scrollable Card').ref;
  const btnRef = snap.elements.find((e) => e.label === 'Disappearing Button').ref;

  // Hover
  const hRes = await env.callBridge('ui.act', { action: 'hover', ref: cardRef }, { call_id: 'hov_1' });
  assert.equal(hRes.data.ok, true);
  assert.ok(card.eventsLog.some((e) => e.type === 'mouseover'));
  assert.ok(card.eventsLog.some((e) => e.type === 'mouseenter'));

  // Scroll window and container
  const scWin = await env.callBridge('ui.act', { action: 'scroll', direction: 'down', amount: 300 }, { call_id: 'sc_1' });
  assert.equal(scWin.data.ok, true);
  assert.equal(env.windowScroll.y, 300);

  const scRef = await env.callBridge('ui.act', { action: 'scroll', ref: cardRef, direction: 'down', amount: 150 }, { call_id: 'sc_2' });
  assert.equal(scRef.data.ok, true);
  assert.equal(card.scrollTop, 150);

  // Press key
  const pkRes = await env.callBridge('ui.act', { action: 'press_key', ref: cardRef, key: 'Escape' }, { call_id: 'pk_1' });
  assert.equal(pkRes.data.ok, true);
  assert.ok(card.eventsLog.some((e) => e.type === 'keydown' && e.key === 'Escape'));
  assert.ok(card.eventsLog.some((e) => e.type === 'keyup' && e.key === 'Escape'));

  // Wait for text via MutationObserver
  setTimeout(() => {
    const banner = document.createElement('div');
    banner.textContent = 'Sync Complete';
    document.body.appendChild(banner);
  }, 40);
  const wtRes = await env.callBridge(
    'ui.act',
    { action: 'wait', text: 'Sync Complete', timeout_ms: 1000 },
    { call_id: 'wt_1' }
  );
  assert.equal(wtRes.data.ok, true);

  // Wait for text timeout returns wait_timeout + fresh snapshot
  const wtTimeoutRes = await env.callBridge(
    'ui.act',
    { action: 'wait', text: 'Never Appears', timeout_ms: 60 },
    { call_id: 'wt_timeout' }
  );
  assert.equal(wtTimeoutRes.data.ok, false);
  assert.equal(wtTimeoutRes.data.error.code, 'wait_timeout');
  assert.ok(wtTimeoutRes.data.data && wtTimeoutRes.data.data.snapshot);

  // Stale ref (detached node) -> returns stale_ref + fresh snapshot
  ephemeralBtn.remove();
  const staleRes = await env.callBridge('ui.act', { action: 'click', ref: btnRef }, { call_id: 'stale_1' });
  assert.equal(staleRes.data.ok, false);
  assert.equal(staleRes.data.error.code, 'stale_ref');
  assert.ok(staleRes.data.data && staleRes.data.data.snapshot);
  assert.equal(
    staleRes.data.data.snapshot.elements.some((e) => e.label === 'Disappearing Button'),
    false
  );
});

test('Slice 4: ui.diagnostics captures errors and sanitized fetch/XHR failures in a 20-entry ring buffer without leaking secrets', async () => {
  const env = createBrowserEnv({
    config: { allowedOrigins: [VALID_ORIGIN] },
    fetchImpl: async (input) => {
      const urlStr = typeof input === 'string' ? input : input.url;
      if (urlStr.includes('/ok')) {
        return {
          status: 200,
          ok: true,
          headers: { get: () => 'application/json' },
          clone() {
            return { text: async () => '{"ok":true}' };
          },
        };
      }
      if (urlStr.includes('/network-fail')) {
        throw new Error('Failed to fetch: connection reset');
      }
      return {
        status: 422,
        ok: false,
        headers: { get: () => 'application/json' },
        clone() {
          return { text: async () => 'E'.repeat(450) };
        },
      };
    },
  });

  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  // 1. window error event
  env.emitWindowEvent('error', {
    message: 'Uncaught ReferenceError: foo is not defined',
    filename: 'https://demo.app.example.test/assets/app.js?sig=SECRET_SIG',
    lineno: 42,
    colno: 7,
  });

  // 2. unhandledrejection
  env.emitWindowEvent('unhandledrejection', {
    reason: new Error('Promise boom'),
  });

  // 3. console.error (must still invoke original console.error)
  env.sandbox.console.error('Console failure', { code: 500 });
  assert.equal(env.consoleErrors.length, 1);

  // 4. fetch 200 (must NOT be recorded)
  await env.sandbox.fetch('https://demo.app.example.test/api/ok?token=SHOULD_NOT_RECORD', {
    method: 'GET',
    headers: { Authorization: 'Bearer SUPER_SECRET_TOKEN', Cookie: 'sid=SECRET_COOKIE' },
  });

  // 5. fetch 422 with sensitive query + headers -> sanitized
  await env.sandbox.fetch('https://demo.app.example.test/api/leave/submit?token=QUERY_SECRET_123', {
    method: 'post',
    headers: { Authorization: 'Bearer HEADER_SECRET_456', Cookie: 'sid=COOKIE_SECRET_789' },
  });

  // 6. fetch network error
  await assert.rejects(() =>
    env.sandbox.fetch('https://demo.app.example.test/api/network-fail?api_key=NET_SECRET')
  );

  // 7. XHR 500 with sensitive query + headers -> sanitized
  const xhr = new env.sandbox.XMLHttpRequest();
  xhr.open('DELETE', 'https://demo.app.example.test/api/items/9?access_token=XHR_SECRET');
  xhr.setRequestHeader('Authorization', 'Bearer XHR_BEARER_SECRET');
  xhr.send();
  xhr._complete(500, 'Internal Server Error: ' + 'X'.repeat(400));

  // Allow async response.clone().text() microtasks to settle
  await new Promise((r) => setTimeout(r, 20));

  const diagRes = await env.callBridge('ui.diagnostics', {}, { call_id: 'diag_1' });
  assert.equal(diagRes.data.ok, true);
  const { entries } = diagRes.data.data;
  const serialized = JSON.stringify(entries);

  assert.equal(entries.length, 6);
  assert.equal(serialized.includes('SECRET'), false, 'Diagnostics must never leak query/header/cookie secrets');

  const fetch422 = entries.find((e) => e.kind === 'fetch' && e.status === 422);
  assert.ok(fetch422);
  assert.equal(fetch422.method, 'POST');
  assert.equal(fetch422.pathname, '/api/leave/submit');
  assert.equal(fetch422.body.length, 300);
  assert.equal('headers' in fetch422, false);

  const fetchNet = entries.find((e) => e.kind === 'fetch' && e.status === 0);
  assert.ok(fetchNet);
  assert.equal(fetchNet.pathname, '/api/network-fail');

  const xhr500 = entries.find((e) => e.kind === 'xhr' && e.status === 500);
  assert.ok(xhr500);
  assert.equal(xhr500.method, 'DELETE');
  assert.equal(xhr500.pathname, '/api/items/9');
  assert.ok(xhr500.body.length <= 300);

  // 8. Ring buffer strictly retains last 20 entries
  for (let i = 1; i <= 25; i++) {
    env.sandbox.console.error(`ring-entry-${i}`);
  }
  const diagRes2 = await env.callBridge('ui.diagnostics', {}, { call_id: 'diag_2' });
  assert.equal(diagRes2.data.data.entries.length, 20);
  assert.equal(diagRes2.data.data.entries[0].message, 'ring-entry-6');
  assert.equal(diagRes2.data.data.entries[19].message, 'ring-entry-25');
});

test('Slice 4: ui.diagnostics serializes XHR responseType="json" error bodies with 300-char cap and handles stringify failure safely', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  // 1. Standard JSON error object
  const xhrJson = new env.sandbox.XMLHttpRequest();
  xhrJson.responseType = 'json';
  xhrJson.open('POST', 'https://demo.app.example.test/api/forms/submit?secret=HIDE');
  xhrJson.send();
  xhrJson._complete(400, { code: 'validation_error', message: 'Email is required', field: 'email' });

  // 2. Oversized JSON error object (>300 chars) -> truncated to 300
  const xhrBigJson = new env.sandbox.XMLHttpRequest();
  xhrBigJson.responseType = 'json';
  xhrBigJson.open('PUT', 'https://demo.app.example.test/api/forms/big');
  xhrBigJson.send();
  xhrBigJson._complete(422, { detail: 'Y'.repeat(500) });

  // 3. Unserializable circular JSON object -> safely falls back to empty body without throwing
  const circular = { code: 'loop' };
  circular.self = circular;
  const xhrCirc = new env.sandbox.XMLHttpRequest();
  xhrCirc.responseType = 'json';
  xhrCirc.open('PATCH', 'https://demo.app.example.test/api/forms/circular');
  xhrCirc.send();
  xhrCirc._complete(500, circular);

  const diagRes = await env.callBridge('ui.diagnostics', {}, { call_id: 'diag_xhr_json' });
  assert.equal(diagRes.data.ok, true);
  const { entries } = diagRes.data.data;
  assert.equal(entries.length, 3);

  const e1 = entries.find((e) => e.pathname === '/api/forms/submit');
  assert.ok(e1);
  assert.equal(e1.status, 400);
  assert.equal(e1.body, '{"code":"validation_error","message":"Email is required","field":"email"}');

  const e2 = entries.find((e) => e.pathname === '/api/forms/big');
  assert.ok(e2);
  assert.equal(e2.status, 422);
  assert.equal(e2.body.length, 300);
  assert.ok(e2.body.startsWith('{"detail":"YYYY'));

  const e3 = entries.find((e) => e.pathname === '/api/forms/circular');
  assert.ok(e3);
  assert.equal(e3.status, 500);
  assert.equal(e3.body, '');
});

test('Slice 5: visual overlay mounts in ShadowRoot (pointer-events: none, max z-index), respects smooth vs fast via bridge.config, and stays hidden from snapshot', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const btn = document.createElement('button');
  btn.textContent = 'Save';
  document.body.appendChild(btn);

  env.loadBridge();
  env.connect({ motion_mode: 'smooth' });

  const snap = (await env.callBridge('ui.snapshot', {}, { call_id: 'ov_s1' })).data.data;
  const btnRef = snap.elements[0].ref;

  // Smooth mode: should glide ~300ms before completing click
  const tSmoothStart = Date.now();
  const smoothRes = await env.callBridge('ui.act', { action: 'click', ref: btnRef }, { call_id: 'ov_smooth' });
  const smoothElapsed = Date.now() - tSmoothStart;
  assert.equal(smoothRes.data.ok, true);
  assert.ok(smoothElapsed >= 250, `Expected smooth click >= 250ms (cursor glide), got ${smoothElapsed}ms`);

  const host = document.getElementById('__artifact_ui_bridge_root');
  assert.ok(host, 'Overlay host #__artifact_ui_bridge_root should exist');
  assert.equal(host.getAttribute('data-artifact-ui-bridge-overlay'), 'true');
  assert.equal(host.style.pointerEvents, 'none');
  assert.equal(String(host.style.zIndex), '2147483647');
  assert.ok(host.shadowRoot, 'Overlay should mount inside a ShadowRoot');

  // Switch live to fast mode via bridge.config (no re-handshake)
  env.sendFromParent({
    protocol: PROTOCOL,
    type: 'bridge.config',
    nonce: VALID_NONCE,
    motion_mode: 'fast',
  });

  const tFastStart = Date.now();
  const fastRes = await env.callBridge('ui.act', { action: 'click', ref: btnRef }, { call_id: 'ov_fast' });
  const fastElapsed = Date.now() - tFastStart;
  assert.equal(fastRes.data.ok, true);
  // Fast mode has 0ms glide delay (only ~180ms settle window), clearly faster than smooth (~480ms+)
  assert.ok(fastElapsed < smoothElapsed - 150, `Expected fast (${fastElapsed}ms) significantly faster than smooth (${smoothElapsed}ms)`);

  // Overlay must never leak into subsequent snapshot
  assert.equal(
    fastRes.data.data.snapshot.elements.some((e) => e.label && e.label.includes('点击')),
    false
  );
});

test('Slice 5: smooth click ripple resets scale(0.3) and opacity before animating to scale(1.35) on every click', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const btn = document.createElement('button');
  btn.textContent = 'Trigger';
  document.body.appendChild(btn);

  env.loadBridge();
  env.connect({ motion_mode: 'smooth' });

  const snap = (await env.callBridge('ui.snapshot', {}, { call_id: 'rip_s1' })).data.data;
  const btnRef = snap.elements[0].ref;

  // First click
  const r1 = await env.callBridge('ui.act', { action: 'click', ref: btnRef }, { call_id: 'rip_1' });
  assert.equal(r1.data.ok, true);

  const host = document.getElementById('__artifact_ui_bridge_root');
  assert.ok(host && host.shadowRoot);
  const ripple = host.shadowRoot.querySelector('.aub-ripple');
  assert.ok(ripple, 'Expected .aub-ripple element inside overlay ShadowRoot');

  const assertRippleAnimated = (writes, clickLabel) => {
    const transforms = writes.filter((w) => w.prop === 'transform').map((w) => w.value);
    const resetIdx = transforms.indexOf('scale(0.3)');
    const expandIdx = transforms.indexOf('scale(1.35)', resetIdx + 1);
    assert.ok(
      resetIdx >= 0 && expandIdx > resetIdx,
      `${clickLabel}: expected ripple transform scale(0.3) -> scale(1.35), got ${JSON.stringify(transforms)}`
    );
    const opacities = writes.filter((w) => w.prop === 'opacity').map((w) => w.value);
    assert.ok(
      opacities.includes('0.9'),
      `${clickLabel}: expected ripple opacity reset to 0.9, got ${JSON.stringify(opacities)}`
    );
  };

  assertRippleAnimated(ripple.styleWrites, 'click #1');

  // Second click must re-reset and re-trigger the ripple animation cleanly
  ripple.styleWrites.length = 0;
  const r2 = await env.callBridge('ui.act', { action: 'click', ref: btnRef }, { call_id: 'rip_2' });
  assert.equal(r2.data.ok, true);
  assertRippleAnimated(ripple.styleWrites, 'click #2');
});

test('Slice 5: bridge.abort cancels in-flight action immediately and hides overlay', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const btn = document.createElement('button');
  btn.textContent = 'Run';
  document.body.appendChild(btn);

  env.loadBridge();
  env.connect({ motion_mode: 'smooth' });

  const start = Date.now();
  const pending = env.callBridge('ui.act', { action: 'wait', ms: 5000 }, { call_id: 'abort_1' });

  await new Promise((r) => setTimeout(r, 30));
  env.sendFromParent({
    protocol: PROTOCOL,
    type: 'bridge.abort',
    nonce: VALID_NONCE,
    reason: 'user_takeover',
  });

  const res = await pending;
  const elapsed = Date.now() - start;
  assert.equal(res.data.ok, false);
  assert.equal(res.data.error.code, 'aborted');
  assert.ok(elapsed < 500, `Expected immediate abort (<500ms), got ${elapsed}ms`);
});

test('Slice 5: trusted pointerdown/keydown triggers immediate user_takeover abort while synthetic events do not', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;

  const btn = document.createElement('button');
  btn.textContent = 'Submit';
  document.body.appendChild(btn);

  env.loadBridge();
  env.connect({ motion_mode: 'smooth' });

  // 1. Untrusted synthetic pointerdown must NOT abort
  const waitShort = env.callBridge('ui.act', { action: 'wait', ms: 120 }, { call_id: 'syn_1' });
  await new Promise((r) => setTimeout(r, 20));
  env.emitWindowEvent('pointerdown', new env.FakePointerEvent('pointerdown', { isTrusted: false }));
  const synRes = await waitShort;
  assert.equal(synRes.data.ok, true);

  // 2. Trusted pointerdown MUST abort and emit bridge.state_changed { event: "user_takeover" }
  const beforeMsgs = env.postedMessages.length;
  const pendingPtr = env.callBridge('ui.act', { action: 'wait', ms: 5000 }, { call_id: 'takeover_ptr' });
  await new Promise((r) => setTimeout(r, 30));
  env.emitWindowEvent('pointerdown', new env.FakePointerEvent('pointerdown', { isTrusted: true }));

  const ptrRes = await pendingPtr;
  assert.equal(ptrRes.data.ok, false);
  assert.equal(ptrRes.data.error.code, 'aborted');

  const takeoverEvent = env.postedMessages
    .slice(beforeMsgs)
    .find((m) => m.data.type === 'bridge.state_changed' && m.data.event === 'user_takeover');
  assert.ok(takeoverEvent, 'Expected bridge.state_changed { event: "user_takeover" }');
  assert.equal(takeoverEvent.targetOrigin, VALID_ORIGIN);
  assert.equal(takeoverEvent.data.nonce, VALID_NONCE);

  // 3. Trusted keydown MUST also abort and emit user_takeover
  const beforeKeyMsgs = env.postedMessages.length;
  const pendingKey = env.callBridge('ui.act', { action: 'wait', ms: 5000 }, { call_id: 'takeover_key' });
  await new Promise((r) => setTimeout(r, 30));
  env.emitWindowEvent('keydown', new env.FakeKeyboardEvent('keydown', { key: 'Escape', isTrusted: true }));

  const keyRes = await pendingKey;
  assert.equal(keyRes.data.ok, false);
  assert.equal(keyRes.data.error.code, 'aborted');
  const keyTakeover = env.postedMessages
    .slice(beforeKeyMsgs)
    .find((m) => m.data.type === 'bridge.state_changed' && m.data.event === 'user_takeover');
  assert.ok(keyTakeover);
});

test('Slice 5: SPA history.pushState, popstate, and hashchange emit bridge.state_changed navigation events', () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  env.loadBridge();
  env.connect();

  const before = env.postedMessages.length;
  env.sandbox.history.pushState({}, '', '/requests/42');
  const navMsgs = env.postedMessages
    .slice(before)
    .filter((m) => m.data.type === 'bridge.state_changed' && m.data.event === 'navigation');
  assert.equal(navMsgs.length, 1);
  assert.equal(navMsgs[0].targetOrigin, VALID_ORIGIN);
  assert.equal(navMsgs[0].data.nonce, VALID_NONCE);
  assert.ok(navMsgs[0].data.url.endsWith('/requests/42'));

  env.sandbox.location.href = 'https://demo.app.example.test/requests/42#comments';
  env.emitWindowEvent('hashchange', {});
  const navMsgs2 = env.postedMessages
    .slice(before)
    .filter((m) => m.data.type === 'bridge.state_changed' && m.data.event === 'navigation');
  assert.equal(navMsgs2.length, 2);
  assert.ok(navMsgs2[1].data.url.endsWith('#comments'));
});

test('Slice 2b: custom ARIA combobox with aria-label exposes current visible text as value and aria-expanded state', async () => {
  const env = createBrowserEnv({ config: { allowedOrigins: [VALID_ORIGIN] } });
  const { document } = env;
  const combo = document.createElement('button');
  combo.setAttribute('role', 'combobox');
  combo.setAttribute('aria-label', '紧急程度');
  combo.setAttribute('aria-expanded', 'false');
  combo.textContent = '常规';
  document.body.appendChild(combo);

  const menu = document.createElement('div');
  menu.setAttribute('role', 'listbox');
  menu.style.display = 'none';
  const optNormal = document.createElement('div');
  optNormal.setAttribute('role', 'option');
  optNormal.textContent = '常规';
  const optUrgent = document.createElement('div');
  optUrgent.setAttribute('role', 'option');
  optUrgent.textContent = '加急';
  menu.appendChild(optNormal);
  menu.appendChild(optUrgent);
  document.body.appendChild(menu);

  combo.addEventListener('click', () => {
    const opening = menu.style.display === 'none';
    menu.style.display = opening ? 'block' : 'none';
    combo.setAttribute('aria-expanded', String(opening));
  });
  optUrgent.addEventListener('click', () => {
    combo.textContent = '加急';
    menu.style.display = 'none';
    combo.setAttribute('aria-expanded', 'false');
  });

  env.loadBridge();
  env.connect({ motion_mode: 'fast' });

  const snap1 = await env.callBridge('ui.snapshot', {}, { call_id: 'combo_snap_1' });
  assert.equal(snap1.data.ok, true);
  assert.equal(snap1.data.data.elements[0].label, '紧急程度');
  assert.equal(snap1.data.data.elements[0].value, '常规');
  assert.equal(snap1.data.data.elements[0].expanded, false);

  const actRes = await env.callBridge('ui.act', { action: 'select', ref: 'e1', value: '加急' }, { call_id: 'combo_act_1' });
  assert.equal(actRes.data.ok, true);
  const comboAfter = actRes.data.data.snapshot.elements.find((e) => e.role === 'combobox');
  assert.equal(comboAfter.label, '紧急程度');
  assert.equal(comboAfter.value, '加急');
  assert.equal(comboAfter.expanded, false);
});
