# The operator

`railgrid-operator` (`cmd/railgrid-operator`) installs and runs Railgrid on a
Kubernetes cluster. It automates what the `Tiltfile` and the Makefile's
`run-*` and `*-dev-init` targets do by hand: sign-in, kcp, a database, the
hub, and each add-on's `init` and `serve`.

It is a plain controller-runtime manager on the hosting cluster. It is not a
kcp add-on and does not use multicluster-runtime: it watches one cluster, the
one it runs on.

To install it, see the chart:
[`deploy/charts/railgrid-operator/README.md`](../../deploy/charts/railgrid-operator/README.md).
That README has the prerequisites, a minimal `Platform`, what is left behind
on deletion and the known limitations.

## The kinds

All are namespaced, in `operator.railgrid.ai/v1alpha1` (`apis/operator/v1alpha1`,
CRDs in `config/operator/crds`). Everything the operator creates is in the
namespace of the object it is for, and owned by it.

| Kind | What it is |
|---|---|
| `Platform` | One installation of Railgrid: where kcp comes from (`spec.kcp`: `embedded`, `operator` or `external`), how users sign in (`spec.identity`: the managed `dex` or an external `oidc` issuer), where add-ons get databases (`spec.database`: `managed` or `external`), the Gateway it is published through (`spec.gateway`), and the hub. |
| `PlatformAddon` | One add-on of a Platform, named after the add-on: `edges`, `code`, `infrastructure`, `ai`, `agents`, or any name with `spec.custom`. |
| `RuntimeCluster` | A Kubernetes cluster where the infrastructure add-on runs tenant workloads through kro: the hosting cluster itself (`spec.local`) or another one (`spec.kubeconfigSecretRef`). |
| `PlatformService` | A platform service that is not an add-on, named after the service: a program with an API of its own in kcp that nobody binds from the catalog. |

The images are `<spec.imageRegistry>/railgrid-<component>:<spec.version>`
unless `spec.images` (or an add-on's `spec.image`) says otherwise
(`resources/images.go`). Without `spec.version` a Platform runs the
operator's own release, `--default-version`, which the chart sets to its
`appVersion`; with neither, Ready is False with reason `NoVersion`.

## Platform

The controller (`platform/`) does no work of its own. Each pass it runs four
sub-reconcilers in a fixed order and patches the Platform's status once. A
sub-reconciler owns one condition and one part of status, and runs only when
every one before it was ready in the same pass; the ones after a not-ready
one get `Unknown` with reason `Blocked`.

| Order | Package | Condition | Writes | Creates |
|---|---|---|---|---|
| 1 | `platform/identity` | `IdentityReady` | `status.identity`, `status.services.dex` | The managed Dex: Deployment, Service, ServiceAccount, Role, RoleBinding, three Secrets, an HTTPRoute for `/dex`. With `oidc`, nothing: the spec is checked and copied to status. |
| 2 | `platform/kcp` | `KCPReady` | `status.kcp`, `status.services.frontProxy` | The admin kubeconfig Secret, in every mode. `operator`: kcp-operator's RootShard, Shards, FrontProxy and Kubeconfig, each shard with the client certificate it presents to the add-ons' servers (`<platform>-kcp-addon-client`), and a self-signed cert-manager Issuer when the spec names none. `external`: a ConfigMap with the proxy mappings for the administrator to apply. Unless kcp is external or routes are not managed: the HTTPRoute and BackendTLSPolicy for `spec.externalURL`. |
| 3 | `platform/database` | `DatabaseReady` | `status.database` | The managed Postgres: a one-replica StatefulSet, a Service and the admin Secret. With `external`, nothing. |
| 4 | `platform/hub` | `HubReady` | `status.services.hub` | The hub's serving certificate, Service and workload: a Deployment, or with embedded kcp a one-pod StatefulSet that is kcp as well, with a ServiceAccount that may write the admin kubeconfig Secret, and the client certificate kcp presents to the add-ons' servers (`<platform>-kcp-addon-client`, of the internal CA), issued in every mode and mounted with embedded kcp; an external kcp is given it by the administrator. |

`Ready` is True when all four are. A sub-reconciler's condition means "the
next one can start", which is not always "its component answers": with
embedded kcp the hub process is kcp and the hub comes last, so `KCPReady` is
True before kcp runs. Whatever needs a live kcp waits for `Ready`.

The Platform is reconciled when it changes, when a Deployment, StatefulSet,
Service, ConfigMap or Job it owns changes, when any Secret of its namespace
changes, and when one of its routes or kcp-operator objects changes (where
the cluster served those kinds when the operator started).

The package documentation of each sub-reconciler is the reference for its
mode changes, its names and what it leaves behind.

## PlatformAddon

A pass of the controller (`addon/`) works through four steps in order, each
setting one condition, and stops at the first that is not satisfied. `Ready`
is True when all four are.

| Condition | What it waits for or does |
|---|---|
| `RequirementsReady` | The catalog knows the add-on (or `spec.custom` is set); the Platform is `Ready`; every add-on this one requires has a PlatformAddon for the same Platform that is `Available`; its RuntimeCluster, for an add-on that runs on one, is `Ready`; its kcp workspace exists. |
| `DatabaseReady` | `spec.databaseSecretRef`, or a role and a database of the add-on's own, created on the Platform's Postgres by a Job. An add-on without a database passes. |
| `Initialized` | The add-on's `init`, run as a Job with kcp's admin kubeconfig. The Job is named after a hash of its inputs, recorded in `status.initHash` when it succeeds: a changed image or spec runs it again, a restart of the operator does not. A failed Job is run again after five minutes. |
| `Available` | The add-on's `serve`: a Deployment behind a Service, with the kubeconfig `init` wrote, a serving certificate of the Platform's internal CA for the Service's names (`<platform>-addon-<name>-tls`; `init` registered the https URL, and the server believes what kcp forwards only over kcp's client certificate of the same CA), a volume claim for an add-on with durable files, and an HTTPRoute for one with a public listener. |

