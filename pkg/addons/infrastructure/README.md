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
| `virtual-workspaces/infrastructure/` | the server's one virtual workspace: the verb table and dispatch (`infrastructure.go`), the verbs on an Instance, resolved against its Template's `verbs` contract and forwarded to the runtime cluster (`verbs.go`, `exec*.go`, `proxy.go`, `pull_credential.go`), and how callers are reviewed (`reviews.go`) |
| `virtual-workspaces/mcpserver/` | the workspace's `mcp` resource: the tools, acting as the caller |
| `utils/catalog/` | publishing the catalog through kcp's cache, and seeding it |
| `utils/backend/` | what reconciles a Template: `kro/` (ResourceGraphDefinitions on the runtime cluster) and `stub/` (no runtime) |
| `utils/kro/`, `utils/instancespec/`, `utils/networkpolicy/` | runtime objects and namespaces, the values contract (structural schema and CEL), tenant namespace isolation |
| `utils/scheme/`, `utils/apphost/`, `utils/huborigin/`, `utils/browsercontract/`, `utils/railgridauth/` | the typed scheme, app hostnames, the hub origin, the browser and auth contracts Templates declare |
| `access-proxy/` | `railgrid-access-proxy`, its own binary and image: the access gate the Templates run in front of every app ("Private apps") |
| `dev-agent/` | `railgrid-dev-agent`, its own binary and image: the process the dev overlay runs in every development component ("The dev agent") |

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

   Run as a Kubernetes Job, `init` cannot leave a file for the server:
   `--write-kubeconfig-secret [<namespace>/]<name>` writes the same kubeconfig
   to a Secret of the cluster the Job runs in, under the key `kubeconfig`, for
   the server's Deployment to mount (`RAILGRID_PROVIDER_KUBECONFIG`). The
   namespace defaults to the pod's own. `init` writes it with the pod's service
   account, which needs `get`, `create` and `update` on Secrets in that
   namespace; it still installs with `RAILGRID_PROVIDER_KUBECONFIG`, kcp's
   admin. A Secret that exists keeps its labels, annotations, owner references
   and other keys. Both flags may be given. The kubeconfig carries the server
   address of the kubeconfig `init` ran with, so that address must be one the
   server's pod reaches too.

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
server: `access`, `actions-credential`, `env`, `exec`, `image-pull-credential`,
`log`, `process`, `proxy`, `restart`, `runtime-status`, `sync`, `workspace`,
addressed as

```
/clusters/<cluster>/apis/infrastructure.railgrid.ai/v1alpha1/instances/<name>/<verb>[/<tail>][?component=<c>]
```

