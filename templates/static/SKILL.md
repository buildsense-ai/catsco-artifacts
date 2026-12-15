# Static Scratchpad Artifact

This Artifact runs in **static** hosting mode (`start` is omitted in `artifact.json` and `index.html` is present at the root).

## Capabilities

- Zero-container static web hosting on its own isolated `<slug>.artifact.<domain>` origin.
- Browser-local state only (`localStorage`), with no backend `Action`s declared.

## Updating

Edit `index.html` (or add static assets alongside it) and publish a new **Release** with `artifact-cli deploy <artifact-id> .` or `git push`. To upgrade to a dynamic **Artifact** with persistent `/data` storage and backend **Action**s, add a server entrypoint and set `"start"` in `artifact.json`.