### How add-ons are sequenced

There is no ordered list. Each PlatformAddon waits on its own requirements,
so a set of them created together comes up in dependency order:

- What an add-on requires is read from the Addon manifest it ships
  (`pkg/addons/<name>/assets/addon.yaml`), not written in the operator.
  Today `agents` requires `ai` and `edges` (and optionally uses `infrastructure`
  and `code`).
- A PlatformAddon is reconciled again when another PlatformAddon, the
  Platform or a RuntimeCluster of its namespace changes, so it moves on as
  soon as what it waits for is `Available`.
- The add-on's kcp workspace (`root:railgrid:system:addons:<name>`) is
  created by the hub, which is told the add-ons to keep workspaces for
  (`--core-addons`). The hub sub-reconciler passes the names of the
  PlatformAddons that reference the Platform, so creating or deleting a
  PlatformAddon restarts the hub. The add-on controller polls kcp for the
  workspace; that is its one poll.

`catalog/` holds what the operator knows about each first-party add-on: its
port and listeners, whether it has a database or durable files or runs on a
RuntimeCluster, and every flag and environment variable of its `init` and
`serve`. `catalog_test.go` checks those names against the add-ons' source.

### Placement: a server of its own, or inside the hub

`spec.placement` is `Dedicated` (the default: the Deployment above) or `Hub`.
With `Hub`, the add-on runs inside the hub's process, at `/services/<name>` of
the hub's virtual workspace listener, and has no pod of its own.

- The add-on controller renders what the add-on needs of the hub's pod (its
  environment, its Secrets as volumes, scratch space for its data
  directories) into a ConfigMap, `<platform>-addon-<name>-hosted`, labelled
  `operator.railgrid.ai/hosted-in=<platform>`.
- The hub sub-reconciler merges those ConfigMaps into the hub's pod and
  passes `--hosted-addons`, `--hosted-addon-kubeconfig` and
  `--addon-kcp-client-ca-file`. It records `<name>=<hash>` of each one in the
  pod template annotation `operator.railgrid.ai/hosted-addons`.
  - What two add-ons share (the Platform's public CA bundle, the variables
    every add-on gets alike) goes on the pod once.
  - An add-on whose variable, volume or mount path the hub or another hosted
    add-on has set differently is left out. The hub's `HubReady` message says
    which one and why.
