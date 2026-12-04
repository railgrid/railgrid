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
| `assets/` | what `init` installs, embedded in the binary: the APIExport and the `Addon` (hand-written), the APIResourceSchemas and the `EndpointSlice` CRD (generated) |
| `controllers/` | the reconcilers, one package each: `jointoken`, `identity` (the ServiceAccount an edge's agent authenticates with), `lifecycle` (connectivity status); and the multicluster manager everything reaches workspaces through |
| `virtual-workspaces/edges/` | what kcp forwards: the verbs `k8s` on a KubernetesCluster and `k8s`, `ssh` and `ssh-credentials` on a LinuxServer, and the workspace's `mcp` resource, the MCP endpoint with every edge's tools |
| `agents/` | the endpoint agents dial: join, authentication, the tunnel. Not a virtual workspace: agents reach it directly, not through kcp |
| `agent/`, `cmd/agent/` | the agent: what runs on an edge, dials that endpoint and holds the tunnel open. Its own binary, `railgrid-agent` |
| `cli/` | the add-on's part of the `railgrid` command line: `edges`, `ssh`, and the Kubernetes edges `railgrid use` points kubectl into |
| `agentapi/` | what the agent and the add-on say to each other: the path, the headers, the bodies. All the two share |
| `tunnel/` | the reverse tunnels: which this replica holds, which replica holds the rest, and the relay between replicas |
| `portal/` | the micro-frontend: the add-on's pages in the console, built to one `main.js` and embedded in the binary |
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
   brings the workspace's `Addon` to `assets/addon.yaml` (named `edges`, like
   the workspace; its display name, description, logo, the export it names, which publishes it to every
   workspace's catalog, and where its pages are, with `{{url}}` standing for
   `--url`), and creates the ServiceAccount the server runs as,
   writing its kubeconfig. To change how the add-on is presented, edit that
   file and run `init` again.

3. Run the server with that kubeconfig:

   ```sh
   make run-edges
   ```

In the dev loop `make edges-dev-init` does step 2 with `.kcp/admin.kubeconfig`
(Tilt runs it).

A team workspace then binds **Edges** from its add-on catalog. Binding accepts
the export's permission claims.

`init` is idempotent. After an upgrade that ships new schemas, run it again;
the server's own kubeconfig is enough for that.

## The pages in the console

The add-on's pages are a micro-frontend: `portal/`, a Vite project that builds
to a single `main.js` defining the custom element `<railgrid-addon-edges>`.

- `make build-edges` builds it and embeds it; the server serves it at `/ui/`.
- `assets/addon.yaml` says so (`spec.ui.url: "{{url}}/ui"`), and `init` writes it to the Addon with `--url` filled in.
- The console loads it from its own path, `/services/portal/addons/edges/main.js`,
  which the hub fetches from that address. The hub does this for core add-ons
  only: the script runs as the console's own code.
- The console lists the add-on in the navigation of every workspace that
  bound it, attaches the element on `…/addons/edges/…`, and tells it where it
  is through its `railgridContext` property: the workspace's cluster, the rest
  of the address, the theme, and a `fetch` that acts as the signed-in user but
  reaches only that workspace in kcp and the bundle's own files.

The pages read and write the workspace's `KubernetesCluster` and `LinuxServer`
objects in kcp, like `kubectl` does; the server has no API of its own for them.
They are the pages of the earlier edges provider, less what is not here yet:
the collection, a three-step connect wizard that ends in the command starting
the agent, and a detail page with connectivity and technical details.

Two things on the detail page are the console's to do, as the signed-in user,
so the page asks it and never holds a token:

- **Edge kubeconfig** (`ctx.downloadKubeconfig`): the workspace's kubeconfig
  pointed at the edge's `k8s` verb. It signs in as the workspace's does;
  `kubectl --kubeconfig <edge>.kubeconfig get nodes` then goes through the
  tunnel.
- **Open terminal** (`ctx.openTerminal`): a shell on a Linux host, over the
  edge's `ssh` verb, in the console's terminal dock, where it stays open while
  the user moves around.

What an installation tells its pages is `config.json`, which the server answers
next to the bundle: the address agents dial, for the agent command.
The shared components are the console's (`portal/src/portalkit`), imported from
source, and the styles are the console's tokens and recipes: `portal/src/style.css`
holds only the layout particular to edges.

