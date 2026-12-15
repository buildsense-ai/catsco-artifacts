# Single Go repository for Artifact service, gateway, and CLI

The new Artifact service, its built-in HTTP edge gateway, and the `artifact-cli` client live in a single new Go repository (`cmd/artifact-server` and `cmd/artifact-cli`), leaving the legacy tunnel-based `catsco-artifact-gateway` untouched during migration.

## Considered Options

- **TypeScript / Node.js full stack**: fast iteration and shared types with JS frontends, but higher per-process memory overhead for reverse-proxying and container orchestration compared to a single Go binary.
- **Go server + TypeScript CLI**: splits manifest and API contract types across two languages, increasing drift risk during Agent-driven development.

## Consequences

- Manifest schemas and API contracts are verified at compile time across both server and CLI, reducing drift during automated Agent development.
- Cross-platform CLI binaries can be distributed directly or wrapped in a thin `npx` launcher for any Harness.
