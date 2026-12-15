# Pluggable RuntimeDriver with Docker for V1

Dynamic Artifacts run behind an internal `RuntimeDriver` abstraction, with a local Docker driver as the V1 implementation rather than coupling directly to `packing-cluster` (Incus) on day one.

## Considered Options

- **Direct `packing-cluster` (Incus) integration in V1**: stronger multi-tenant VM-like isolation out of the box, but requires a pre-provisioned Linux Incus cluster for development and blocks fast local end-to-end testing on Windows/macOS machines.

## Consequences

- V1 achieves identical container isolation locally and on the first dedicated Linux host with zero extra cluster setup.
- Scaling to multi-host `packing-cluster` Incus later requires implementing only a second `RuntimeDriver` without touching the control plane, gateway, or Artifact contract.