The server authenticates the caller in the workspace and checks the verb and
`get` on the Instance with SubjectAccessReviews there. It then reads the
Instance as the add-on, resolves the verb against its Template's contract, and
forwards it to the runtime cluster with the runtime's credential. Nothing that
names the caller reaches the runtime. `image-pull-credential` also needs
`update` on the Instance; it writes the Secret under the add-on's owner label.
`actions-credential` needs `update` too. It takes the short-lived token the
Instance's application calls its actions with, `{token, expiresAt}` (at most
16 KiB, printable ASCII, expiring in the future), and keeps it as the add-on's
own Secret `<instance>-actions-credential` in the workspace's `default`
namespace, owned by the Instance; `{}` deletes it. The Instance controller
bridges that Secret into the Instance's runtime namespace under the same name,
restores it there if it goes missing, and removes the runtime copy when the
workspace Secret goes or the Instance is deleted. The development overlay mounts
that Secret, optional and whole (no `subPath`), at
`/var/run/secrets/railgrid/actions/token`, which `RAILGRID_ACTIONS_TOKEN_FILE`
names, in the app container only: a new token replaces the Secret in one write
and the kubelet swaps the file in place within its sync period (about a
minute), so the app reads it without a restart. The token is never logged,
answered, or quoted in an error. Production workloads get no token.
`access` answers a URL that opens the app: its own when it is public, a
one-use sign-in when it is private (see "Private apps"). Without a runtime
cluster every verb answers 503.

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
| `RAILGRID_ADDON_BASE_DOMAIN`, `RAILGRID_ADDON_GATEWAY_NAME`, `RAILGRID_ADDON_GATEWAY_NAMESPACE`, `RAILGRID_ADDON_PUBLIC_PORT` | serving an add-on Instance to kcp through a Gateway of its own with a TLS passthrough listener; unset, the app Gateway and domain above (see "Add-ons on the runtime") |
| `RAILGRID_ACCESS_HUB_PUBLIC_URL` | the hub's public origin (kcp's address), where a private app's gate sends a browser to sign in; unset (and no `RAILGRID_ACCESS_HUB_URL`), no Instance can be private |
| `RAILGRID_ACCESS_HUB_URL` | the hub's origin as the gate reaches it from the runtime cluster, when that is another; defaults to the public one |
| `RAILGRID_ACCESS_HUB_INSECURE` | `true`: the gate does not verify the hub's certificate (a self-signed dev hub only) |
| `RAILGRID_ACCESS_PROXY_IMAGE` | the gate's image, built from `access-proxy/` by `make docker-build-access-proxy`. A release build defaults to `ghcr.io/railgrid/railgrid-access-proxy:<its version>`, as it does for the dev agent; any other build has no default (the dev loop loads one built from the checkout, `make access-proxy-kind-load`). Pin a digest in production |
| `RAILGRID_DEFAULT_STORAGE_CLASS_NAME` | the StorageClass of the volume claims of Instances made from now on (a Template's PersistentVolumeClaims and StatefulSet claim templates that name none, a sandbox's workspace and platform-state volumes); unset, the runtime cluster's default. See "Storage class" |
| `RAILGRID_TENANT_NETWORK_POLICY_ENABLED` and its companions | ingress isolation of each tenant's runtime namespace |
| `RAILGRID_CODING_SANDBOX_ENABLED`, `RAILGRID_DEV_IMAGE_UNIVERSAL`, `RAILGRID_DEV_AGENT_IMAGE` | the universal coding sandbox Template (off by default; images pinned by digest) |
| `RAILGRID_DEV_AGENT_IMAGE` | the dev agent image every development component runs (a release defaults to `ghcr.io/railgrid/railgrid-dev-agent:<its version>`, other builds have no default; pin a digest) |
| `RAILGRID_DEV_IMAGE_<TOOLCHAIN>` | a development toolchain image (`node` and `go` have defaults, `universal` and `addon` default to the release's own image; pin digests in production) |
| `RAILGRID_ADDON_ENDPOINT_CA_CERT_FILE`, `RAILGRID_ADDON_ENDPOINT_CA_KEY_FILE` | the CA an `addon` Instance's serving certificate is issued from; kcp must trust it for add-on endpoints. Unset, such an Instance reports `SecretsBridged=False/AddonEndpointUnavailable` (see "Add-ons on the runtime") |

### What the runtime credential must be allowed

The kubeconfig behind `KRO_KUBECONFIG` (a `RuntimeCluster`'s Secret under the
operator) is the add-on's only credential on the runtime cluster. It needs:

| Resource | Verbs | For |
|----------|-------|-----|
| `namespaces` | get, create, patch, **delete** | each workspace's runtime namespace; it is deleted with the workspace's last Instance (a Forbidden delete leaves it behind and is logged) |
| `secrets` | get, create, update, delete; **list, watch cluster-wide** | the bridged pull, OIDC and actions-credential Secrets, watched (filtered on `railgrid.ai/managed-by`) so a deleted copy is restored; the Secrets with generated values, watched (filtered on `infrastructure.railgrid.ai/generate-secret`) and updated once |
| `serviceaccounts` | get, update | the default ServiceAccount's `imagePullSecrets` |
| `networkpolicies` (networking.k8s.io) | get, create, update, delete; **list, watch cluster-wide** when `RAILGRID_TENANT_NETWORK_POLICY_ENABLED` | the tenant isolation policy, watched so it is restored |
| each Template's runtime kind (`spec.instanceCRD`) | get, list, watch, create, update, patch, delete | the runtime CR of each Instance; patch is the activity marker |
| `resourcegraphdefinitions` (kro.run) | get, list, watch, create, update, delete | the Template's RGD |
| `services/proxy`, and `secrets` get for the control token | every verb the data plane forwards | the data-plane verbs (unchanged by this release) |

A Secret or NetworkPolicy informer that cannot sync (no cluster-wide
list/watch) makes the add-on not ready rather than silently deaf.

## Storage class

A Template's volume claims name no StorageClass, so they land on the runtime
cluster's default. `RAILGRID_DEFAULT_STORAGE_CLASS_NAME` names another for
them: every PersistentVolumeClaim and StatefulSet claim template of a graph
that names none, and a sandbox's workspace and platform-state volumes. A
claim whose Template names a class keeps it.

A claim's class cannot change once the claim exists, so the class is pinned
per Instance (`utils/backend/kro/storageclass.go`): the Instance controller
writes it to the reserved value `railgridStorageClassName` of the runtime
object when it first makes it, records it in the object's annotation
`railgrid.ai/storage-class`, and keeps what the annotation says afterwards. Setting
or changing the variable therefore moves no existing volume: an Instance
made earlier stays where it is, and gets the new class only when it is made
again. A tenant cannot set the value.

A claim of an Instance pinned to no class is written without the field, by
kro's `omit()`, an alpha function behind kro's `CELOmitFunction` feature
gate. With the variable set, the runtime cluster's kro must run with
`--feature-gates=CELOmitFunction=true`, or it rejects every Template's graph.
The operator sets the gate on a kro it manages (`RuntimeCluster`
`spec.kro.managed`) and `make dev-kro-up` on the dev loop's; on a kro of your
own, set the chart value `config.featureGates.CELOmitFunction=true`.

Do not unset the variable while Instances made with it exist: their claims
would lose the class and the API server would refuse the update.

## Add-ons on the runtime

The `addon` Template runs an add-on built with the add-on SDK
(`pkg/addons/sdk/addon`) as an Instance, so an add-on someone builds in the
platform runs there and is registered into its organization. Its image runs
`addon run`: it installs the add-on's API into its add-on workspace,
publishes the URL kcp forwards to, and serves.

kcp forwards an add-on's verbs and tools to that URL and names the caller in
headers, sending no credential. The add-on believes those headers only on a
TLS connection on which kcp presented its client certificate, and kcp dials
only a server whose certificate it trusts. So the connection must be kcp's
end to end:

- **Route.** A `TLSRoute` by SNI hostname, with TLS passed through, never
  an HTTPRoute: a Gateway that terminated TLS would drop kcp's client
  certificate and the add-on could not tell kcp from anyone else. It
  attaches to the add-on Gateway (`RAILGRID_ADDON_GATEWAY_NAME`/`_NAMESPACE`,
  the operator's RuntimeCluster `spec.addonGateway`), or without one to the
  platform Gateway (`RAILGRID_GATEWAY_NAME`/`_NAMESPACE`). That Gateway must
  have a listener of protocol `TLS`, mode `Passthrough`, that admits
  TLSRoutes, on the port `RAILGRID_ADDON_PUBLIC_PORT` names (without an
  add-on Gateway, `RAILGRID_APP_PUBLIC_PORT`). An add-on Instance's host is
  below `RAILGRID_ADDON_BASE_DOMAIN` when that is set, else below the apps
  domain, and kcp has to resolve it to that Gateway. A Gateway behind an
  edge that ends TLS (a Cloudflare tunnel) cannot be it; an add-on Gateway
  inside the cluster, next to kcp, can, with the add-on hosts resolving to
  it there and no public DNS. Tenant network policies admit its namespace.
- **Serving certificate.** A Template that declares
  `railgridAddonServingSecret` in its schema gets one: the controller issues
  a certificate for the Instance's hostname (the one it computes, never one
  read from the values), for server use only, from the add-on endpoint CA,
  writes it with its key and the CA of kcp's client certificate
  (`RAILGRID_INFRASTRUCTURE_KCP_CLIENT_CA_FILE`, the one this add-on believes
  kcp by) to the runtime Secret `<instance>-addon-serving`, stamps that name
  into the values, and issues it again 30 days before its 90 end. The key is
  generated by the add-on and written only to the runtime cluster. The CA
  must be one kcp trusts (`--virtual-resource-endpoint-ca-file`, the hub's
  `--kcp-addon-ca-file`), and should be its own, not the one that signs
  kcp's client certificate, name-constrained to the apps domain: whoever
  holds it can be any add-on to kcp at a name it permits. The operator
  keeps one per Platform (Secret `<platform>-addon-endpoint-ca`,
  constrained to the add-on domains) and adds it to kcp's trust bundle;
  `make addon-endpoint-certs` makes one for the dev loop.
- **Kubeconfig.** A Template's `secretFiles` values object declares slots;
  each slot's value names a Secret in the workspace's `default` namespace,
  which the controller copies, every key, to the runtime Secret
  `<instance>-file-<slot>` for the Template to mount, and withdraws when the
  slot is emptied, the Secret goes, or the Instance is deleted. Only Secrets
  the export's claim reaches can be named (`railgrid.ai/owner:
  infrastructure`); a member who may write an Instance may read those
  already. The `addon` Template's `secretFiles.kubeconfig` names the Secret
  the hub writes for an AddonRequest in the workspace: the one its
  `status.kubeconfigSecret` names (`<add-on>-server-kubeconfig`, the add-on
  being `status.addon`). The slot is required in production mode only; with
  it empty, the kubeconfig and serving-certificate volumes are optional.

The pod gets `RAILGRID_ADDON_KUBECONFIG`, `RAILGRID_ADDON_URL`
(`https://<host><RAILGRID_ADDON_PUBLIC_PORT>`), `RAILGRID_ADDON_TLS_CERT_FILE`,
`RAILGRID_ADDON_TLS_KEY_FILE`, `RAILGRID_ADDON_KCP_CLIENT_CA_FILE` and `PORT`,
and reaches kcp at the kubeconfig's server. Its image must run as a numeric
user (the pod is `runAsNonRoot`); the scaffold's Dockerfile does.

Two things outside this add-on must hold for an add-on in the runtime
cluster to work: kcp's shard URL (`--shard-external-url`,
`--shard-virtual-workspace-url`, the hub's `--kcp-shard-*-url`) must be one
the pod reaches, because the add-on watches its export through the
APIExportEndpointSlice, which carries it; and the kubeconfig's server must
resolve in the cluster. The dev loop sets both to the console's URL, which
CoreDNS in the kro kind cluster answers with the host.

**Development mode.** The project's sandbox runs `go run . run` in
`${railgrid.devImage.addon}` (Go and Node: `deploy/Dockerfile.addon-dev`,
`ghcr.io/railgrid/railgrid-addon-dev:<release>`; the infrastructure add-on's
`RAILGRID_DEV_IMAGE_ADDON` overrides it, and the dev loop loads one built
from the checkout, `make addon-dev-kind-load`) with the same wiring once
`secretFiles.kubeconfig` is set (the Apps add-on asks for the project's
development add-on, an AddonRequest `<project>-dev`, when the project is
created, and sets it); without one it builds and stays up for commands.
Before it starts the add-on, the start command builds its pages
(`portal/`: `npm ci` when `node_modules` is missing, `vite build`), starts
`vite build --watch` in the background and sets `RAILGRID_ADDON_UI_DIR` to
`portal/dist`, which the SDK serves from disk on every request: a synced
change under `portal/` fires no reload rule and restarts nothing, and the
console shows the rebuilt bundle without a Go build. A synced `*.go` or
`crds/*.yaml` change fires a reload rule whose only effect is restarting
the process, so the add-on reinstalls its API; the rule runs `true`, since a
failing reload command leaves the sync unapplied and every exec refused. A
changed `portal/package.json` or `package-lock.json` runs `npm ci` and
restarts. The start command writes no source: the dev agent refuses
commands once a synced file changed under it, so generated code is printed
by the scaffold's `make generated` and written as source; `node_modules`
is never synced and only `portal/dist/.gitkeep` of the build directory is.
The toolchain gets what the overlay gives a Go sandbox (`devToolchains` in
`utils/backend/kro/devoverlay.go`): `GOPATH`, `GOMODCACHE`, `GOCACHE` and
npm's cache on an emptyDir (10Gi) both the app and the executor mount, and
2 CPU / 3Gi limits for both. Measured in those limits, a cold build of the
scaffold is 7s for its pages (`npm ci` and the typechecked build) and 118s
for Go (`go build ./...`, modules downloaded), 2.7Gi of cache, without an
OOM kill. The Template's exec limit is 600s, the provider's ceiling. The
scaffold is `railgrid/scaffold-addon` and its workflow builds the `addon`
component's image, pages included.

Since every project starts as the scaffold its Template pins, the image
does not leave that cold build to each of them. One image serves the three
add-on Templates, so it carries the union of the caches of the three
scaffolds' builds (base, database and backend; the flavours add only
`github.com/lib/pq` and the SDK's database package to the base's graph) at
`/railgrid/cache`: 3.0Gi (0.4Gi of modules, 2.6Gi of Go build cache, 20Mi
of npm's), warmed at image build time by what the sandbox and the assistant
run on a new project (`go mod download`, `go build ./...`, `go vet ./...`,
`go test ./...`, the pages, and `go run`'s binary), before and after the
pages exist, each scaffold in turn in `/workspace` and the base's last. A
flavour's tests that need a database skip during the build. Go keys a build
cache entry by the absolute directories it compiled, so the image warms in
`/workspace` with this profile's `GOPATH`, `GOMODCACHE` and `GOCACHE` and
the sandbox's user (`TestAddonDevImageWarmsWithTheToolchainEnv` holds the
Dockerfile to the profile). The cache volume hides the image's copy, so the
profile adds an init container on the dev image that copies it into the
volume when the volume is empty (`railgrid-dev-cache-seed`, 15 to 35s on the
dev loop's kind node, longer while other sandboxes copy too); an image with
nothing at `/railgrid/cache` starts with an empty volume, as before. A
project whose `go.mod`, `go.sum` and `portal/package-lock.json` are its
scaffold's compiles only its own packages: the dev add-on of a base project
is bound 50 to 100s after the project is created instead of 150s, and the
first `go vet ./...` or `go test ./...` takes about a second instead of
21s. A dependency the scaffolds do not have downloads and compiles as
before, on top of the seeded caches.

The image is warmed on the scaffolds the three Templates pin
(`spec.development.scaffold`). A Template names its scaffold's flavour, not
a ref: its `ref` is the token `${railgrid.scaffold.<flavour>}`, which the
add-on resolves when it seeds the Templates (`utils/catalog/scaffold.go`).
A release build resolves it to the flavour's tag of its own version
(`v0.4.0`, `database-v0.4.0`, `backend-v0.4.0`), which
`publish-addon-scaffold.yaml` creates from the same commit, so a release
pins its own scaffolds without anyone naming a tag before it exists; any
other build resolves it to the flavour's branch (`main`, `database`,
`backend`), the newest release's export. `make docker-build-addon-dev` and
the dev loop's `make addon-dev-kind-load` fetch the branches
(`hack/addon-dev-scaffold.sh`) and pass each as a build context
(`scaffold-base`, `scaffold-database`, `scaffold-backend`); the local
image's tag is a digest of the Dockerfile, the Go base image and the three
scaffolds' lock files. A release warms it on its own three exports, one
architecture per native runner.

### What a Template provides

Every Template says, in data and not in prose, what an Instance of it (and a
project built on it) has: `spec.provides`, three lists of names from closed
vocabularies (`apis/v1alpha1/types_template.go`, each value documented
there). It is a statement about the graph, like `spec.exposure`; the graph
still has to carry what it says. Because every value is an enum, the Apps add-on
can show the declaration to its planning model and in the New-project catalog
without passing on anything a Template author wrote.

| Field | Value | Means |
|-------|-------|-------|
| `persistence` | `WorkspaceObjects` | objects of the add-on's own kinds (KRM), stored by kcp in each workspace that uses it; every add-on has it |
| | `RelationalDatabase` | a PostgreSQL of the Instance's own, in its graph on a persistent volume |
| | `DatabaseConnection` | relational data in a separate `database` Instance, connected through `connections.database` |
| | `Cache` | a Redis of the Instance's own; not durable |
| | `CacheConnection` | a separate `redis-cache` Instance, connected through `connections.cache` |
| | `Files` | files on a volume, when they are what the Instance is for (a coding workspace) |
| | `None` | nothing kept; stands alone |
| `compute` | `WebServer` | a web process serving the pages; alone, the whole app |
| | `BackendTier` | a backend service of its own beside the web process |
| | `AddonServer` | an add-on server reached through kcp: verbs, assistant tools, status reconcilers |
| | `AddonEndpoints` | the add-on's backend endpoints (the SDK's `Endpoints`), answers across many objects |
| | `BackgroundReconciler` | reconcilers that do work of their own when objects change (derive data, plan, sync) |
| | `Worker` | a long-running process with no URL |
| | `ScheduledJob` | a container that runs on a schedule and exits |
| | `PackagedService` | ready-made software run as it is (Postgres, Redis, a browser, a search engine) |
| | `Sandbox` | a private workspace running commands on synced source |
| `userInterface` | `ConsolePages` | pages inside the console (add-ons) |
| | `Website` | its own website on its own URL |
| | `None` | no pages; stands alone |

