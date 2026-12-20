# Architecture & Requirement-to-Code Map

> **Purpose**: Minimal living index connecting [requirements.md](./requirements.md), [ADRs](./adr/), internal packages, and test seams—so any requirement can be evolved or deleted cleanly without leaving dead code.

## Requirement → ADR → Module → Test Seam

| Req | ADRs | Owned Packages / Entrypoints | Primary Verification Seam |
|---|---|---|---|
| **R1** Lifecycle, Git & Fork | [0002](./adr/0002-embedded-git-and-deploy-upload.md), [0003](./adr/0003-single-repo-go-service-and-cli.md) | `internal/gitrepo`, `internal/release`, `internal/archive`, `internal/store`, `internal/server/git_release_handlers.go` | `internal/server/git_release_test.go`, `internal/server/template_scaffold_test.go` |
| **R2** Static vs. Dynamic | [0003](./adr/0003-single-repo-go-service-and-cli.md), [0004](./adr/0004-pluggable-runtime-driver-docker-v1.md) | `pkg/contract/types.go`, `internal/release/pipeline.go`, `internal/runtime/dockerfile.go` | `internal/server/server_test.go`, `templates/templates_test.go` |
| **R3** Subdomain, App Domain & Handoff | [0001](./adr/0001-subdomain-isolation-for-artifacts.md), [0006](./adr/0006-independent-app-domain-handoff-and-pat.md) | `internal/auth`, `internal/server/server.go`, `internal/server/handoff.go` | `internal/auth/http_verifier_test.go`, `internal/server/server_test.go`, `internal/server/handoff_test.go`, `internal/server/webui_test.go` |
| **R4** Container Runtime & Isolation | [0004](./adr/0004-pluggable-runtime-driver-docker-v1.md) | `internal/runtime` (`driver.go`, `supervisor.go`, `docker.go`, `egress.go`) | `internal/runtime/docker_integration_test.go` (real Docker), `internal/runtime/{supervisor,egress,docker}_test.go`, `internal/server/runtime_test.go` |
| **R5** Action Discovery & Proxy | [0001](./adr/0001-subdomain-isolation-for-artifacts.md), [0003](./adr/0003-single-repo-go-service-and-cli.md) | `pkg/contract/actions.go`, `internal/server/actions.go` | `internal/server/actions_test.go` |
| **R6** Session Grants & Cron | [0005](./adr/0005-session-grant-safety-and-iteration-guardrails.md), [0007](./adr/0007-nonblocking-cli-dual-skills-grant-mode-and-delegation-boundary.md) | `pkg/contract/grants.go` (`SessionGrant.mode`), `pkg/contract/types.go` (`session_injection`), `internal/grants`, `internal/chathub`, `internal/scheduler`, `internal/store/crypto.go`, `internal/server/grants.go` | `internal/server/grants_test.go`, `internal/server/actions_test.go`, `internal/store/store_grants_test.go`, `internal/chathub/client_test.go`, `internal/scheduler/scheduler_test.go` |
| **R7** CLI, PAT, UI, Templates & Skill | [0002](./adr/0002-embedded-git-and-deploy-upload.md), [0003](./adr/0003-single-repo-go-service-and-cli.md), [0006](./adr/0006-independent-app-domain-handoff-and-pat.md), [0007](./adr/0007-nonblocking-cli-dual-skills-grant-mode-and-delegation-boundary.md) | `pkg/contract/tokens.go`, `internal/server/tokens.go`, `internal/server/downloads.go`, `cmd/artifact-cli`, `internal/cli`, `internal/webui` (`internal/webui/static/common.js`), `internal/store`, `templates`, `skills/artifact-builder/`, `skills/artifact-operator/` | `cmd/artifact-cli/cli_e2e_test.go`, `cmd/artifact-cli/cli_auth_e2e_test.go`, `internal/server/tokens_test.go`, `internal/server/downloads_test.go`, `internal/server/skills_test.go`, `internal/store/store_tokens_test.go`, `internal/server/webui_test.go`, `templates/templates_test.go` |
| **R8** UI Bridge (`artifact.ui-bridge.v1`) | [0008](./adr/0008-gateway-injected-ui-bridge-and-static-harness-tools.md), [v1.3-ui-bridge-spec.md](./specs/v1.3-ui-bridge-spec.md) | `pkg/contract/types.go`, `cmd/artifact-server/main.go`, `internal/server/uibridge.go`, `internal/server/assets/ui-bridge.js` | `pkg/contract/uibridge_test.go`, `cmd/artifact-server/main_test.go`, `internal/server/uibridge_test.go`, `internal/server/assets/ui-bridge.test.mjs` |

## External Integration Seams (Only 3)

1. **`auth.Verifier`** (`internal/auth`): `POST /internal/auth/verify` (`HTTPVerifier`) or in-memory `DevVerifier` (`--auth-mode=dev`).
2. **`chathub.Client`** (`internal/chathub`): CatsCompany session/message endpoints (`HTTPClient`) or in-memory `DevInboxClient` (`--chathub-mode=dev`).
3. **CatsCompany Read/Access API** (`internal/server`): `GET /v1/apps`, `GET /v1/apps/{id}/access`, and canonical `/v1/apps/{id}/grants` callback/management routes.

## Deleting or Deprecating a Requirement

1. Update or remove the row in [requirements.md](./requirements.md).
2. Remove the corresponding module(s) and tests from the table above; keep `pkg/contract` clean of orphaned DTOs.
3. Run `go vet ./... && CATSCO_REQUIRE_DOCKER_TESTS=1 go test -count=1 ./...` to confirm no broken references remain.