- A hosted add-on runs at the hub's replica count. Its configuration has to
  allow that count (and at least two when it keeps durable files, which the
  hub's rollouts would otherwise take away). Otherwise `Available` is
  `ReplicasNotAllowed` and the hub is not asked to host it.
- A hosted add-on has a volume only with `spec.storage.accessMode:
  ReadWriteMany`: the claim `<platform>-addon-<name>-shared-data`, mounted
  into every hub pod at the add-on's data directory. A `ReadWriteOnce`
  `spec.storage` is refused with placement `Hub`. An add-on whose replicas
  must share files that no object store holds (the catalog's `Shared`
  directories: agents' working copies) needs that volume to run in the hub,
  or at more than one replica of its own.
- Moving an add-on with a `ReadWriteOnce` volume into the hub moves it to a
  different, empty claim: copy the files from `<platform>-addon-<name>-data`
  to the `-shared-data` claim (create it first, of the class and size
  `spec.storage` names, and the operator adopts it) before changing the
  placement.
- Changing the placement brings the new placement up first, then `init`
  points kcp at it, then the old one goes. Each move rolls the hub, and so
  does any change to a hosted add-on. With a kcp of its own and two or more
  hub replicas, nothing goes unserved. With embedded kcp, the hub is kcp, so
  that rollout restarts the platform (`test/e2e/operator` measures how long
  the tenant's loads fail during a move):
  - **Into the hub:** the ConfigMap is written and the hub rolls out with it
    (`MovingToHub`, the old server still serving). Once a rolled-out hub
    template names the add-on, `init` registers
    `<hub backend URL>/services/<name>`. Once that is registered, the
    Deployment is deleted (`ServedByHub`).
  - **Out of the hub:** the Deployment comes up while the hub serves
    (`MovingOutOfHub`). Once it is available, `init` registers the Service's
    URL, and only then is the ConfigMap deleted, which rolls the hub without
    the add-on.
- The add-on's Service stays in either placement and selects the hub's pods
  while the hub serves, so a public listener (agents' webhooks) keeps its
  route.
- Only add-ons of the catalog can be hosted: the hub binary carries their
  code (`spec.custom` requires `Dedicated`).

## RuntimeCluster

A RuntimeCluster is one of two kinds, exactly one of:

- **`spec.local`: the hosting cluster.** The operator provisions the
  add-ons' access and the kubeconfig for it, so `local: {}` is the whole
  spec. It creates the ServiceAccount `runtimecluster-<name>`, binds it to
  `cluster-admin` (ClusterRoleBinding
  `railgrid-runtimecluster-<namespace>-<name>`), keeps a
  `kubernetes.io/service-account-token` Secret for it
  (`runtimecluster-<name>-token`, a token that does not expire) and writes
  the kubeconfig `runtimecluster-<name>-kubeconfig` for the API server's
  in-cluster address, `https://kubernetes.default.svc`. Binding
  `cluster-admin` takes the chart's `rbac.localRuntimeCluster`. With
  `spec.local.serviceAccountName` the account is the administrator's,
  already granted what the add-ons need, and the operator creates and binds
  nothing. The account, the Secrets and the binding go with the
  RuntimeCluster.
- **`spec.kubeconfigSecretRef`: another cluster**, through the
  administrator's kubeconfig, which must carry its credentials inline.

`status.kubeconfigSecretRef` names the kubeconfig either way, and it is what
an add-on mounts; an add-on waits until it is set.

The cluster cannot be watched from the manager's cache, so the controller
(`runtimecluster/`) polls it: every five minutes while all is well, sooner
while kro rolls out, with a growing delay while something fails. `Ready` is
True when the conditions below are.

| Condition | |
|---|---|
| `Reachable` | A client built from the cluster's kubeconfig got the cluster's version. Before that, with `spec.local`: `ServiceAccountNotFound` (a named account that does not exist), `AccessForbidden` (the operator may not bind `cluster-admin`), `AccessConflict` or `TokenSecretConflict` (an object of that name that is not the RuntimeCluster's), `TokenPending` (the cluster has not filled the token yet). |
| `KroReady` | With `spec.kro.managed` (the default), the kro release the operator carries (`KroVersion`, v0.9.3) is applied and its controller and CRD are up. Without it, a kro that is already there was found. `status.kroVersion` is what runs. |
| `GatewayReady` | With `spec.gateway` set, the Gateway it names exists. Nothing of the Gateway API is installed there. |

## PlatformService

A platform service is not an add-on: it has no place in the catalog and no
tenant binds it. It has a kcp workspace of its own,
`root:railgrid:system:services:<name>`, where its installer puts its API and
where it is configured, and it reaches tenants' workspaces only if a platform
manager writes a `WorkspaceSeed` for it (see
[`pkg/hub/controllers/management/README.md`](../hub/controllers/management/README.md)).
The model gateway that gives every workspace a free allowance is one.

The operator knows nothing of the program. The controller (`service/`) runs
`spec.image` as told, three steps in order:

| Condition | True when |
|---|---|
| `RequirementsReady` | The Platform is `Ready` and has kcp's admin kubeconfig. |
| `WorkspaceReady` | The hub's `SystemWorkspace` of the service's name is Ready. The operator creates it, as kcp's admin, and the hub provisions the workspace; the operator then keeps the service's kubeconfig in the Secret `service-<name>-kubeconfig`: the token the hub minted, with kcp's address and CA taken from the Platform's admin kubeconfig, which is how the Platform's own pods reach kcp. kcp is not watched, so this is polled every five seconds until it is Ready. |
| `Available` | The Deployment `service-<name>` is rolled out, behind a Service of the same name with every port of `spec.ports`. A port with a `hostname` gets an HTTPRoute on the Platform's Gateway for that host. |

Both containers of the pod, `spec.init` (when set) and the server, get:

| | |
|---|---|
| `KUBECONFIG` | `/etc/railgrid/kubeconfig/kubeconfig`: administers the service's workspace and nothing else. |
| `RAILGRID_SERVICE_WORKSPACE` | The path of that workspace. |
| `RAILGRID_SERVICE_PUBLIC_URL` | The address of the first port with a hostname, in the scheme of the Platform's `spec.externalURL`. |
| `/var/run/railgrid` | An in-memory directory the two share, for what init writes for the server. |

The variables can be used in the arguments as `$(NAME)`, and `spec.env` is
appended after them. The pod has no ServiceAccount token: the service talks
to kcp and to nothing of the hosting cluster.

Nothing of kcp goes with a PlatformService. Its workspace holds the service's
API, and every team workspace a seed bound it into loses that API with it; a
platform manager deletes the `SystemWorkspace` when it is to go.

## Running it

`operator.go` has the flags: `--watch-namespace` (one namespace instead of
all), `--leader-elect` (on by default; every controller writes),
`--leader-election-namespace`, `--metrics-listen-addr` (`:9090`) and
`--health-listen-addr` (`:8081`, `/healthz` and `/readyz`).

ServiceAccounts, Roles, RoleBindings and volume claims are read from the API
server, not from a cache (`UncachedKinds`), so the operator needs `get` on
them and no `list` or `watch`. Gateway API and kcp-operator kinds are handled
as unstructured objects, and watched only when the cluster serves them at
startup.

```sh
make build-operator            # bin/railgrid-operator
make docker-build-operator     # ghcr.io/railgrid/railgrid-operator:$(VERSION)
make docker-build-dex-release  # ghcr.io/railgrid/railgrid-dex:$(VERSION), the managed Dex's image
make sync-operator-chart       # after `make codegen` changed config/operator/crds
make verify-operator-chart
```

Outside a cluster, against the current kubeconfig context, with the CRDs of
`config/operator/crds` applied:

```sh
bin/railgrid-operator --leader-elect=false --watch-namespace=railgrid
```

The controllers are unit-tested with controller-runtime's fake client.

On a real cluster, `make e2e-operator` runs the whole installation on a kind
cluster of its own (`railgrid-operator-e2e`): `hack/dev/operator-e2e.sh`
brings the cluster with Gateway API and Envoy Gateway, builds and loads the
images and installs the chart (`cluster`, `images`, `install`), and
`test/e2e/operator` then drives the operator in a namespace of its own: a
Platform with embedded kcp, the managed Dex and Postgres behind the Gateway,
checked down to its routes, a sign-in through the public URL as the local
user, the edges add-on bound in the user's workspace with kcp serving its
pages, an add-on blocked on one it requires, an operator restart that runs
no init again, and the deletion of the add-on and the Platform with what it
keeps. `make e2e-operator-test` runs the suite alone against a cluster that
is already there (it reads what `operator-e2e.sh env` prints), and `make
e2e-operator-down` deletes the cluster. The suite is not part of `make
e2e`: that one starts the hub binary on local ports and needs no Docker,
where this needs kind, helm and the images, so it does not run in Prow.