```yaml
spec:
  exposure: public
  provides:
    persistence:
      - name: WorkspaceObjects
      - name: RelationalDatabase
    compute:
      - name: AddonServer
    userInterface:
      - name: ConsolePages
```

The CRD rejects unknown values and a `None` beside another value; the
controller (`ValidateProvides`, reason `InvalidSpec`) also holds the
declaration to the schema: `AddonServer` exactly when the schema declares
`railgridAddonServingSecret` (what the Instance controller acts on), the
add-on-only values (`WorkspaceObjects`, `AddonEndpoints`,
`BackgroundReconciler`, `ConsolePages`) only with it, a connection only with
its `connections.*` input, `Website` only when the Template is publishable.
`spec.provides` is optional for a Template an operator adds; readers then
assume nothing. Every seed Template declares it, and
`utils/backend/kro/provides_test.go` ties each seed's declaration to its graph
(a Postgres StatefulSet and the URL wiring for `RelationalDatabase`, a Redis
one for `Cache`, a CronJob for `ScheduledJob`, an HTTPRoute for `Website`, ...).

| Template | persistence | compute | userInterface |
|----------|-------------|---------|---------------|
| `addon` | WorkspaceObjects | AddonServer | ConsolePages |
| `addon-database` | WorkspaceObjects, RelationalDatabase | AddonServer | ConsolePages |
| `addon-backend` | WorkspaceObjects, RelationalDatabase | AddonServer, AddonEndpoints, BackgroundReconciler | ConsolePages |
| `application` | RelationalDatabase | WebServer, BackendTier | Website |
| `simple-webapp` | DatabaseConnection, CacheConnection | WebServer | Website |
| `worker` | DatabaseConnection, CacheConnection | Worker | None |
| `cron-job` | DatabaseConnection, CacheConnection | ScheduledJob | None |
| `database` | RelationalDatabase | PackagedService | None |
| `redis-cache` | Cache | PackagedService | None |
| `browser` | None | PackagedService | None |
| `searxng` | None | PackagedService | Website |
| `universal-coding-sandbox` | Files | Sandbox | None |

