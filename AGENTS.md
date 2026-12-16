# AGENTS.md

Navigation pointers for coding agents working in `catsco-artifacts`:

- Read [GLOSSARY.md](./GLOSSARY.md) before naming types, routes, or UI copy (`Artifact`, `Release`, `Action`, `Session Grant`, `Visitor`).
- Check [docs/requirements.md](./docs/requirements.md) when adding, changing, or retiring capabilities (includes explicit Out of Scope).
- Check [docs/architecture.md](./docs/architecture.md) to locate which packages, external seams, and test suites own a requirement before editing or deleting code.
- Check [docs/adr/](./docs/adr/) before altering repository structure, domain routing, Git storage, runtime driver seams, or Session Grant guardrails.
- This repository is pure Go (`cmd/artifact-server` and `cmd/artifact-cli`) sharing `pkg/contract` at compile time.
- Test external behavior through the HTTP, Docker `RuntimeDriver` (`package runtime_test`), and compiled CLI seams; CI enforces `CATSCO_REQUIRE_DOCKER_TESTS=1`, `go vet`, JS/Python syntax checks, and black-box `runtime_test` packages.
