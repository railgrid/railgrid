# Infrastructure add-on

Applications and infrastructure from a curated catalog. A **Template** is one
entry of the catalog: a schema of inputs and a backend graph (a kro
ResourceGraphDefinition) that turns them into running objects. An **Instance**
is a workspace's request for one: `spec.template` names the Template,
`spec.values` holds the inputs. The add-on runs each Instance on a kro runtime
cluster, mirrors its status back, and serves verbs on it (logs, exec, sync,
proxy, ...) and MCP tools for all of it.

It is an ordinary add-on: it lives in an add-on workspace, publishes one
APIExport there, and reaches the workspaces that bind it only through kcp. The
hub knows nothing about it.

## Layout

The root holds only the binary and what it embeds. Everything else sits in one
of three places: what reconciles (`operators/`), what kcp forwards
(`virtual-workspaces/`), and what both use (`utils/`).

| Path | What |
|------|------|
| `main.go`, `init.go`, `serve.go`, `assets.go` | the binary: `init` installs the add-on and its catalog, `serve` runs it |
| `apis/v1alpha1/` | the API: `Template`, `Instance`, the request kinds of the verbs and of the `mcp` and `ui` resources (`subresources.go`), and `EndpointSlice` |
| `assets/` | what `init` installs, embedded in the binary: the APIExport and the `Addon` (hand-written), the APIResourceSchemas and the `Template` and `EndpointSlice` CRDs (generated), and the seeded Templates (`templates/`) |
| `portal/` | the micro-frontend, built to one `main.js` and embedded in the binary |
| `operators/` | the reconcilers under one lease (`operators.go`): `template/` on the add-on workspace, `instance/` across the workspaces that bound the export |
| `virtual-workspaces/infrastructure/` | the server's one virtual workspace: the verb table and dispatch (`infrastructure.go`), the verbs on an Instance, resolved against its Template's `dataPlane` contract and forwarded to the runtime cluster (`verbs.go`, `exec*.go`, `proxy.go`, `pull_credential.go`), and how callers are reviewed (`reviews.go`) |
| `virtual-workspaces/mcpserver/` | the workspace's `mcp` resource: the tools, acting as the caller |
| `utils/catalog/` | publishing the catalog through kcp's cache, and seeding it |
| `utils/backend/` | what reconciles a Template: `kro/` (ResourceGraphDefinitions on the runtime cluster) and `stub/` (no runtime) |
| `utils/kro/`, `utils/instancespec/`, `utils/networkpolicy/` | runtime objects and namespaces, the values contract (structural schema and CEL), tenant namespace isolation |
| `utils/scheme/`, `utils/apphost/`, `utils/huborigin/`, `utils/browsercontract/`, `utils/railgridauth/` | the typed scheme, app hostnames, the hub origin, the browser and auth contracts Templates declare |

## The catalog

Templates live in the add-on's own workspace, as a CRD there. `init` creates a
`ClusterCachedResource` of them and its `ClusterCachedResourceEndpointSlice`,
both named `templates`, and the export's `templates` resource names that slice
as its virtual storage. A workspace that binds the add-on therefore lists the
one catalog, read-only. An operator adds or changes a Template in the add-on
workspace; the server reconciles it, and every bound workspace sees the result.

The add-on workspace binds its own export too, so the console can read the
`ui` resource there. That binding stays not Ready: the Template CRD holds
`templates` in that workspace, and kcp reports `NamingConflicts` for that one
resource while binding the rest. The server's workspace manager only engages
Ready bindings, so it reviews callers of its own workspace directly
(`virtual-workspaces/infrastructure/reviews.go`), with the two review grants `init` gives it there.

## Install

1. Start the hub with `--core-addons=edges,code,infrastructure`. It creates
   `root:railgrid:system:addons:infrastructure` with an empty `Addon`.