The Apps add-on's tests fail when two Templates a project can be created from or
switched to have identical facts (`TestSeedTemplatesAreDistinguishableByFacts`):
a new Template must say what sets it apart.

### Generated Secret values

A password, cookie secret or token a Template needs is not minted by a Job in
its graph: kro recreates a completed Job its TTL removed, and one without a
TTL stays in the namespace for good. The Secret stays in the graph (kro
creates it with its static keys and removes it with the Instance) and names
each generated key in an annotation:

```yaml
- id: credentials
  template:
    apiVersion: v1
    kind: Secret
    metadata:
      name: ${schema.spec.name}-db-credentials
      annotations:
        generate.infrastructure.railgrid.ai/password: 'random:lowernum:24'
        generate.infrastructure.railgrid.ai/uri: 'template:postgres://appuser:{{password}}@${schema.spec.name}-db:5432/appdb'
    stringData:
      host: ${schema.spec.name}-db
```

`random:<lowernum|alnum>:<length>` and `bytes:<base64|hex>:<n>` generate a
value; `template:<text>` renders text with `{{key}}` replaced by a generated
key of the same Secret (kro has already substituted its `${...}`). The kro
backend refuses a Template with a malformed annotation and labels the Secret
`infrastructure.railgrid.ai/generate-secret: "true"`; the generated-secret
controller (`operators/secretgen`) writes the keys the live Secret lacks, once.
A key with a value is never rewritten, so nothing rotates. A workload that
reads a generated key waits in `CreateContainerConfigError` for the moment
between kro creating the Secret and the controller filling it.

