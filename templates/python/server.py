import datetime
import hashlib
import json
import os
import re
import threading
import urllib.error
import urllib.request
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlparse

PORT = int(os.environ.get("PORT", "8080"))
DATA_DIR = Path(os.environ.get("DATA_DIR", "./data")).resolve()
USERS_DIR = (DATA_DIR / "users").resolve()
APP_ID = os.environ.get("APP_ID", "")
PLATFORM_API_URL = os.environ.get("PLATFORM_API_URL", "").rstrip("/")
PLATFORM_API_TOKEN = os.environ.get("PLATFORM_API_TOKEN", "")

USERS_DIR.mkdir(parents=True, exist_ok=True)
STORAGE_LOCK = threading.Lock()

INDEX_HTML = """<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Python Notes Artifact</title>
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
    <h1>Python Notes Artifact</h1>
    <p>Dynamic Python 3 Artifact persisting per-Visitor notes under <code style="font-family:monospace">DATA_DIR</code>.</p>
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
</html>"""


def safe_user_file(user_id: str) -> Path:
    prefix = re.sub(r"[^a-zA-Z0-9_-]", "_", user_id)[:24] or "user"
    digest = hashlib.sha256(user_id.encode("utf-8")).hexdigest()[:16]
    target = (USERS_DIR / f"{prefix}_{digest}.json").resolve()
    target.relative_to(USERS_DIR)  # raises ValueError if outside USERS_DIR
    return target


def read_notes(user_id: str) -> list:
    path = safe_user_file(user_id)
    if not path.exists():
        return []
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        notes = data.get("notes", [])
        return notes if isinstance(notes, list) else []
    except Exception:
        return []


def write_notes(user_id: str, notes: list) -> None:
    path = safe_user_file(user_id)
    tmp = path.with_name(f"{path.name}.{uuid.uuid4().hex[:8]}.tmp")
    tmp.write_text(json.dumps({"user_id": user_id, "notes": notes}, indent=2), encoding="utf-8")
    os.replace(tmp, path)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, format: str, *args) -> None:
        return

    def _send_json(self, status: int, payload: dict) -> None:
        raw = json.dumps(payload).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _read_json_body(self) -> dict:
        length = int(self.headers.get("Content-Length", "0") or "0")
        if length <= 0:
            return {}
        if length > 1024 * 1024:
            raise ValueError("request body too large")
        raw = self.rfile.read(length).decode("utf-8").strip()
        if not raw:
            return {}
        data = json.loads(raw)
        if not isinstance(data, dict):
            raise ValueError("JSON object expected")
        return data

    def _visitor_user_id(self) -> str:
        return (self.headers.get("X-Catsco-User-Id") or "").strip()

    def do_GET(self) -> None:
        parsed = urlparse(self.path)
        if parsed.path == "/healthz":
            self._send_json(200, {"status": "ok", "app_id": APP_ID, "runtime": "python"})
            return

        if parsed.path in ("/", "/index.html"):
            raw = INDEX_HTML.encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
            return

        if parsed.path == "/api/notes":
            user_id = self._visitor_user_id()
            if not user_id:
                self._send_json(401, {"code": "authentication_required", "error": "sign in required"})
                return
            with STORAGE_LOCK:
                notes = read_notes(user_id)
            self._send_json(200, {"user_id": user_id, "notes": notes})
            return

        self._send_json(404, {"code": "not_found", "error": "route not found"})

    def do_POST(self) -> None:
        parsed = urlparse(self.path)
        if parsed.path == "/api/notes":
            user_id = self._visitor_user_id()
            if not user_id:
                self._send_json(401, {"code": "authentication_required", "error": "sign in required"})
                return
            try:
                body = self._read_json_body()
            except Exception as exc:
                self._send_json(400, {"code": "invalid_request", "error": str(exc)})
                return
            text = str(body.get("text", "")).strip()
            if not text:
                self._send_json(400, {"code": "invalid_input", "error": "text is required"})
                return
            note = {
                "id": f"note_{uuid.uuid4()}",
                "text": text,
                "created_at": datetime.datetime.now(datetime.timezone.utc).isoformat(),
            }
            with STORAGE_LOCK:
                notes = read_notes(user_id)
                notes.append(note)
                write_notes(user_id, notes)
                count = len(notes)
            self._send_json(201, {"note": note, "count": count})
            return

        if parsed.path == "/api/trigger":
            user_id = self._visitor_user_id()
            if not user_id:
                self._send_json(401, {"code": "authentication_required", "error": "sign in required"})
                return
            if not PLATFORM_API_URL:
                self._send_json(503, {"code": "platform_api_unconfigured", "error": "PLATFORM_API_URL is not configured"})
                return
            try:
                body = self._read_json_body()
            except Exception as exc:
                self._send_json(400, {"code": "invalid_request", "error": str(exc)})
                return
            message = str(body.get("message", "")).strip()
            if not message:
                self._send_json(400, {"code": "invalid_input", "error": "message is required"})
                return

            payload = {
                "user_id": user_id,
                "message": message,
                "idempotency_key": str(body.get("idempotency_key", "")).strip() or str(uuid.uuid4()),
            }
            session_id = str(body.get("session_id", "")).strip()
            if session_id:
                payload["session_id"] = session_id

            headers = {"Content-Type": "application/json"}
            if PLATFORM_API_TOKEN:
                headers["Authorization"] = f"Bearer {PLATFORM_API_TOKEN}"

            req = urllib.request.Request(
                f"{PLATFORM_API_URL}/sessions/inject",
                data=json.dumps(payload).encode("utf-8"),
                headers=headers,
                method="POST",
            )
            try:
                with urllib.request.urlopen(req, timeout=15) as resp:
                    raw = resp.read().decode("utf-8")
                    data = json.loads(raw) if raw else {}
                    self._send_json(resp.status, data)
            except urllib.error.HTTPError as err:
                raw = err.read().decode("utf-8", errors="replace")
                try:
                    data = json.loads(raw) if raw else {"error": str(err)}
                except Exception:
                    data = {"error": raw or str(err)}
                self._send_json(err.code, data)
            except Exception as exc:
                self._send_json(502, {"code": "platform_api_error", "error": str(exc)})
            return

        self._send_json(404, {"code": "not_found", "error": "route not found"})


if __name__ == "__main__":
    httpd = ThreadingHTTPServer(("0.0.0.0", PORT), Handler)
    print(f"python starter listening on :{PORT} (app_id={APP_ID}, data_dir={DATA_DIR})", flush=True)
    httpd.serve_forever()
