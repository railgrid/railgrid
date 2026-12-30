# Platform services and workspace seeds

An add-on reaches a workspace because somebody there binds it from the
catalog. Some things should be in every workspace without anyone asking: a
free model allowance, a policy, a default. That is what the two kinds of
`management.railgrid.ai/v1alpha1` are for.

| Kind | What it is |
|---|---|
| `SystemWorkspace` | The kcp workspace of a platform service that is not an add-on, and a kubeconfig for it. |
| `WorkspaceSeed` | What every team workspace gets: APIExports bound into it and objects created there. |

Both are written by platform managers only, the callers the hub was started
with in `--management-users`, through the management API or the console
(Management, Services and Seeds). Whoever writes a seed decides what runs in
every tenant's workspace and with which permission claims accepted.

## A service's workspace

```yaml
apiVersion: management.railgrid.ai/v1alpha1
kind: SystemWorkspace
metadata:
  name: switchboard
spec:
  displayName: Switchboard
```

The hub creates `root:railgrid:system:services:switchboard`, a ServiceAccount
that administers it, and a kubeconfig for that account. `status.workspacePath`
is the path; the kubeconfig is read with

```sh
curl -H "Authorization: Bearer $TOKEN" \
  https://<platform>/services/management/services/switchboard/kubeconfig
```

The service's own installer runs with it and puts the service's
APIResourceSchemas and APIExports there. The kubeconfig does not expire and
reaches nothing but that workspace. It names the platform's public address;
set `spec.serverURLOverride` for a service that reaches kcp by another one,
and the kubeconfig carries the CA the hub verifies kcp against.

The workspace is not an add-on workspace: it holds no `Addon`, so the service
cannot put itself in the catalog, and tenants cannot enter it.

On a cluster, the operator's `PlatformService` does all of this and runs the
service too (see [`pkg/operator/README.md`](../../../operator/README.md)).

### The service's own objects

What a service is configured with lives in its workspace, in kinds the hub
does not know. Managers reach them as kcp serves them:

```
/services/management/services/<name>/proxy/api/v1/...
/services/management/services/<name>/proxy/apis/<group>/<version>/...
```

The hub forwards those paths, and only those, to the workspace with its own
credential, which administers it. A manager is therefore given the whole
workspace, Secrets included, and kcp's audit log names the hub. The console's
Services page lists and edits the objects through this.

## A seed

```yaml
apiVersion: management.railgrid.ai/v1alpha1
kind: WorkspaceSeed
metadata:
  name: switchboard
spec:
  bindings:
  - name: switchboard
    export:
      path: root:railgrid:system:services:switchboard
      name: switchboard.railgrid.ai
    tenantAccess: ReadOnly
    permissionClaims:
    - group: ""
      resource: secrets
      verbs: ["get", "list", "watch", "create", "update", "delete"]
      selector:
        matchExpressions:
        - {key: switchboard.railgrid.ai/request, operator: Exists}
  objects:
  - resource: requests
    manifest:
      apiVersion: switchboard.railgrid.ai/v1alpha1
      kind: Request
      metadata: {name: free, namespace: default}
      spec:
        policy: free
        secrets:
        - name: switchboard-ai
          labels: {railgrid.ai/owner: ai}
  - resource: modelproviders
    whenBound:
    - path: root:railgrid:system:addons:ai
      name: ai.providers.railgrid.ai
    manifest:
      apiVersion: ai.railgrid.ai/v1alpha1
      kind: ModelProvider
      metadata: {name: railgrid}
      spec:
        type: openai-compatible
        baseURL: https://models.example.com/v1
        secretRef: {name: switchboard-ai, key: apiKey}
```

In every team workspace the hub then:

1. Creates the APIBinding `seed-<binding name>` with its own credential, with
   exactly the listed permission claims accepted. A binding of that name that
   the seed did not create, or that points at another export, is left alone
   and logged.
2. Once the seed's bindings are Bound, server-side applies each object under
   the field manager `railgrid-workspace-seed`, with force. An object with
   `whenBound` waits until the workspace has bound those exports too: the
   `ModelProvider` above appears when somebody binds the `ai` add-on.
