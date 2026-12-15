# Session Grant safety guardrails without breaking multi-round iteration

Each **Session Grant** supports one-click pause/resume as well as permanent deletion, and protects against runaway loops using short-window burst circuit-breaking plus user-adjustable hourly/daily injection budgets rather than a rigid low total-iteration cap or mandatory cross-Harness chain tracing.

## Considered Options

- **Hard total-iteration cap (e.g., 20 rounds) with Harness-propagated `chain_id`**: requires external Harnesses to forward custom trace headers through tool calls (breaking Harness-agnostic decoupling) and blocks legitimate long-running iterative Agent ↔ Artifact loops.

## Consequences

- Genuine high-iteration Agent ↔ Artifact workflows run unimpeded while runaway `while(true)` bugs are stopped quickly by the burst breaker and hourly/daily budget caps.
- Visitors can freeze a noisy Artifact immediately with one click and resume later without re-authorizing their Harness/session binding.
