# catsco-artifacts

Standalone Go service (`cmd/artifact-server`) and CLI (`cmd/artifact-cli`) for hosting, versioning, isolating, and exposing user-created **Artifact** web applications for both human browsing and bidirectional Agent collaboration.

## Quickstart (Local Dev Mode)

Start the server in local dev mode (SQLite WAL, embedded bare Git repos, simulated dev accounts, simulated ChatHub inbox, and built-in management UI):

```bash
go run ./cmd/artifact-server --addr :8080 --domain localhost --scheme http --runtime none
```

(Pass `--runtime docker` when local Docker is running to build and run dynamic **Artifact** containers.)

Open the standalone Management UI at `http://localhost:8080/` to:
- Switch simulated **Visitor** accounts (`alice`, `bob`, `charlie`, anonymous) without CatsCompany.
- Create **Artifact**s, change visibility (`private` / `friends` / `public`), toggle `Always-On`, roll back **Release**s, and view logs.
- Create, pause/resume, adjust quotas, or delete **Session Grant**s, and inspect/clear injected messages in the **Local Dev Inbox**.

## Using `artifact-cli` & Starter Templates

```bash
export ARTIFACT_SERVER_URL=http://localhost:8080
export ARTIFACT_TOKEN=alice-token

# Create and deploy the static starter (zero container)
go run ./cmd/artifact-cli create hello-static --title "Hello Static" --visibility public
go run ./cmd/artifact-cli deploy <artifact-id> ./templates/static

# Inspect declared Actions / SKILL.md and invoke Actions on a dynamic Artifact
go run ./cmd/artifact-cli inspect <artifact-id>
go run ./cmd/artifact-cli call <artifact-id> add_note --data '{"text":"Hello"}'
go run ./cmd/artifact-cli logs <artifact-id>
go run ./cmd/artifact-cli rollback <artifact-id>
```

Starter templates:
- [templates/static/](./templates/static/) — Zero-container static **Artifact** (`index.html`, `artifact.json`, `SKILL.md`).
- [templates/node/](./templates/node/) — Zero-dependency Node.js dynamic **Artifact** with per-**Visitor** `/data` isolation, declared **Action**s, and `PLATFORM_API_URL` injection.
- [templates/python/](./templates/python/) — Zero-dependency Python 3 dynamic **Artifact** with the same contract.

## Docs & Agent Skill

- [skills/artifact-builder/SKILL.md](./skills/artifact-builder/SKILL.md) — Official Harness-agnostic Skill for Agents building and operating **Artifact**s
- [GLOSSARY.md](./GLOSSARY.md) — Canonical domain vocabulary (`Artifact`, `Release`, `Action`, `Session Grant`, `Visitor`)
- [docs/adr/](./docs/adr/) — Architecture Decision Records
- [AGENTS.md](./AGENTS.md) — Navigation pointers for coding agents