2. Install the add-on into that workspace with a kubeconfig that may write
   there (kcp's admin, pointed at the workspace):

   ```sh
   make infrastructure-init ADDON_KUBECONFIG=addon.kubeconfig
   # = railgrid-infrastructure init --url http://localhost:8084 --write-kubeconfig .kcp/infrastructure.kubeconfig
   ```

   `init` installs the two CRDs, publishes the catalog's cache, writes the
   `EndpointSlice` (`--url`), applies the schemas and the APIExport, binds the
   export in its own workspace, seeds the Templates (`--seed-templates=false`
   or `INFRASTRUCTURE_SKIP_SEED_TEMPLATES=true` to skip), brings the `Addon` to
   `assets/addon.yaml`, and creates the ServiceAccount the server runs as.

3. Run the server: `make run-infrastructure`, with
   `INFRASTRUCTURE_KRO_KUBECONFIG=<kubeconfig>` for a kro runtime cluster.

`make infrastructure-dev-init` does step 2 with `.kcp/admin.kubeconfig` and
binds the add-on in the dev user's workspaces. `init` is idempotent.

In the dev loop Tilt also starts the runtime cluster (`kro` resource, `make
dev-kro-up`): a kind cluster `railgrid-kro` with upstream kro, the Gateway API
and Envoy Gateway, its kubeconfig in `.kcp/kro-kind.kubeconfig`. Its Gateway,
`envoy-gateway-system/railgrid-apps`, serves `*.apps.127.0.0.1.sslip.io` over
HTTPS with a self-signed certificate, and `kro-apps` forwards it to
localhost:10443, so an Instance's app answers on
`https://<host>.apps.127.0.0.1.sslip.io:10443`. The cluster outlives Tilt;
`make dev-kro-down` deletes it, and `tilt up -- --no-kro` runs without one.

## Verbs

Every verb is a kcp custom subresource on `instances`, forwarded to the
server: `env`, `exec`, `image-pull-credential`, `log`, `process`, `proxy`,
`restart`, `runtime-status`, `sync`, `workspace`, addressed as

```
/clusters/<cluster>/apis/infrastructure.railgrid.ai/v1alpha1/instances/<name>/<verb>[/<tail>][?component=<c>]
```

The server authenticates the caller in the workspace and checks the verb and
`get` on the Instance with SubjectAccessReviews there. It then reads the
Instance as the add-on, resolves the verb against its Template's contract, and
forwards it to the runtime cluster with the runtime's credential. Nothing that
names the caller reaches the runtime. `image-pull-credential` also needs
`update` on the Instance; it writes the Secret under the add-on's owner label.
Without a runtime cluster every verb answers 503.

`virtual-workspaces/infrastructure/infrastructure.go` holds the table;
`verbs_test.go` keeps it equal to the export.

## MCP

The `mcp` resource is the workspace's MCP endpoint: `list_templates`,
`describe_template`, `provision`, `list_instances`, `get_instance`,
`update_instance`, `delete_instance`, and the dev loop (`dev_sync`, `dev_exec`,
`dev_logs`, `dev_restart`, which call the verbs through kcp). Every tool acts
as the caller, with the bearer kcp forwarded.

## Configuration (`serve`)

| Variable | Meaning |
|----------|---------|
| `RAILGRID_PROVIDER_KUBECONFIG` | the kubeconfig `init --write-kubeconfig` wrote |
| `KRO_KUBECONFIG` | the kro runtime cluster; unset, the pod's own cluster, else none |
| `PORT` | listen port (8084) |
| `RAILGRID_INFRASTRUCTURE_TLS_CERT_FILE`, `RAILGRID_INFRASTRUCTURE_TLS_KEY_FILE` | serve TLS instead of plain HTTP |
| `RAILGRID_METRICS_LISTEN` | Prometheus listener |
| `RAILGRID_APP_BASE_DOMAIN`, `RAILGRID_GATEWAY_NAME`, `RAILGRID_GATEWAY_NAMESPACE`, `RAILGRID_APP_PUBLIC_PORT` | exposing an Instance's app through the runtime's Gateway |
| `RAILGRID_TENANT_NETWORK_POLICY_ENABLED` and its companions | ingress isolation of each tenant's runtime namespace |
| `RAILGRID_CODING_SANDBOX_ENABLED`, `RAILGRID_DEV_IMAGE_UNIVERSAL`, `RAILGRID_DEV_AGENT_IMAGE` | the universal coding sandbox Template (off by default; images pinned by digest) |

## What it does in a workspace that binds it

The export claims `secrets` labelled `railgrid.ai/owner: infrastructure` (an
Instance's pull credential and bridged Secrets), and `tokenreviews` and
`subjectaccessreviews` to review the callers of every verb, `mcp` and `ui`.

## Changing the API

`make codegen` regenerates deepcopy, the two CRDs and the APIResourceSchemas,
and updates the schema names in `assets/kcp/apiexport.yaml`. A verb needs an
entry there, a request kind in `apis/v1alpha1/subresources.go`, and a row in
the verb table. Schema names come from the commit at `HEAD`, so commit between
two schema changes.

## Not here yet

Left in the v1 provider until there is something to run them against:

- The operator mode, the `InfrastructureProvider` kind, and the Helm chart.
- Publishing an app behind the access proxy, which needs hub endpoints v2 does
  not have.
- The dev agent image and the App Studio coding-sandbox flow.
- Metering, the dashboard tile, and cross-provider callers of the verbs (the
  verbs authorize the caller only, there is no claim-based path).
- The kro runtime in the e2e suite: it runs the stub backend only.
