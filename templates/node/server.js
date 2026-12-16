import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";

const PORT = Number(process.env.PORT || 8080);
const DATA_DIR = path.resolve(process.env.DATA_DIR || "./data");
const USERS_DIR = path.join(DATA_DIR, "users");
const APP_ID = process.env.APP_ID || "";
const PLATFORM_API_URL = (process.env.PLATFORM_API_URL || "").replace(/\/+$/, "");
const PLATFORM_API_TOKEN = process.env.PLATFORM_API_TOKEN || "";

fs.mkdirSync(USERS_DIR, { recursive: true });

function safeUserFile(userId) {
  const prefix = userId.replace(/[^a-zA-Z0-9_-]/g, "_").slice(0, 24) || "user";
  const digest = crypto.createHash("sha256").update(userId).digest("hex").slice(0, 16);
  const resolved = path.resolve(USERS_DIR, `${prefix}_${digest}.json`);
  if (!resolved.startsWith(USERS_DIR + path.sep)) {
    throw new Error("invalid user storage path");
  }
  return resolved;
}

function readNotes(userId) {
  const filePath = safeUserFile(userId);
  if (!fs.existsSync(filePath)) {
    return [];
  }
  try {
    const parsed = JSON.parse(fs.readFileSync(filePath, "utf8"));
    return Array.isArray(parsed.notes) ? parsed.notes : [];
  } catch {
    return [];
  }
}

function writeNotes(userId, notes) {
  const filePath = safeUserFile(userId);
  const tmpPath = `${filePath}.${crypto.randomBytes(6).toString("hex")}.tmp`;
  fs.writeFileSync(tmpPath, JSON.stringify({ user_id: userId, notes }, null, 2), "utf8");
  fs.renameSync(tmpPath, filePath);
}

function sendJSON(res, status, payload) {
  const body = JSON.stringify(payload);
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Content-Length": Buffer.byteLength(body),
  });
  res.end(body);
}

function readBodyJSON(req, maxBytes = 1024 * 1024) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let total = 0;
    req.on("data", (chunk) => {
      total += chunk.length;
      if (total > maxBytes) {
        reject(new Error("request body too large"));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => {
      const raw = Buffer.concat(chunks).toString("utf8").trim();
      if (!raw) {
        resolve({});
        return;
      }
      try {
        resolve(JSON.parse(raw));
      } catch {
        reject(new Error("invalid JSON request body"));
      }
    });
    req.on("error", reject);
  });
}

function getVisitorUserId(req) {
  const val = req.headers["x-catsco-user-id"];
  return typeof val === "string" ? val.trim() : "";
}

const INDEX_HTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Node Notes Artifact</title>
  <style>
    :root { --bg:#fafafa; --surface:#fff; --border:#e5e7eb; --text:#111827; --muted:#6b7280; }
    * { box-sizing:border-box; }
    body { margin:0; background:var(--bg); color:var(--text); font-family:-apple-system,BlinkMacSystemFont,"Inter","Segoe UI",sans-serif; padding:40px 20px; }
    .card { max-width:620px; margin:0 auto; background:var(--surface); border:1px solid var(--border); border-radius:10px; padding:24px; }
    h1 { margin:0 0 6px; font-size:20px; }
    p { margin:0 0 16px; color:var(--muted); font-size:14px; }
    form { display:flex; gap:8px; margin-bottom:14px; }
    input { flex:1; border:1px solid #d1d5db; border-radius:6px; padding:8px 10px; font:inherit; }
    button { border:1px solid #111827; background:#111827; color:#fff; border-radius:6px; padding:8px 14px; font:inherit; cursor:pointer; }
    button.secondary { background:#fff; color:#111827; border-color:#d1d5db; }
    ul { list-style:none; padding:0; margin:0; display:flex; flex-direction:column; gap:8px; }
    li { border:1px solid var(--border); border-radius:6px; padding:10px 12px; font-size:14px; }
    .status { font-size:13px; color:var(--muted); margin-top:12px; }
  </style>
</head>
<body>
  <main class="card">
    <h1>Node Notes Artifact</h1>
    <p>Dynamic Node.js Artifact persisting per-Visitor notes under <code style="font-family:monospace">DATA_DIR</code>.</p>
    <form id="note-form">
      <input id="note-text" placeholder="Write a personal note..." required>
      <button type="submit">Save</button>
    </form>
    <div style="margin-bottom:16px">
      <button id="trigger-btn" type="button" class="secondary">Trigger Agent Summary</button>
    </div>
    <ul id="notes"></ul>
    <div id="status" class="status"></div>
  </main>
  <script>
    const statusEl = document.getElementById("status");
    const notesEl = document.getElementById("notes");
    async function refresh() {
      const r = await fetch("/api/notes");
      if (r.status === 401) {
        statusEl.textContent = "Sign in to view and save personal notes.";
        return;
      }
      const data = await r.json();
      notesEl.innerHTML = "";
      (data.notes || []).forEach((n) => {
        const li = document.createElement("li");
        li.textContent = n.text;
        notesEl.appendChild(li);
      });
      statusEl.textContent = "Signed in as " + data.user_id + " (" + (data.notes || []).length + " notes)";
    }
    document.getElementById("note-form").addEventListener("submit", async (e) => {
      e.preventDefault();
      const input = document.getElementById("note-text");
      const r = await fetch("/api/notes", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text: input.value.trim() }),
      });
      if (!r.ok) {
        const err = await r.json().catch(() => ({}));
        statusEl.textContent = err.error || "Failed to save note";
        return;
      }
      input.value = "";
      refresh();
    });
    document.getElementById("trigger-btn").addEventListener("click", async () => {
      const r = await fetch("/api/trigger", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ message: "Please review my saved notes." }),
      });
      const data = await r.json().catch(() => ({}));
      statusEl.textContent = r.ok ? "Injected message: " + data.message_id : (data.error || data.code || "Trigger failed");
    });
    refresh();
  </script>
