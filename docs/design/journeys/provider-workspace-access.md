---
{"schema":1,"id":"design.journeys.provider-workspace-access","title":"Provider access in a workspace","kind":"journey","status":"active","authority":{"design":"informative","implementation":"canonical"},"implementation":{"state":"partial","notes":"Describes the host Catalog's workspace binding and access review; provider installation, backend authorization and reconciliation are outside this entry."},"appliesTo":["portal"],"owner":"design-system","canonicalSource":[{"path":"docs/design/journeys/provider-workspace-access.md#provider-access-in-a-workspace","role":"design"},{"path":"portal/src/pages/ProvidersPage.vue","role":"implementation"},{"path":"portal/src/components/ProviderEnableDialog.vue","role":"implementation"},{"path":"portal/src/composables/useProviderEnableFlow.ts","role":"implementation"},{"path":"portal/src/stores/providers.ts","role":"implementation"}],"verification":{"state":"partial","checks":[{"kind":"review","ref":"Source review of workspace Provider access","status":"passing","evidence":"Reviewed the Catalog actions, consent dialog and scoped operation handling. This does not establish live authorization or backend reconciliation."},{"kind":"browser","ref":"Workspace Provider access journey","status":"pending"}]},"relatedDocuments":[{"id":"design.patterns.resource-creation","relation":"related"},{"id":"design.journeys.organization-and-workspace-entry","relation":"related"},{"id":"design.components.confirm-dialog","relation":"see-also"}]}
---

# Provider access in a workspace

The **Add-ons** page lets a workspace administrator add an add-on to the current
workspace, resolving and enabling any missing required dependencies in order
through a single **Add** dialog. Non-administrators see no Add button: the
card states that only workspace admins can add it, and **Details** remains
available read-only.
Cards are grouped into **In this workspace** (enabled and built-in add-ons) and
**Available**, hiding `Demo` entries from non-administrators unless already
enabled. Technical metadata (id, version, category, hosting copy, transport,
readiness details) and **Remove** live behind each card's **Details** control.
Installation of an organization's self-hosted copy is a separate journey on the
**Self-hosting** tab; readiness does not enable it in every workspace. See
[resource creation](../patterns/resource-creation.md) for that installation flow
and onboarding.

The Add dialog shows the add-on's description, any dependencies it also adds,
and collapsible read-only access review sections per add-on in the plan.
Confirming enables each missing add-on in order with progress feedback; on
partial failure, already-added items remain enabled and **Try again** retries
the rest. Per-claim review remains available after adding via **Details →
Review access** (or **Review** when access needs attention), using the enable
dialog that separates workspace tools and resources, access to other providers,
and Railgrid capabilities.

Enabled cards can offer **Review access** when requested capabilities or claims
are pending or rejected. A pending composition explains that the Provider cannot
create the named resources until an administrator accepts it. A narrowed claim
scope asks for disable and re-enable; a stuck disable exposes cleanup information.
The Catalog also distinguishes an unavailable workspace binding from a usable
one. Disabling the platform copy before switching to a self-hosted copy warns
that workspace resources are deleted and must be exported and recreated; it
rechecks the binding after confirmation. These are UI descriptions, not a promise
that every backend operation succeeds or that any data migrates.

The review lens links the actual sources and uses a shell specimen for context;
it does not exercise consent, live workspace bindings, or assistive technology.