After changing `portal/`, rebuild (`make build-edges`, or let Tilt) and reload
the page: a document loads an add-on's script once.

## The agent

`railgrid-agent` runs on the edge. It only dials out: to the add-on, where it
holds the tunnel open, and to kcp, where it reports as the edge's identity.

```sh
railgrid-agent --server https://edges.example.com \
    --cluster <workspace cluster> --kind kubernetes --name prod-eu-1 --token <join token>
```

- **Enrolment.** The first connection presents the edge's join token and is
  handed the token of the edge's own ServiceAccount, which the agent keeps in
  `--state-dir` (default `~/.railgrid`, one owner-only file per edge) and
  presents from then on. `--token` is needed that once. If the add-on refuses
  a saved credential (the edge was deleted and created again) and a join token
  was given, the agent enrols again with it.
- **`--kind kubernetes`** serves the API of the cluster at `--kubeconfig`, or
  of the cluster the agent runs in, as the identity that configuration has
  there. Everyone who reaches the cluster through the edge acts as that one
  identity; who may use the edge is decided in the workspace.
- **`--kind server`** carries bytes to the machine's sshd (`--ssh-port`) and
  tells the workspace how to log in: `--ssh-user` with `--ssh-password` or
  `--ssh-private-key`, or, with neither, a key it generates and adds to the
  `authorized_keys` of the user it runs as. It also reports sshd's host key,
  which sessions are then verified against.
- It reports its version on the edge (`status.agentVersion`).

Every flag has a `RAILGRID_AGENT_*` environment variable.

### Trying it locally

Tilt has two edges under **edges**, started by clicking them. Each creates its
edge in the dev user's workspace, starts something to connect and runs a real
agent for it on this machine:

| Resource | Edge | What it connects |
|---|---|---|
| `edge-kubernetes` | `KubernetesCluster` `dev-kubernetes` | a kind cluster, `railgrid-edge` |
| `edge-server` | `LinuxServer` `dev-server` | an sshd in a container, on `127.0.0.1:2222` (`railgrid` / `password`) |

Without Tilt: `make dev-edge-create EDGE=server && make dev-edge-run EDGE=server`.
`make dev-edge-down` removes the kind cluster and the container. Then, as
yourself:

```sh
kubectl --server "$DEV_URL/clusters/<cluster>/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/dev-kubernetes/k8s" \
    --token <your token> get nodes
```

## From the command line

```sh
railgrid edges                    # the edges of the current workspace
railgrid ssh build-1              # a shell on a Linux edge
railgrid ssh build-1 -- uname -a  # or one command; stdin is forwarded when piped
railgrid use prod-eu-1            # point kubectl into a Kubernetes edge
kubectl get nodes                 # ...the cluster behind it
railgrid use --workspace          # and back to the workspace
```

Pointing kubectl into an edge adds a kubeconfig context, `railgrid-edge`,
next to the workspace's `railgrid`; it does not replace it. `railgrid`'s own
commands always talk to the workspace, so `railgrid edges` and `railgrid ssh`
work the same wherever kubectl points.

## Configuration (`serve`)

| Variable | Meaning |
|----------|---------|
| `RAILGRID_PROVIDER_KUBECONFIG` | the kubeconfig `init --write-kubeconfig` wrote |
| `RAILGRID_HUB_EXTERNAL_URL` | kcp's public address; agents are told to reach kcp there |
| `RAILGRID_HUB_CA_FILE` / `RAILGRID_HUB_CA_DATA` | CA agents verify that address with |
| `RAILGRID_EDGES_AGENT_URL` | the address agents dial this server at, as seen from an edge. The console puts it into the command that starts an agent; unset, the command shows a placeholder |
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

- More of the **CLI**: creating and deleting edges, and printing the agent
  command. `railgrid edges`, `railgrid ssh` and `railgrid use <edge>` are here.
- Packaging the agent: an image, a chart for running it in the cluster it
  serves, a service unit for a server, and upgrading it in place.
- In the console: editing a LinuxServer's SSH settings, and the agent upgrade
  notice.
- **Service connectors**: `Service`, its discovery and validation, the app
  catalog and the service proxy and MCP verbs.
- **Workloads**: `Workload`, `Placement`, scheduling and Helm rendering.
- **Coding-harness runners** on edges.
- **MacOSServer**, which was only reachable through service connectors.