</body>
</html>`;

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url || "/", `http://${req.headers.host || "localhost"}`);

  if (req.method === "GET" && url.pathname === "/healthz") {
    return sendJSON(res, 200, { status: "ok", app_id: APP_ID, runtime: "node" });
  }

  if (req.method === "GET" && (url.pathname === "/" || url.pathname === "/index.html")) {
    res.writeHead(200, {
      "Content-Type": "text/html; charset=utf-8",
      "Content-Length": Buffer.byteLength(INDEX_HTML),
    });
    return res.end(INDEX_HTML);
  }

  if (req.method === "GET" && url.pathname === "/api/notes") {
    const userId = getVisitorUserId(req);
    if (!userId) {
      return sendJSON(res, 401, { code: "authentication_required", error: "sign in required" });
    }
    return sendJSON(res, 200, { user_id: userId, notes: readNotes(userId) });
  }

  if (req.method === "POST" && url.pathname === "/api/notes") {
    const userId = getVisitorUserId(req);
    if (!userId) {
      return sendJSON(res, 401, { code: "authentication_required", error: "sign in required" });
    }
    let body;
    try {
      body = await readBodyJSON(req);
    } catch (err) {
      return sendJSON(res, 400, { code: "invalid_request", error: err.message });
    }
    const text = typeof body.text === "string" ? body.text.trim() : "";
    if (!text) {
      return sendJSON(res, 400, { code: "invalid_input", error: "text is required" });
    }
    const notes = readNotes(userId);
    const note = {
      id: `note_${crypto.randomUUID()}`,
      text,
      created_at: new Date().toISOString(),
    };
    notes.push(note);
    writeNotes(userId, notes);
    return sendJSON(res, 201, { note, count: notes.length });
  }

  if (req.method === "POST" && url.pathname === "/api/trigger") {
    const userId = getVisitorUserId(req);
    if (!userId) {
      return sendJSON(res, 401, { code: "authentication_required", error: "sign in required" });
    }
    if (!PLATFORM_API_URL) {
      return sendJSON(res, 503, { code: "platform_api_unconfigured", error: "PLATFORM_API_URL is not configured" });
    }
    let body;
    try {
      body = await readBodyJSON(req);
    } catch (err) {
      return sendJSON(res, 400, { code: "invalid_request", error: err.message });
    }
    const message = typeof body.message === "string" ? body.message.trim() : "";
    if (!message) {
      return sendJSON(res, 400, { code: "invalid_input", error: "message is required" });
    }

    const headers = { "Content-Type": "application/json" };
    if (PLATFORM_API_TOKEN) {
      headers.Authorization = `Bearer ${PLATFORM_API_TOKEN}`;
    }

    const payload = {
      user_id: userId,
      message,
      idempotency_key: (typeof body.idempotency_key === "string" && body.idempotency_key.trim()) || crypto.randomUUID(),
    };
    if (typeof body.session_id === "string" && body.session_id.trim()) {
      payload.session_id = body.session_id.trim();
    }

    try {
      const upstream = await fetch(`${PLATFORM_API_URL}/sessions/inject`, {
        method: "POST",
        headers,
        body: JSON.stringify(payload),
      });
      const text = await upstream.text();
      let parsed = {};
      try {
        parsed = text ? JSON.parse(text) : {};
      } catch {
        parsed = { raw: text };
      }
      return sendJSON(res, upstream.status, parsed);
    } catch (err) {
      return sendJSON(res, 502, { code: "platform_api_error", error: err.message });
    }
  }

  return sendJSON(res, 404, { code: "not_found", error: "route not found" });
});

server.listen(PORT, "0.0.0.0", () => {
  console.log(`node starter listening on :${PORT} (app_id=${APP_ID}, data_dir=${DATA_DIR})`);
});