### Three add-on Templates

| Template | Instance kind | What it adds | Scaffold |
|----------|---------------|--------------|----------|
| `addon` | `Addon` | nothing: its data is objects in the workspace (KRM), its kinds | `scaffold-addon` at `v*` |
| `addon-database` | `DatabaseAddon` | a relational database (Postgres), reached through its verbs | `scaffold-addon` at `database-v*` |
| `addon-backend` | `BackendAddon` | the same Postgres, plus backend endpoints and a background reconciler (declared compute) | `scaffold-addon` at `backend-v*` |

All three run one server through kcp on one port: pages, kinds, verbs, MCP
tools and backend endpoints alike, so the Template exposes nothing else.
`addon-backend` is `addon-database` at the platform level, the same graph,
schema and development block; the backend endpoints and the controller are
the add-on's own code. It exists because a Template names one scaffold.
Templates are plain files and cannot include one another, so
`utils/backend/kro/addontemplates_test.go` fails when the add-on wiring of
the database flavours (inputs and validation, the development component and
its reload rules, verbs, Service, TLS route, status, and the workload but for
the database URL) differs from `addon.yaml`'s, or when `addon-backend` and
`addon-database` differ beyond scaffold, declared compute, names and prose.
The Apps add-on knows an add-on Template by its schema declaring
`railgridAddonServingSecret`, as the Instance controller does, not by its
name; `spec.provides.compute` lists `AddonServer` exactly then.

