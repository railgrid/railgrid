# railgrid-operator

The Helm chart of the Railgrid operator. The operator installs and runs
Railgrid on the cluster it is deployed to, from four kinds of
`operator.railgrid.ai/v1alpha1`: `Platform`, `PlatformAddon`,
`RuntimeCluster` and `PlatformService`. What each controller does is in
[`pkg/operator/README.md`](../../../pkg/operator/README.md).

The chart installs the operator and its CustomResourceDefinitions and nothing
else. Railgrid itself starts when you create a `Platform`.

```sh
helm install railgrid-operator deploy/charts/railgrid-operator \
  --namespace railgrid-system --create-namespace
```

## Prerequisites

Kubernetes 1.29 or later. The rest depends on what the `Platform` asks for:

| The Platform has | The cluster needs |
|---|---|
| `spec.kcp.embedded`, managed Dex, managed Postgres (the defaults) | A default StorageClass (or `storageClassName` in the spec) for two volumes: kcp's data and Postgres'. Nothing else from this table's other rows, apart from the Gateway below. |
| `spec.gateway.manageRoutes: true` (the default) | Gateway API with `HTTPRoute` (v1) and `BackendTLSPolicy` (v1, or v1alpha3 on an older release), a Gateway controller that implements both, and a `Gateway` you created: the operator installs neither. See [The Gateway](#the-gateway) below for what the Gateway and the cluster's DNS have to do. |
| `spec.gateway.manageRoutes: false` | No Gateway API. You route to the Services named in `status.services` yourself. |
| `spec.kcp.operator` | [kcp-operator](https://github.com/kcp-dev/kcp-operator) and cert-manager, both installed and running, and an etcd the spec points at: the operator runs none. The shards run the kcp build the hub embeds (`ghcr.io/railgrid/kcp`, tagged with its commit), not the kcp release kcp-operator would pick: they are started with that build's flags and serve the add-ons' custom subresources. `spec.images["kcp"]` overrides it with another build of the same code. |
| `spec.kcp.external` | A kcp you run. The operator publishes the proxy mappings that kcp must load in ConfigMap `<platform>-kcp-hub-mappings`; applying them, and making that kcp trust the platform's issuer, is yours to do. So is giving it the client certificate it presents to the add-ons' servers, Secret `<platform>-kcp-addon-client`: its `tls.crt` and `tls.key` as `--virtual-resource-endpoint-client-cert-file` and `--virtual-resource-endpoint-client-key-file`, and the `ca.crt` of ConfigMap `<platform>-kcp-addon-trust` (the internal CA and the add-on endpoint CA) as `--virtual-resource-endpoint-ca-file`. Without them that kcp cannot serve what an add-on exports through it (its pages, its MCP server). With `spec.kcp.embedded` and `spec.kcp.operator` the operator wires this itself. |
| `spec.database.external` | A Postgres and a Secret with an admin `postgres://` URL. |
| `spec.identity.oidc` | An OIDC issuer with a public client for the platform. |

The operator adds its watches on Gateway API and kcp-operator kinds when it
starts, and only for kinds the cluster serves at that moment. Installed later,
they are still used (a Platform waiting on kcp-operator is looked at again
every 30 seconds), but a route or kcp-operator object that is changed or
deleted is only put back by the next pass: every Platform gets one at least
every 10 minutes, and every PlatformAddon and PlatformService at least every
5. To have such changes noticed at once after installing either on a cluster
where the operator already runs, restart it:

```sh
kubectl -n railgrid-system rollout restart deploy/railgrid-operator
```

### The Gateway

The operator was run end to end with Gateway API v1.5.1 (the standard
channel) and Envoy Gateway v1.8.3; `make e2e-operator` repeats that run on a
kind cluster (`hack/dev/operator-e2e.sh`). Whatever the controller, four
things have to hold, and the operator checks none of them for you:

1. **Listeners that terminate TLS for the hosts of `spec.externalURL` and
   `spec.apiURL`** and admit routes from the Platform's namespace
   (`allowedRoutes`). The platform has two public addresses. `externalURL`
   is the console: the hub serves it, and nothing else, at the root of
   that host. `apiURL` is kcp's API: every `/services` path, the sign-in,
   the MCP endpoints and the billing webhook included; kubeconfigs point at
   it, the identity provider redirects back to it, the console calls it
   across origins. The operator attaches three HTTPRoutes: on the
   console's host, `/dex` to the managed Dex over plain HTTP and everything
   else to the hub's web port; on the API's host, everything to kcp. The
   two TLS backends each get a `BackendTLSPolicy` that names the operator's
   internal CA (ConfigMap `<platform>-internal-ca-bundle`); a controller
   without `BackendTLSPolicy` cannot publish either. With `spec.kcp.operator`
   kcp's front proxy forwards every hub path without authenticating the
   caller (`--unauthenticated-paths`, set by the operator): the hub asks
   kcp who each bearer belongs to itself, and a proxy that authenticated
   the request first would strip that bearer; the sign-in and the billing
   webhook have no credential of kcp's anyway. It allows the console's
   origin (`--cors-allowed-origins`). An external kcp has to be told both
   by its administrator. With `manageRoutes: false`, send the console's host to
   `status.services.console` and the API's to `status.services.frontProxy`
   yourself.
2. **The public URL answers from inside the cluster, under the same host and
   the same port.** The hub and kcp fetch the issuer's discovery document and
   keys from `spec.externalURL` + `/dex`, because that is the issuer the
   tokens name; nothing else is accepted. So from a pod, the host of
   `spec.externalURL` has to resolve to the Gateway, and the Gateway has to
   listen there on the port the URL carries.
   - With a load balancer address that pods can reach and a listener on 443,
     this holds by itself.
   - Where the public name resolves to something pods cannot reach (a NAT
     address, a tunnel, `127.0.0.1` on a development machine), make the
     cluster's DNS answer the name with the Gateway's Service. With CoreDNS
     that is one line in the `Corefile` of ConfigMap `kube-system/coredns`,
     inside the `.:53 { ... }` block:

     ```
     rewrite name exact console.example.com <gateway service>.<namespace>.svc.cluster.local
     ```

   - Where the public port is not the listener's (a port mapping in front of
     the cluster, a NodePort), the URL's port does not exist on the Gateway's
     Service and the hub does not start. Make the listener's port the public
     one: on kind, `hack/dev/operator-e2e.sh` uses one number (31443) as the
     host port, the node port, the listener port and the port of
     `spec.externalURL`.

   A hub that cannot reach the issuer exits and is restarted until it can;
   `HubReady` stays `False` with reason `HubNotAvailable`, and the hub's log
   names the URL it could not fetch.
3. **A certificate the callers trust.** When the listener's certificate is
   not publicly trusted, put the CA bundle (PEM) in a Secret of the
   Platform's namespace and name it in `spec.gateway.caSecretRef`:

   ```sh
   kubectl -n railgrid create secret generic gateway-ca --from-file=ca.crt=./ca.crt
   ```

   The hub and kcp verify the issuer at the public URL against it, and the
   edges add-on hands it to the edge agents it enrolls.
4. **No request timeout on kcp's route.** The operator sets
   `timeouts.request` and `timeouts.backendRequest` to `0s` on the routes,
   on kcp's for watches, `exec`, tunnels and MCP tool calls that stream
   their answer; a controller that ignores `HTTPRoute` timeouts needs its
   own setting for long-lived requests.

### Images

A Platform runs `<spec.imageRegistry>/railgrid-<component>:<spec.version>`
for the hub (`railgrid-hub`), the managed Dex (`railgrid-dex`) and each add-on
(`railgrid-edges`, `railgrid-code`, `railgrid-infrastructure`, `railgrid-ai`,
`railgrid-agents`). `spec.images` overrides one component
with a full image name.

`spec.version` is optional. Left out, the Platform runs the operator's own
release: the chart starts the operator with `--default-version` set to its
`appVersion`, so upgrading the chart upgrades the platform. An installation
that follows a semver range of the chart (a Flux `OCIRepository` with
`ref.semver: ">=0.4.0 <0.5.0"`) therefore moves to each release in that range
by itself. Set `spec.version` to pin the platform independently of the chart. The managed Postgres runs `postgres:17` unless the
spec says otherwise.

`railgrid-dex` is not upstream Dex under another name: it is upstream Dex
with the Railgrid sign-in pages (`hack/dex`), and the operator starts
`/usr/local/bin/dex` in it as UID 1001. `make docker-build-dex-release`
builds it under the name and tag the operator expects; `make
docker-build-operator` builds the operator's own image.

## Two ways to install it

`scope` decides what the operator watches and what it is allowed to touch.

- `scope: cluster` (default). Platforms in every namespace. The chart
  creates a ClusterRole and a ClusterRoleBinding. The operator keeps a cache
  of the Secrets, Services, ConfigMaps, Deployments, StatefulSets and Jobs of
  the whole cluster, so it can read every Secret in it.
- `scope: namespace`. Platforms of one namespace: the release's, or
  `watchNamespace`. The chart creates a Role and a RoleBinding in that
  namespace, passes `--watch-namespace`, and creates nothing cluster-scoped
  except the CustomResourceDefinitions.

```sh
helm install railgrid-operator deploy/charts/railgrid-operator \
  --namespace railgrid --create-namespace --set scope=namespace
```

In both the leader election Lease has a Role of its own in the release's
namespace.

A locked-down install can leave out the rules for what it does not use:
`rbac.gatewayAPI=false` (every Platform has `manageRoutes: false`),
`rbac.kcpOperator=false` and `rbac.certManager=false` (no Platform has
`spec.kcp.operator`).

## CustomResourceDefinitions

The chart ships thirteen:

- the three of `operator.railgrid.ai`, copied from `config/operator/crds`
  (`make sync-operator-chart`; `make verify-operator-chart` fails when the
  copy is stale);
- the ten of `dex.coreos.com` the managed Dex keeps its signing keys, refresh
  tokens and sign-ins in. Dex would create them itself, which takes a
  cluster-wide permission its ServiceAccount is not given. Set
  `crds.dex.install=false` on a cluster that already has them (Helm refuses
  to adopt a CRD another release or Dex itself created) or where every
  Platform uses `spec.identity.oidc`.

They are templates, not files of a `crds/` directory. Helm installs what is
in `crds/` once and never touches it again, so `helm upgrade` would leave an
old schema under a new operator, and the API server silently drops the status
fields an old schema does not know. As templates the CRDs are upgraded with
the operator that needs them. The price of templates is that `helm uninstall`
would delete them, and with a CRD every object of its kind; so each carries
`helm.sh/resource-policy: keep` and stays in the cluster on uninstall
(`crds.keep`). `--skip-crds` has no effect on this chart; use `crds.install`
and `crds.dex.install`.

## Values

| Value | Default | |
|---|---|---|
| `image.registry` | `ghcr.io/railgrid` | |
| `image.repository` | `railgrid-operator` | |
| `image.tag` | `""` | Empty: the chart's `appVersion`. |
| `image.pullPolicy` | `IfNotPresent` | |
| `imagePullSecrets` | `[]` | |
| `nameOverride`, `fullnameOverride` | `""` | |
| `replicaCount` | `1` | More than one needs `leaderElection.enabled`. |
| `scope` | `cluster` | `cluster` or `namespace`, see above. |
| `watchNamespace` | `""` | With `scope: namespace`: the namespace watched. Empty: the release's. Another namespace must exist before the install. |
| `leaderElection.enabled` | `true` | `--leader-elect`. |
| `leaderElection.namespace` | `""` | Namespace of the Lease. Empty: the release's. |
| `rbac.create` | `true` | `false`: no Role, ClusterRole or binding is created. |
| `rbac.gatewayAPI` | `true` | Rules for `HTTPRoute` and `BackendTLSPolicy`. |
| `rbac.kcpOperator` | `true` | Rules for kcp-operator's `RootShard`, `Shard`, `FrontProxy`, `Kubeconfig`. |
| `rbac.certManager` | `true` | Rule for cert-manager's `Issuer`. |
| `serviceAccount.create` | `true` | |
| `serviceAccount.name` | `""` | Empty: the release's full name. |
| `serviceAccount.annotations` | `{}` | |
| `crds.install` | `true` | The three `operator.railgrid.ai` CRDs. |
| `crds.dex.install` | `true` | The ten `dex.coreos.com` CRDs. |
| `crds.keep` | `true` | Leave the CRDs in the cluster on `helm uninstall`. |
| `metrics.enabled` | `true` | Prometheus `/metrics` over plain HTTP, and the pod's `prometheus.io/*` annotations. |
| `metrics.port` | `9090` | |
| `health.port` | `8081` | `/healthz` and `/readyz`. |
| `logLevel` | `2` | klog `-v`. |
| `extraArgs` | `[]` | Appended to the operator's arguments. |
| `extraEnv` | `[]` | |
| `resources` | 50m / 128Mi requests, 512Mi memory limit | With `scope: cluster` on a cluster with many Secrets, raise the memory. |
| `podAnnotations`, `podLabels` | `{}` | |
| `podSecurityContext` | non-root 65532, `RuntimeDefault` seccomp | The defaults meet the `restricted` Pod Security Standard. |
| `securityContext` | no privilege escalation, read-only root, all capabilities dropped | |
| `priorityClassName` | `""` | |
| `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints` | empty | |

## A minimal Platform

Embedded kcp, the managed Dex and the managed Postgres: the Gateway is the
one thing it needs from the cluster. `public` is a Gateway you created, with
an HTTPS listener for `console.example.com` that pods reach under that name
too ([The Gateway](#the-gateway)). A port other than 443 is part of the URL:
`https://console.example.com:8443`.

```yaml
apiVersion: operator.railgrid.ai/v1alpha1
kind: Platform
metadata:
  name: railgrid
  namespace: railgrid
spec:
  version: v2.0.0
  externalURL: https://console.example.com
  apiURL: https://api.example.com
  kcp:
    embedded: {}
  gateway:
    parentRef:
      name: public
      namespace: gateway-system
    # Only when the Gateway's certificate is not publicly trusted:
    # caSecretRef:
    #   name: gateway-ca
    #   key: ca.crt
```

```sh
kubectl -n railgrid get platform railgrid
kubectl -n railgrid get platform railgrid -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
```

### Signing in

With no connector in `spec.identity.dex`, Dex has one local user,
`admin@railgrid.local`, who is also the platform's manager unless
`spec.hub.managementUsers` names others. Its password is generated once and kept in the Secret `<platform>-dex-admin` under `password`:

```sh
kubectl -n railgrid get secret railgrid-dex-admin -o jsonpath='{.data.password}' | base64 -d
```

To change the password, edit that key; the operator rehashes it and restarts
Dex. Configuring a connector turns the local user off.

### An add-on and its runtime cluster

A `PlatformAddon` is named after the add-on it runs. The infrastructure
add-on runs tenant workloads through kro on a `RuntimeCluster`, which may be
this cluster or another one.

On this cluster nothing has to be prepared. The operator creates a
ServiceAccount for the add-ons, binds it to `cluster-admin` and writes the
kubeconfig itself (with `rbac.localRuntimeCluster`, on by default):

```yaml
apiVersion: operator.railgrid.ai/v1alpha1
kind: RuntimeCluster
metadata:
  name: local
  namespace: railgrid
spec:
  local: {}
  # Optional: an account of your own, already granted what the add-ons need,
  # instead of the one the operator provisions.
  #   local: {serviceAccountName: runtime-cluster}
```

For another cluster, give it a kubeconfig. The kubeconfig must carry its
credentials inline: a token or
`client-certificate-data`, and `certificate-authority-data`. One that names
files or runs a command (`exec`) is refused.
`kubectl config view --minify --flatten` produces the inline form.

```sh
kubectl -n railgrid create secret generic apps-cluster \
  --from-file=kubeconfig=./apps-cluster.kubeconfig
```

```yaml
apiVersion: operator.railgrid.ai/v1alpha1
kind: RuntimeCluster
metadata:
  name: apps
  namespace: railgrid
spec:
  kubeconfigSecretRef:
    name: apps-cluster
    key: kubeconfig
  # kro.managed defaults to true: the operator installs kro v0.9.3 there.
  gateway:
    # A Gateway on the runtime cluster, yours, that serves *.apps.example.com.
    name: apps
    namespace: gateway-system
    appBaseDomain: apps.example.com
---
apiVersion: operator.railgrid.ai/v1alpha1
kind: PlatformAddon
metadata:
  name: infrastructure
  namespace: railgrid
spec:
  platformRef:
    name: railgrid
  runtimeClusterRef:
    name: apps
```

**Add-ons run as Instances.** The `addon`, `addon-database` and
`addon-backend` Templates run an add-on that kcp forwards requests to. kcp
reaches it over TLS that must arrive at the add-on's server as kcp opened
it, client certificate included, so its route is a `TLSRoute` (Gateway API
v1.5 or later) on a Gateway listener of protocol `TLS` in mode
`Passthrough`. Until the cluster serves `TLSRoute`, kro keeps those three
Templates Inactive. A Gateway behind an edge that ends TLS, such as a
Cloudflare tunnel, cannot carry the route. Name a second Gateway for
add-ons, one inside the cluster that kcp reaches directly:

```yaml
spec:
  gateway: {name: apps, namespace: gateway-system, appBaseDomain: apps.example.com}
  addonGateway:
    # Yours too: a listener of protocol TLS, mode Passthrough, that admits
    # TLSRoutes. kcp must resolve *.addons.apps.example.com to it; the names
    # need no public DNS.
    name: addons
    namespace: envoy-gateway-system
    baseDomain: addons.apps.example.com
```

Without `addonGateway` the add-ons' TLSRoutes attach to `gateway`, which then
needs that TLS listener on its own port. Either way the operator keeps a CA
for the add-ons' serving certificates, Secret `<platform>-addon-endpoint-ca`,
name-constrained to the add-on domains, hands it to the infrastructure add-on,
and makes kcp trust it next to the internal CA (ConfigMap
`<platform>-kcp-addon-trust`, which embedded kcp and kcp-operator's shards
mount; a change restarts them). An external kcp has to be given that bundle
as `--virtual-resource-endpoint-ca-file` by its administrator.

The infrastructure add-on acts on that cluster with this kubeconfig alone
(or, on a local cluster with an account of your own, as that account), so
its credential must be allowed, cluster-wide: to create, label and
**delete** namespaces (each workspace's runtime namespace goes with its last
Instance); to get, create, update, delete and **list/watch** Secrets (the
copies it bridges are watched, filtered by label); to get and update
ServiceAccounts; to manage kro `resourcegraphdefinitions` and each Template's
runtime kind; to list and delete pods and get and delete Jobs; and, with
tenant network isolation on, to manage and **list/watch** NetworkPolicies. The
add-on's README has the full table. A cluster-admin kubeconfig covers it.

Add-ons that build on others wait for them: `agents` needs `ai` and `edges` (and
optionally uses `infrastructure` and `code`). Create a `PlatformAddon` for each;
the order you create them in does not matter.

### A platform service

A `PlatformService` runs a program that is not an add-on: one with an API of
its own in kcp that tenants do not bind from the catalog, such as a model
gateway that gives every workspace an allowance. The operator asks the hub
for a workspace for it, hands it a kubeconfig for that workspace and runs
your image. It knows nothing else about the program, so the arguments are
yours:

```yaml
apiVersion: operator.railgrid.ai/v1alpha1
kind: PlatformService
metadata:
  name: switchboard
  namespace: railgrid-system
spec:
  platformRef:
    name: railgrid
  displayName: Switchboard
  image: ghcr.io/example/switchboard:v0.1.0
  imagePullSecrets:
  - name: ghcr
  init:
    args: ["kcp-init", "--admin-kubeconfig=$(KUBECONFIG)", "--kcp-system-workspace=$(RAILGRID_SERVICE_WORKSPACE)", "--output-dir=/var/run/railgrid/kcp"]
  args: ["--mode=kcp", "--public-url=$(RAILGRID_SERVICE_PUBLIC_URL)", "--kubeconfig=/var/run/railgrid/kcp/control.kubeconfig"]
  ports:
  - name: proxy
    port: 8080
    hostname: models.example.com
  - name: health
    port: 8081
  probe:
    port: health
    path: /readyz
```

`hostname` is a host of the service's own, not the Platform's: the Gateway
needs a listener and a certificate for it. What the service then does in
tenants' workspaces is not decided here. A platform manager writes a
`WorkspaceSeed` in the management console (Management, Seeds), which also
shows the service's workspace and its objects (Management, Services).

### Metering

`spec.metering` installs [contrib-metering](https://github.com/railgrid/contrib-metering):
plans, usage, limits and Stripe billing. The operator asks the hub for the
workspace `root:railgrid:system:services:metering`, runs `metering init`
there, runs the controller, the enforcement webhook and the audit sink next
to the hub, provisions the ledger database from `spec.database`, and
configures every kcp shard to call the webhook (as kcp's global validating
webhook) and the audit sink. The image is not part of a release, so it is
named here:

```yaml
spec:
  metering:
    image: ghcr.io/railgrid/contrib-metering:v0.0.14
    defaultPlan: free
    billing:                       # optional: without it nothing is sold
      secretRef:
        name: metering-stripe      # keys apiKey and webhookSecret
```

The Plans and the MeteringConfigs that say which resources count are yours
to apply into the workspace, with the kubeconfig in
`status.metering.kubeconfigSecretRef`; `docs/billing.md` in the Railgrid
repository walks through Stripe. `MeteringReady` reports the install and is
no part of `Ready`: metering fails open, so nothing waits for it.

## What is not deleted

`helm uninstall` removes the operator and leaves the CRDs (`crds.keep`), and
therefore every Platform and what it runs. Nothing reconciles them until an
operator is installed again.

Every `Platform`, `PlatformAddon`, `PlatformService` and `RuntimeCluster`
carries the finalizer `operator.railgrid.ai/cleanup`. Deleting one waits for
what the operator has to do first:

- **A `Platform` waits for what runs for it.** While a `PlatformAddon` or a
  `PlatformService` of its namespace names it, it stays, with `Ready` False
  and reason `DependentsExist`, and kcp, the hub and the database keep
  running so that those can clean up in kcp. Delete them first, or together
  with it; it goes once the last is gone. Deleting the namespace works too.
- **A `RuntimeCluster` waits for the add-ons that deploy to it.** While a
  `PlatformAddon` names it in `spec.runtimeClusterRef`, it stays, with
  `Ready` False and reason `InUse`.
- **A `PlatformAddon` is unpublished in kcp first.** Its `Addon` stops naming
  an APIExport, so the catalog stops offering it, and the server's
  ServiceAccount, its token and its ClusterRoleBinding in the add-on's
  workspace are deleted. An Event (reason `Unpublished`) says what was kept.
- **A `PlatformService` with `deletionPolicy: Delete`** has the operator
  delete the `SystemWorkspace` it created, and waits until the hub has
  removed the workspace. One a platform manager created is left.

If kcp is broken for good, those waits do not end: the add-ons and services
keep asking kcp, and the Platform keeps waiting for them. Removing the
finalizer by hand releases an object, and leaves what it did in kcp as it is:

```sh
kubectl -n railgrid-system patch platformaddon <name> --type=json \
  -p '[{"op":"remove","path":"/metadata/finalizers"}]'
```

Deleting a `Platform` then deletes what it owns: the workloads, Services,
routes, generated Secrets and, with `spec.kcp.operator`, the kcp-operator
objects. It does not delete:

- **Volume claims.** `data-<platform>-hub-0` (embedded kcp: every
  organization, workspace and object of the platform),
  `data-<platform>-postgres-0` (the managed Postgres) and an add-on's
  `<platform>-addon-<name>-data` (or `-shared-data`, with
  `spec.storage.accessMode: ReadWriteMany`). A Platform created again under the same
  name picks the volumes up, and the managed Postgres then needs the old
  `<platform>-postgres-admin` Secret back, or its claim deleted.
- **Dex's objects** of `dex.coreos.com` in the namespace (signing keys,
  refresh tokens).
- **A platform service's workspace**, with the default `deletionPolicy:
  Retain`. Deleting a `PlatformService` removes its Deployment, Service,
  route and kubeconfig Secret. Its kcp workspace, with the service's API and
  configuration, stays until a platform manager deletes the
  `SystemWorkspace`, and so does the token of the workspace's
  ServiceAccount, which stays valid: only deleting the `SystemWorkspace`
  revokes it. With `deletionPolicy: Delete` the workspace goes with the
  `PlatformService` (see above).
- **An add-on's kcp workspace.** Deleting a `PlatformAddon` removes its
  Deployment, Service, route, Jobs and Secrets, unpublishes it and revokes
  its server's credential, and leaves its kcp workspace, its APIExport and
  everything tenants created with it, their bindings included
  (`deletionPolicy: Retain` is the only policy). The hub no longer lists the
  add-on, and is restarted for that, as it is when one is added. An external
  kcp and the etcd of a `spec.kcp.operator` kcp are untouched.
- **Databases.** An add-on's database and role on the Platform's Postgres
  stay when the `PlatformAddon` is deleted. One created again under the same
  name gets a new password and finds its tables.
- **kro and the workloads on a runtime cluster.** Deleting a
  `RuntimeCluster`, or setting its `spec.kro.managed` to false, changes
  nothing on that cluster: kro is not uninstalled, managed or not, because
  removing its CRDs would delete the tenants' instances. What goes is the
  access the operator provisioned for a `local: {}` one: its ServiceAccount,
  token, kubeconfig and `cluster-admin` binding.

## Known limitations

- **The managed Postgres is one replica on one volume.** It is not highly
  available, not replicated and nothing backs it up. Use
  `spec.database.external` for anything that matters.
- **Embedded kcp is one pod.** `spec.hub.replicas` must be 1 with
  `spec.kcp.embedded`; kcp and its etcd share the hub's volume. Whatever
  restarts the hub restarts kcp: creating or deleting a `PlatformAddon`, a
  changed certificate or CA bundle, a change to `spec.hub`. The platform
  does not answer for the twenty seconds or so that takes; the add-ons'
  servers reconnect by themselves.
- **The managed Dex is one replica.**
- **Kubeconfigs must carry inline credentials.** This holds for
  `RuntimeCluster.spec.kubeconfigSecretRef` and
  `spec.kcp.external.kubeconfigSecretRef`: no file references, no `exec`.
- **The `spec.kcp` mode cannot be changed.** Going from one of `embedded`,
  `operator`, `external` to another is refused with reason `ModeChanged`:
  nothing would move the data.
- **Volume sizes and storage classes are read once.** A later change to
  `storage` or `storageClassName` is reported in the condition's message and
  not applied.
- **kro is pinned.** A managed runtime cluster gets kro v0.9.3, the release
  this operator carries; `spec.kro.version` may name that version and no
  other. For another one, install kro yourself and set
  `spec.kro.managed: false`.
- **Switching sign-in or database mode leaves the old one behind.** From the
  managed Dex to `spec.identity.oidc` the Dex workload is removed and its
  Secrets and stored objects stay; from the managed to an external database
  the managed Postgres keeps running, with its data, until you delete it.
  The condition's message lists what is left.
