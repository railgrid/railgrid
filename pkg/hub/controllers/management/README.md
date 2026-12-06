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

### When it is applied

The hub does not watch the workspaces: no binding is common to them all. A
seed is applied

- to a new workspace when it is created;
- to every workspace when a seed is created or changed;
- to a workspace when it binds or unbinds an add-on;
- to every workspace when a hub starts leading and when a core add-on's
  export changes, which is when the hub syncs every workspace's roles anyway.

So an object a member deleted, or changed where `tenantAccess` lets them,
comes back on the next of those occasions, not at once.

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

### What is never removed

Changing or deleting a seed removes nothing from the workspaces it reached:
deleting an APIBinding deletes the workspace's objects of that API, which is
an operator's decision, taken per workspace. A `SystemWorkspace` cannot be
deleted through the management API while a seed references its path, because
deleting the workspace deletes its exports.

## Known limits

- Creating a workspace, or binding an add-on in one, waits up to five seconds
  for a binding a seed has just created there. One that takes longer is
  finished by the leading hub's next sync of every workspace.
- The status of a seed does not say how far the fleet has been seeded. The
  hub logs each workspace it could not finish.
- A service's kubeconfig is not rotated.