**The database.** Each Instance of a database flavour has its own Postgres in
its graph, as the `application` Template does, so a project's development
sandbox (one Instance, `<project>-dev`) and its production add-on each get
one, with separate data. A `StatefulSet` `<name>-db` with one
`ReadWriteOnce` claim (`database.size`: small 1Gi, medium 5Gi, large 20Gi;
`database.version`: 16 or 17; both fixed once the Instance exists, the
Template's `railgrid.ai/immutable-inputs`), a Service, and a Secret
`<name>-db-credentials` whose passwords and URI the add-on generates once
and never rotates (see "Generated Secret values"); kro sees none of them. The image's own user, `postgres`, is
the server's superuser: its password (`admin-password`) is read by the
Postgres container alone. The add-on connects as `addon`, a login role
with no superuser, `BYPASSRLS`, `CREATEDB` or `CREATEROLE` that owns the
database `addon`: an owner may create its tables, indexes and policies in
the `public` schema (which Postgres 15 and later give to the database's
owner) and enable, force and lift row-level security on them, all the
SDK's migrations do (`pkg/addons/sdk/database`), and, in development mode
only (`RAILGRID_ADDON_DATABASE_DISPOSABLE=true` on the add-on container),
drop `public` and create it again when the migrations diverged from what it
applied. Postgres applies no
row-level security to a superuser, so this is what makes the SDK's
per-workspace policies hold. A script in the ConfigMap `<name>-db-init`
creates the role and the database, idempotently, when the image initializes
an empty volume, on a server listening on its socket only; the readiness
probe passes on TCP and only once `addon` owns `addon` without those
attributes, so a half-done initialization shows on the database, not in
the add-on. The server gets
`RAILGRID_ADDON_DATABASE_URL` (`postgres://addon:…@<name>-db:5432/addon?sslmode=disable`)
from that Secret's `uri` key, in both modes; the status names the Secret
(`databaseSecretRef`), never its values. The commands a development sandbox
runs through `exec` do not get it: the executor never inherits the server's
environment. The add-on's workload names the StatefulSet, so kro creates it
only after Postgres is ready (`pg_isready` over TCP); a restart of the
database later is the SDK's to wait out.

The database's pods carry `railgrid.ai/ingress-policy: template`, and a
NetworkPolicy `<name>-db` admits only pods labelled `app: <name>` (the
add-on's, production's or the sandbox's) on 5432. The workspace-wide
isolation policy (`RAILGRID_TENANT_NETWORK_POLICY_ENABLED`) selects every pod
of the namespace except those carrying that label: NetworkPolicies add up,
and one admitting the whole namespace would undo the narrower one. A Template
that sets the label must ship a policy selecting the pod
(`TestSeedTemplatesOwnIngressPodsHaveAPolicy`).

**Data lifetime.** The data survives restarts of either pod, a redeploy of
the add-on (a new image) and `update_instance`. Deleting the Instance deletes
it: the StatefulSet's `persistentVolumeClaimRetentionPolicy.whenDeleted:
Delete` takes the claim with it, and what happens to the volume is the
storage class's reclaim policy (`Delete` for dynamically provisioned ones).
A kept claim would greet a recreated Instance, whose Secret has a new
password, with the old data. For the same reason switching a project's
Template replaces its sandbox's database. There is no backup: nothing
snapshots or dumps the database. An add-on that needs its data elsewhere
exports it itself (a verb), and an operator with access to the runtime
cluster can `pg_dump` from the Postgres pod or snapshot the volume with the
cluster's CSI driver.

## Private apps

An Instance whose Template has the `access` input is served behind the
platform's access gate (`railgrid-access-proxy`, built here from
`access-proxy/` into the image `deploy/Dockerfile.access-proxy` makes): the
HTTPRoute always points at it, and with `access: private` it lets in only a
browser it has signed in. Its hub side lives in the hub's authentication
virtual workspace (`pkg/virtual-workspaces/authentication/apps.go`), and who
may see an app is kcp RBAC and nothing else.

1. A browser without a gate session is sent to
   `<hub>/services/authentication/apps/gate/authorize` with the Instance
   (cluster, `infrastructure.railgrid.ai`, `instances`, name), the gate's
   callback on the app's host and a state nonce the gate also keeps in a
   short cookie bound to that state.
2. The hub has no session of its own: the person's is the console's (a
   bearer in its page). So it sends the browser to the console's
   `/app-access`, which signs the person in first if need be
   (Dex or a static token, back to the same page) and then posts the request
   with their bearer to `/services/authentication/apps/grant`.
3. The hub reviews the bearer (TokenReview) and asks kcp, in the Instance's
   workspace, whether that person may `get` `instances/access` of it
   (SubjectAccessReview). Workspace members may: the hub's role for the
   add-ons a workspace bound grants every resource the export lists. Anyone
   else needs a binding someone in the workspace wrote. No is a 403 page that
   says who is signed in, never another round of sign-in.
4. Yes, and only if the callback's host is the host the Instance is served on
   (`spec.values.expose.fqdn`), the browser is sent back to the callback with
   a one-use code (two minutes). Any other callback, a query or fragment on
   it, plain http, or an Instance with no app is refused: the hub never
   redirects anywhere but an app's own callback.
5. The gate checks the state against its cookie, spends the code
   server-to-server at `<hub>/services/authentication/apps/gate/exchange`
   (bound to the Instance and the host: a code minted for another app or host,
   expired or replayed is 410 and the gate signs the browser in again) and
   sets its own `__Host-railgrid-app-session` cookie for the 15 minutes the
   hub grants, which is how long a revoked binding still lets someone in.

There is no signed assertion and no key to distribute: the code is opaque and
one-use, and the gate learns who signed in from the hub over its own
connection. The gate holds no credential. Codes live in the hub's memory, so a
hub with more than one replica needs them shared.

A browser that is not a person's (the shared preview browser looking at a
private preview, the thumbnail of a project card) cannot sign in. Its caller
calls the `access` verb instead: kcp let it (a member, or an add-on that
claims `instances/access`, as the Apps add-on does), so the add-on asks the hub,
as itself, for a one-use handoff (`/services/authentication/apps/handoff`,
which only this add-on's workspace may call). The browser opening it holds a
short hub cookie for that one app, which step 2 honours in place of the
console's session; the URL is spent once and lasts a minute.

`RAILGRID_ACCESS_HUB_PUBLIC_URL` is where the browser goes and
`RAILGRID_ACCESS_HUB_URL` where the gate reaches the hub (Tilt: the console,
and `host.docker.internal:6443` from the kind cluster). Both are origins: the
gate appends `/services/authentication/apps/...` itself, routes of the hub's
authentication virtual workspace, which kcp forwards to the hub. Sharing an app
with someone outside the workspace is a binding granting `get` on
`instances/access` for it, written by a member with their own credentials;
the add-on writes no RBAC for it (the apps README, "Sharing, publishing and
Railgrid Auth").

### Railgrid Auth

A Template that declares `railgridAuth` (application) wires the gate's
Railgrid Auth mode: with the Instance's `railgridAuth` input on, the gate
serves `/__railgrid/auth/login`, `/logout`, `/session` and the identity
callback on the app's origin, keeps a hub-signed assertion in its own
`__Host-railgrid-app-auth` cookie, and hands it to the app's `/api` as
`X-Railgrid-App-Identity` (stripping any a browser sent). The hub side is
`pkg/virtual-workspaces/authentication/apps_identity.go`:

- `<hub>/services/authentication/apps/identity/authorize`: the gate's redirect, with the
  Instance, the app's identity (`app_id`, `<project uid>/<environment>`), its
  callback and a PKCE challenge. The browser goes on to the console's page,
  which posts it to `/services/authentication/apps/grant` with the person's
  bearer, as for the gate's own sign-in. The hub asks kcp whether the person
  may get the Instance's `access` subresource, and, for any environment but
  production, the Instance itself (members only); it requires a Railgrid
  account, `app_id` equal to the Instance's `railgridAuthAppID`, and the
  callback on the Instance's host. It mints a one-use code (two minutes).
- `<hub>/services/authentication/apps/identity/exchange`: the gate redeems the code with its
  PKCE verifier. Everything is asked again; the answer is an EdDSA JWT for
  fifteen minutes: `iss` `<hub origin>/services/authentication/apps/identity`, `aud` and
  `railgrid_app_id` the app's identity, `railgrid_environment`,
  `railgrid_instance_uid` (the UID this add-on stamps), `name` (the
  account's display name) and an opaque `sub`, an HMAC of the account and
  the app, so two apps cannot tell they share a person.
- `<hub>/services/authentication/apps/identity/jwks`: the public keys, the signing key first.

The keys are the hub's, in the Secret `railgrid-hub/railgrid-app-identity-keys`
of `root:railgrid:system:controllers`, created on first use and shared by
every replica (rotation: `KCPIdentityKeys` in `apps_identity_kcp.go`). The
issuer is the hub's external URL's origin, which must be what
`RAILGRID_ACCESS_HUB_PUBLIC_URL` says: the gate and the app's SDK compare
them exactly. The app's API pod fetches the JWKS at the issuer, so it must
reach the hub's public address. The identity codes, like the gate's, are in
the hub's memory.

## What it does in a workspace that binds it

The export claims `secrets` labelled `railgrid.ai/owner: infrastructure` (an
Instance's pull credential and bridged Secrets), and `tokenreviews` and
`subjectaccessreviews` to review the callers of every verb, `mcp` and `ui`.

## The dev agent

`dev-agent/` is the one binary behind every development component the dev
overlay (`utils/backend/kro/devoverlay.go`) synthesizes. An init container
copies it out of its image (`deploy/Dockerfile.dev-agent`, scratch) into the
component's toolchain image, where it runs in three modes: the coordinator
(no flag, its own container: the control API on :7070 behind the control
token, exec sessions on :7071), `--runtime-supervisor` (the app container:
the start and reload commands) and `--executor` (exec'd commands, without the
app's environment). The overlay is its contract: the ports, paths and
`RAILGRID_DEV_*` variables there are what it reads.

Start and reload commands run as `/bin/sh -c` with the app container's
environment, never through a login shell: on a Debian image `/etc/profile`
resets PATH and drops the toolchain the image put there (`go: not found`). An
exec'd command gets a fixed environment plus the executor container's PATH and
toolchain locations (`GOPATH`, `GOCACHE`, `GOTOOLCHAIN`, ...), nothing else.

It builds for Linux only and imports only the standard library and
`golang.org/x/sys` (a test enforces it). `make test` covers it on Linux; from
another host `make vet lint` cover it for Linux and `make test-dev-agent` runs
its tests in a container. `make docker-build-dev-agent` builds the release
image; the dev loop runs `make run-infrastructure INFRASTRUCTURE_DEV_AGENT_IMAGE=local`,
which builds it from the checkout and loads it into the kind cluster under a
tag of its sources' digest before the add-on starts.

## Changing the API

`make codegen` regenerates deepcopy, the two CRDs and the APIResourceSchemas,
and updates the schema names in `assets/kcp/apiexport.yaml`. A verb needs an
entry there, a request kind in `apis/v1alpha1/subresources.go`, and a row in
the verb table. Schema names come from the commit at `HEAD`, so commit between
two schema changes.

## Not here yet

Left in the v1 provider until there is something to run them against:

- The operator mode, the `InfrastructureProvider` kind, and the Helm chart.
- The coding-sandbox flow, and publishing the dev agent and
  universal images from a release (`make docker-build-dev-agent
  docker-build-universal-dev` build them; nothing pushes them yet).
- Metering, the dashboard tile, and cross-provider callers of the verbs (the
  verbs authorize the caller only, there is no claim-based path).
- The kro runtime in the e2e suite: it runs the stub backend only.
