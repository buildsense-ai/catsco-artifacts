# AGENTS.md

Navigation pointers for coding agents working in `catsco-artifacts`:

- Read [GLOSSARY.md](./GLOSSARY.md) first and use its exact domain vocabulary (`Artifact`, `Release`, `Action`, `Session Grant`, `Visitor`).
- Check [docs/adr/](./docs/adr/) before altering repository structure, domain routing, Git storage, runtime driver seams, or Session Grant guardrails.
- This repository is pure Go (`cmd/artifact-server` and `cmd/artifact-cli`) sharing manifest and contract types at compile time.
- Keep modules deep behind clean seams; prefer testing external behavior through the HTTP, Docker `RuntimeDriver`, and CLI seams over testing private helpers.
