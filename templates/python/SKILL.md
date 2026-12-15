# Python Notes Starter Artifact

Zero-dependency Python 3 dynamic **Artifact** with persistent per-**Visitor** `/data` storage, declared **Action**s, and `PLATFORM_API_URL` Agent injection.

## Actions

- `list_notes` (`GET /api/notes`, authenticated): returns only the calling **Visitor**'s saved notes.
- `add_note` (`POST /api/notes`, authenticated): saves `{ "text": "..." }` into `${DATA_DIR}/users/<safe_user_id>.json`.
- `trigger_agent` (`POST /api/trigger`, authenticated): sends `{ "message": "...", "idempotency_key": "..." }` to `${PLATFORM_API_URL}/sessions/inject` using the calling **Visitor**'s **Session Grant**.

## Example CLI Calls

```bash
artifact-cli call <artifact-id> add_note --data '{"text":"Draft roadmap"}'
artifact-cli call <artifact-id> list_notes
artifact-cli call <artifact-id> trigger_agent --data '{"message":"Summarize my notes"}'
```