3. Gives members what `tenantAccess` says on the API groups the binding
   serves: everything (`ReadWrite`, the default), get, list and watch
   (`ReadOnly`), or nothing (`None`). With `ReadOnly` a member cannot delete
   the seeded `Request` and create it again for a new allowance. The
   tenant-admin role carries neither `bind` nor `escalate`, so a member
   cannot grant themselves more either.

### What members hold of add-ons

Every member of a team workspace, and every admin of its organization, holds
`railgrid:tenant-admin`, one binding each. Of an add-on bound there it holds,
by default, every verb on every kind, verb and endpoint. An add-on can narrow
that (`MemberAccess` in `pkg/addons/sdk/addon`, the
`extensions.railgrid.ai/member-rules` annotation on its APIExport): members
then hold only the rules it declares plus its `mcp` and `ui` resources, and
the add-on grants the rest per object. An annotation the hub cannot read
fails closed: members get `mcp` and `ui` alone, and the hub logs it.

- The workspace's admins (its own and the organization's) also hold
  `railgrid:workspace-admin-addons`: every verb of each narrowed add-on. With
  none bound the role has no rules.
- `railgrid:workspace-tools` (every Token, an Agent with `Write`) holds what a
  member holds of the add-ons, never more: any member can mint a Token, and
  the console lets a member bind it, `railgrid:workspace-access` and
  `railgrid:app-builder` to an agent's ServiceAccount, which kcp allows only
  for a role the member holds all of. `railgrid:workspace-access` reads a
  narrowed add-on only as a member may, on the objects the member rule names,
  and `railgrid:app-builder` holds of a narrowed apps add-on only its
  allowlist within what a member holds.
- `railgrid:workspace-members` is "every member of this workspace": bound to
  each member and organization admin (`railgrid:workspace-members`) and to
  each Token (`railgrid:workspace-members-tokens`). Its rules are aggregated
  by kcp from every ClusterRole of the workspace labelled
  `rbac.railgrid.ai/aggregate-to-workspace-members: "true"`; the hub writes
  only its `aggregationRule`. An add-on gives every member something by
  writing such a ClusterRole, with no binding.
- `railgrid:workspace-member` is labelled into it with one rule, `use` on
  `workspacemembers.extensions.railgrid.ai`, which nothing serves. An add-on
  asks whether a caller is a member with one SubjectAccessReview of it.

The roles that follow the bound add-ons are written by the per-workspace
reconcile (`pkg/hub/controllers/addonroles`), on every binding change and
every change to a bound export, its annotations included. The bindings to
people are the membership projection's (`pkg/hub/controllers/organization`),
the Tokens' bindings the Token reconcile's. Each object has one writer, and
both run for every workspace when a hub starts, so an existing workspace
gets the new roles without any membership changing.

**Not covered.** Members can still write RBAC in their workspace: sharing an
app, the agents and AI access pages and the app-builder bootstrap write
bindings as the person and rely on kcp's escalation check. That check stops
a member granting what they do not hold, but a member can still re-bind a
role they hold (re-share something they can already use), label a role of
theirs into the members' aggregation, or delete an add-on's projected RBAC
until its reconciler puts it back. Closing that needs an admission policy in
team workspaces, which there is not yet.

### When it is applied

Every team workspace binds the hub's own export, `hub.railgrid.ai`, which
serves no kind; its claims let the hub watch the workspace's APIBindings and
Token ServiceAccounts. The hub reconciles each workspace on its own
(`pkg/hub/controllers/addonroles`), and applies the seeds on the way:

- to a new workspace as soon as kcp has bound it;
- to every workspace when a seed is created, changed or deleted;
- to a workspace whenever one of its APIBindings changes (it binds or
  unbinds an add-on, kcp binds a seed's binding, an export changes);
- to every workspace when a hub starts leading.

So an object a member deleted, or changed where `tenantAccess` lets them,
comes back on the next of those occasions, not at once. One workspace that
fails is retried on its own and holds no other up.

The seed controller records the resources of the seed's objects in
`status.resources` and its generation in `status.observedGeneration`; a
workspace applies a seed only once the two match the spec, so every object
the hub creates is of a resource it will look through again.

### What the hub refuses

A spec that is not valid is refused when written, and the seed's `Accepted`
condition says why should one get in by another way:

- a claim on core `secrets` or `configmaps` without a selector: nothing gets
  every Secret of a workspace;
- an object of `rbac.authorization.k8s.io`, `apis.kcp.io`, `tenancy.kcp.io`,
  `core.kcp.io`, `admissionregistration.k8s.io` or `apiextensions.k8s.io`: a
  seed creates data of bound APIs and plain configuration, not a workspace's
  access control or its bindings;
- a manifest without `apiVersion`, `kind` and `metadata.name`.

kcp serves nothing for a claim whose group, resource, verbs and identity hash
differ from what the export declares, and a claim the export declares and the
seed omits stays unaccepted.

### What is removed

What a seed creates carries the label `management.railgrid.ai/workspace-seed:
<seed>`, and follows the seed:

- a binding or an object taken out of the spec is removed from every
  workspace on its next reconcile;
- deleting the seed removes its objects, then its bindings, from every
  workspace; the seed carries the finalizer
  `management.railgrid.ai/workspace-seed-cleanup` until that is done.

Deleting an APIBinding deletes the workspace's objects of that API with it.
A seed whose spec is not valid is neither applied nor pruned: a mistake in a
spec deletes nothing. A `SystemWorkspace` cannot be deleted through the
management API while a seed references its path, because deleting the
workspace deletes its exports.

### Starter workspaces for new organizations

Set `spec.initialWorkspacesOnly: true` on a new seed to provision once into the
initial/default workspace (`Organization.status.defaultWorkspace`) of each
organization created after the seed (`!org.CreationTimestamp.Before(seed.CreationTimestamp)`).
`spec.initialWorkspacesOnly` is immutable after creation.

In this mode, `spec.addons` may list published core add-ons to bind as normal
catalog add-on `APIBinding`s (named `<addon>` with label
`extensions.railgrid.ai/addon: <addon>`), so the Console, extensions API,
`Agents` overlay, and workspace RBAC treat them identically to add-ons enabled
by a workspace admin:

```yaml
apiVersion: management.railgrid.ai/v1alpha1
kind: WorkspaceSeed
metadata:
  name: starter-agents
spec:
  initialWorkspacesOnly: true
  addons:
  - ai
  - edges
  - agents
  objects:
  - resource: agents
    manifest:
      apiVersion: agents.ai.railgrid.ai/v1alpha1
      kind: Agent
      metadata: {name: workspace-assistant}
      spec:
        displayName: Workspace Assistant
        runtime:
          type: Model
          model: {modelRef: {name: default}}
```

- **Explicit prerequisites:** Every non-optional `spec.requires` dependency of
  a listed add-on must be listed explicitly in `spec.addons` (for example,
  `ai` and `edges` for `agents`). Optional dependencies (such as `code` and
  `infrastructure`) are not required. Order in `spec.addons` does not matter;
  the hub binds dependencies before dependents.
- **One-shot ownership:** Starter objects are created without
  `WorkspaceSeedLabel` and preserve any existing object of the same name. Any
  `whenBound` reference on a starter seed holds completion until that export is
  `Bound` and the object is created. Once every add-on, binding, and object is
  in place, the hub records
  `management.railgrid.ai/seed-complete-<hash>: "true"` on the workspace's
  `hub.railgrid.ai` `APIBinding`. After that, unbinding an add-on or editing or
  deleting a starter object stays in the tenant's hands.
- **No pruning:** Editing or deleting an `initialWorkspacesOnly` seed never
  unbinds add-ons or removes objects from existing starter workspaces.

## Known limits

- A workspace is only watched while it holds its `hub.railgrid.ai` binding.
  Its WorkspaceType gives it one (bootstrap keeps `spec.defaultAPIBindings`
  on existing types too), and the hub's reconcilers of workspaces and
  add-on Requests give one to a workspace made before that
  (`EnsureHubBinding`). A seed's deletion waits until every team workspace is
  watched.
- Two seeds may not declare one binding or object: the management API
  refuses the second, and if one gets in anyway the older seed applies and
  the newer reports `Accepted=False`, reason `Conflict`.
- A seed is read again just before it is applied; one deleted in the moment
  between that read and the apply can leave an object behind.
- The status of a seed does not say how far the fleet has been seeded. The
  hub logs each workspace it could not finish.
- A service's kubeconfig is not rotated.
