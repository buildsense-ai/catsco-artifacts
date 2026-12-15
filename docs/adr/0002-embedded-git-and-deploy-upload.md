# Embedded bare Git repository with deploy-upload fallback

The Artifact service manages one bare Git repository per Artifact natively (via authenticated Smart HTTP) and also accepts packaged `deploy` uploads that the server commits into the same repository, rather than running an external Git forge such as Gitea or Forgejo.

## Considered Options

- **Self-hosted Gitea / Forgejo**: provides a built-in Git web UI and fork buttons, but introduces a second stateful system requiring continuous synchronization of users, tokens, visibility rules, deletions, and webhooks.

## Consequences

- Coding Agents can push via standard `git push`, while lightweight or Git-less Agents can publish via a single `deploy` upload while retaining full version history, rollback, and fork semantics.
- End users never see Git concepts; any code/version browsing UI is owned directly by the Artifact service.
