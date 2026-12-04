# Edges add-on

Connects Kubernetes clusters and Linux servers to a workspace as **edges**. An
agent on the edge dials out to this add-on and holds a reverse tunnel open;
`kubectl`, SSH and the kube MCP tools reach the edge through it.

It is an ordinary add-on: it lives in an add-on workspace, publishes one
APIExport there, and reaches the workspaces that bind it only through kcp. The
hub knows nothing about it.

## Layout

The code is laid out by what each part is to kcp.

| Path | What |
|------|------|
| `main.go`, `init.go`, `serve.go` | the binary: `init` installs the add-on, `serve` runs it |
| `apis/v1alpha1/` | the API: `KubernetesCluster`, `LinuxServer`, the verbs' request kinds, and `EndpointSlice` |
| `assets/` | what `init` installs, embedded in the binary: the APIExport (hand-written), its APIResourceSchemas and the `EndpointSlice` CRD (generated) |
| `controllers/` | the reconcilers, one package each: `jointoken`, `identity` (the ServiceAccount an edge's agent authenticates with), `lifecycle` (connectivity status); and the multicluster manager everything reaches workspaces through |
| `virtual-workspaces/edges/` | the verbs kcp forwards: `k8s` and `mcp` on a KubernetesCluster, `k8s`, `ssh` and `ssh-credentials` on a LinuxServer |
| `agents/` | the endpoint agents dial: join, authentication, the tunnel. Not a virtual workspace: agents reach it directly, not through kcp |
| `tunnel/` | the reverse tunnels: which this replica holds, which replica holds the rest, and the relay between replicas |
| `utils/` | everything SSH: client, host key verification, sessions and exec over a WebSocket (`ssh`); WebSocket origin checks (`wsutil`); a workspace for tests (`clustertest`) |
| `../sdk/` | what any add-on needs: install, the multi-workspace manager, leader election |

Everything that touches a workspace asks the multicluster manager for it
(`GetCluster`) and uses that workspace's own client, with the typed API
objects. `agents` uses `virtual-workspaces/edges` for the paths it hands out
and `controllers/identity` for the token; nothing depends on `agents`.

## Install

Edges is a core add-on: the platform runs it once, and the workspaces of every
organization bind the same APIExport.

1. Start the hub with `--core-addons=edges`. It creates the add-on's
   workspace, `root:railgrid:system:addons:edges`, with an `Addon` in it that
   names no export yet.

2. Install the add-on into that workspace, once, with a kubeconfig that may
   write there (kcp's admin, pointed at the workspace):

   ```sh
   make edges-init ADDON_KUBECONFIG=addon.kubeconfig
   # = railgrid-edges init --url http://localhost:8088 --write-kubeconfig .kcp/edges.kubeconfig
   ```

   `init` applies the schemas and the APIExport, writes the add-on's
   `EndpointSlice` (`--url`, the address kcp forwards the export's verbs to),
   points the workspace's `Addon` at the export, which publishes it to every
   workspace's catalog, and creates the ServiceAccount the server runs as,
   writing its kubeconfig.

3. Run the server with that kubeconfig:

   ```sh
   make run-edges
   ```

In the dev loop `make edges-dev-init` does step 2 with `.kcp/admin.kubeconfig`
(Tilt runs it).

The same binary also installs into an organization's own add-on workspace
(**Add-ons → Create add-on** in the portal, or a `Request`), with an author's
kubeconfig for it. It is then offered to that organization only.

A team workspace then binds **Edges** from its add-on catalog. Binding accepts
the export's permission claims.

`init` is idempotent. After an upgrade that ships new schemas, run it again;
the server's own kubeconfig is enough for that.

## Configuration (`serve`)

| Variable | Meaning |
|----------|---------|
| `RAILGRID_PROVIDER_KUBECONFIG` | the kubeconfig `init --write-kubeconfig` wrote |
| `RAILGRID_HUB_EXTERNAL_URL` | kcp's public address; agents are told to reach kcp there |
| `RAILGRID_HUB_CA_FILE` / `RAILGRID_HUB_CA_DATA` | CA agents verify that address with |
| `PORT` | listen port (8088). Agents dial `/agent/` on it; kcp forwards verbs to `/clusters/` |
| `RAILGRID_METRICS_LISTEN` | Prometheus listener |
| `POD_NAME`, `POD_IP`, `EDGES_INTERNAL_PORT` | set all three to run more than one replica |

## Who may use a verb

The port is reachable by agents, so the server believes nothing about a request
because of where it came from. For every verb it asks kcp, in the workspace
the verb is in:

- who the request's bearer is (a TokenReview);
- whether they may use the verb, and may read the edge (two
  SubjectAccessReviews).

kcp forwards a caller's own bearer, so a request is the caller's whoever
relayed it. When kcp has no bearer to forward (a browser hands its token to
kcp as a WebSocket subprotocol) kcp presents its own credential and names the
caller in `X-Remote-User`; those headers are believed from kcp
(`system:masters`) and from nobody else. Answers are reused for ten seconds.

A caller who authenticates to kcp with a client certificate has no bearer
either. That works while kcp presents a bearer of its own, as the embedded kcp
does; a kcp set up to present a client certificate to the add-on instead would
need the add-on to serve TLS and verify it, which it does not do yet.

## What it does in a workspace that binds it

The export claims, each limited to objects labelled `railgrid.ai/owner: edges`
where the type allows a label:

- `secrets`, `namespaces`: SSH credentials of edges.
- `serviceaccounts`, `clusterroles`, `clusterrolebindings`: one identity per
  edge, for its agent: a ServiceAccount whose role names that edge only, with
  its token in a Secret. The edge's reconciler creates it, owned by the edge,
  so it is garbage collected with the edge, which revokes the token. An agent
  that joins with the edge's join token is handed that token; it does not
  expire, and deleting the Secret makes kcp issue a new one.
- `tokenreviews`, `subjectaccessreviews`: authenticating and authorizing
  every caller of a verb and every reconnecting agent.

## Changing the API

`make codegen` regenerates deepcopy, the `EndpointSlice` CRD and the
APIResourceSchemas from `apis/v1alpha1`, and updates the schema names in
`assets/kcp/apiexport.yaml`. That file is otherwise hand-written: it is where
the permission claims and the verbs are declared. A verb needs an entry there,
a request kind in `apis/v1alpha1/subresources.go`, and a row in the server's
table (`virtual-workspaces/edges/verbs.go`).

A changed schema gets a new name, taken from the current commit. A second
schema change on the same commit cannot, so commit between them.

## Not here yet

Taken out until there is something to run them against, to be added back one
at a time:

- The **agent** (`railgrid agent run`) and the CLI. The server side of the
  tunnel is here and covered by the e2e suite up to enrolment; there is no v2
  agent to hold the tunnel open.
- The **portal UI**. Edges are created with `kubectl` for now.
- **Service connectors**: `Service`, its discovery and validation, the app
  catalog and the service proxy and MCP verbs.
- **Workloads**: `Workload`, `Placement`, scheduling and Helm rendering.
- **Coding-harness runners** on edges.
- **MacOSServer**, which was only reachable through service connectors.
