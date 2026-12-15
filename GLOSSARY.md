# Artifact Platform

The independent service that hosts, versions, isolates, and exposes user-created web applications for both human browsing and Agent collaboration.

## Language

**Artifact**:
A complete hosted application entity managed by the platform, owning its source repository, **Release** history, persistent data, visibility settings, and web entry point.
_Avoid_: App, mini-app, widget

**Release**:
An immutable, verified snapshot of an **Artifact** that can be promoted to live traffic or rolled back to.
_Avoid_: Version, build, deployment

**Action**:
A single business operation explicitly declared by an **Artifact** so that an Agent can discover and invoke it on behalf of a **Visitor**.
_Avoid_: Tool, endpoint, callback

**Session Grant**:
A revocable, long-lived permission granted by a **Visitor** allowing a specific **Artifact** to create sessions or inject visible task messages into that **Visitor**'s chosen Agent destination.
_Avoid_: Binding, auth, link

**Visitor**:
The person or Agent currently browsing or invoking an **Artifact**, either authenticated as a platform user or browsing anonymously on a public **Artifact**.
_Avoid_: Guest, client, caller
