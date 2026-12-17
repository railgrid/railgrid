# Edges add-on

Connects Kubernetes clusters, Linux servers and Macs to a workspace as
**edges**. An agent on the edge dials out to this add-on and holds a reverse
tunnel open; `kubectl`, SSH and the kube MCP tools reach the edge through it,
and so do the coding harnesses (Claude Code, Codex) a Linux server or a Mac
runs for other add-ons.

It is an ordinary add-on: it lives in an add-on workspace, publishes one
APIExport there, and reaches the workspaces that bind it only through kcp. The
hub knows nothing about it.

## Layout

The code is laid out by what each part is to kcp.

| Path | What |
|------|------|
| `main.go`, `init.go`, `serve.go` | the binary: `init` installs the add-on, `serve` runs it |
| `apis/v1alpha1/` | the API: `KubernetesCluster`, `LinuxServer`, `MacOSServer`, the verbs' request kinds, and `EndpointSlice` |
| `assets/` | what `init` installs, embedded in the binary: the APIExport and the `Addon` (hand-written), the APIResourceSchemas and the `EndpointSlice` CRD (generated) |
| `controllers/` | the reconcilers, one package each: `identity` (the ServiceAccount an edge's agent authenticates with), `lifecycle` (connectivity status); and the multicluster manager everything reaches workspaces through |
| `virtual-workspaces/edges/` | what kcp forwards, one virtual workspace of the add-on's server: the verbs `proxy` and `agent-credential` on every kind, `k8s` on a KubernetesCluster and a LinuxServer, `ssh`, `ssh-credentials` and `harness` on a LinuxServer and a MacOSServer, and the workspace's `mcp` resource, the MCP endpoint with every edge's tools |
| `agents/` | the agent's two verbs: `agent-credential`, which hands a person the edge's credential, and `proxy`, the tunnel the agent holds open and the connections it opens back |
| `agent/`, `cmd/agent/` | the agent: what runs on an edge, dials its edge's `proxy` verb through kcp and holds the tunnel open. Its own binary, `railgrid-agent`. On a server it also supervises the harness runners (`agent/harnessplane`, `agent/supervisor`) |
| `runner/` | the coding-harness runner: `runner` is the runner/v1 protocol, `runner/server` the runner itself, `runner/harness` the Claude Code and Codex adapters, `runner/runnercli` its launch (`railgrid-agent runner`); `runner/client` and `runner/dispatch` are what a consumer add-on drives one with |
| `cli/` | the add-on's part of the `railgrid` command line: `edges`, `ssh`, and the Kubernetes edges `railgrid use` points kubectl into |
| `agentapi/` | what the agent and the add-on say to each other: the path, the headers, the bodies. All the two share |
| `tunnel/` | the reverse tunnels: which this replica holds, which replica holds the rest, and the relay between replicas |
| `portal/` | the micro-frontend: the add-on's pages in the console, built to one `main.js` and embedded in the binary |
| `utils/` | everything SSH: client, host key verification, sessions and exec over a WebSocket (`ssh`); WebSocket origin checks (`wsutil`); a workspace for tests (`clustertest`); symlink-safe writes (`safeio`) and the runner account (`localuser`) for the harness plane |
| `../sdk/` | what any add-on needs: its server (`virtualworkspace`), its reach into the workspaces that bound it (`workspaces`), install, leader election |

Everything that touches a workspace asks the multicluster manager for it
(`GetCluster`) and uses that workspace's own client, with the typed API
objects. `agents` uses `virtual-workspaces/edges` for the paths it hands out
and `controllers/identity` for the token; only the `edges` virtual workspace,
which dispatches the two verbs to it, depends on `agents`.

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

- `make build-edges` builds it and embeds it. The server serves each file as an object of the export's `ui` resource, `GET /clusters/<cluster>/apis/edges.railgrid.ai/v1alpha1/ui/main.js`, which kcp forwards like any other.
- `assets/addon.yaml` says so (`spec.ui`: the group and version), and `init` writes it to the Addon. `init` also binds the export in the add-on's own workspace, where the hub reads the bundle, as itself, for the console.
- The console loads it from its own path, `/addons/edges/main.js`,
  which the hub fetches from that address. The hub does this for core add-ons
  only: the script runs as the console's own code.
- The console lists the add-on in the navigation of every workspace that
  bound it, attaches the element on `…/addons/edges/…`, and tells it where it
  is through its `railgridContext` property: the workspace's cluster, the rest
  of the address, the theme, and a `fetch` that acts as the signed-in user but
  reaches only that workspace in kcp and the bundle's own files.

The pages read and write the workspace's `KubernetesCluster`, `LinuxServer` and `MacOSServer`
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
- **Open terminal** (`ctx.openTerminal`): a shell on a Linux host, or on a Mac
  whose agent reported Remote Login on, over the
  edge's `ssh` verb, in the console's terminal dock, where it stays open while
  the user moves around.

The agent command is `railgrid-agent --credential <credential>`; for a
Kubernetes edge the page also shows the chart's `helm upgrade --install`. The page reads
the credential from the edge's `agent-credential` verb when the command is
shown, and keeps it only while it is.
The shared components are the console's (`portal/src/portalkit`), imported from
source, and the styles are the console's tokens and recipes: `portal/src/style.css`
holds only the layout particular to edges.

After changing `portal/`, rebuild (`make build-edges`, or let Tilt) and reload
the page: a document loads an add-on's script once.

## The agent

`railgrid-agent` runs on the edge. It only dials out, and only to kcp: it
holds the tunnel open on its edge's `proxy` verb, which kcp forwards to the
add-on, and reports on the edge as the edge's identity.

```sh
railgrid-agent --credential <the edge's agent credential>
```

- **The credential.** The edge's `agent-credential` verb answers whoever may
  call it (a GET, so `get` on `<resource>/agent-credential`) with the token of
  the edge's own ServiceAccount, kcp's address and CA, and which edge it is
  for, encoded in one string. The console puts it in the command. It works
  for as long as the edge exists; there is no join step and nothing is saved.
- **The tunnel.** The agent opens a WebSocket on
  `/clusters/<cluster>/apis/edges.railgrid.ai/v1alpha1/<resource>/<name>/proxy`
  with its token. kcp authorizes it as `get` on `<resource>/proxy`, which only
  the edge's identity is granted, and the add-on checks the caller is that
  identity. When the add-on dials the edge, the agent opens the connection
  back on `.../proxy/pickup[/<replica>]`, the same way.
- **A Kubernetes cluster** serves the API of the cluster at `--kubeconfig`, or
  of the cluster the agent runs in, as the identity that configuration has
  there. Everyone who reaches the cluster through the edge acts as that one
  identity; who may use the edge is decided in the workspace.
  In the cluster itself, install it with the chart
  (`deploy/charts/railgrid-edge-agent`, published with every release next to
  its image `ghcr.io/railgrid/railgrid-edge-agent`); the edge's page shows
  the command with the credential in it:

  ```sh
  helm upgrade --install railgrid-edge-agent oci://ghcr.io/railgrid/charts/railgrid-edge-agent \
    --version <the platform's release, without the v> \
    --namespace railgrid-edge-agent --create-namespace \
    --set-string credential=<the edge's agent credential>
  ```

  The chart keeps the credential in a Secret (or reads `existingSecret`) and
  binds the agent's ServiceAccount to `rbac.clusterRole`, `cluster-admin`
  unless set. The `agent-credential` verb also answers with the add-on's
  release (`release`, empty for a build that is none), which the page pins
  `--version` to. `make lint-edge-agent-chart` lints it; `make
  docker-build-edge-agent` builds the image.
- **A Linux server** carries bytes to the machine's sshd (`--ssh-port`) and
  tells the workspace how to log in: `--ssh-user` with `--ssh-password` or
  `--ssh-private-key`, or, with neither, a key it generates and adds to the
  `authorized_keys` of the user it runs as. It also reports sshd's host key,
  which sessions are then verified against.
- It reports its version on the edge (`status.agentVersion`).
- **A Mac** is a server too, and its agent is the same binary built for
  darwin (`GOOS=darwin go build ./pkg/addons/edges/cmd/agent`). The credential
  says the edge is a `MacOSServer`; there is no flag for it. The agent runs
  as the user whose harnesses it offers, in a terminal or under the user's own
  launchd job, never with `sudo`: its harness runners are its own children,
  as that user, with their state under `--state-dir`. SSH is the Mac's Remote
  Login: when something answers on `--ssh-port` as the tunnel connects, the
  agent hands SSH credentials over as a Linux server's does (with neither
  `--ssh-password` nor `--ssh-private-key`, a key it authorizes in the user's
  `~/.ssh/authorized_keys`); with Remote Login off it touches nothing SSH and
  the Mac is an edge for its harnesses alone. It also reports the machine in
  `status.labels` (`kubernetes.io/os`, `kubernetes.io/arch`). A root agent on a
  Mac must be named an existing account with `--runner-user`; it creates none.
- **A server's harnesses**, Linux or Mac: see [Coding harnesses](#coding-harnesses).

Every flag has a `RAILGRID_AGENT_*` environment variable. `--state-dir`
(default `~/.railgrid`) holds the SSH key a server agent generates, the last
`spec.harness` it saw, and the state of harness runners it runs as itself.

- **Labels.** `--label key=value` (repeatable, or comma-separated in
  `RAILGRID_AGENT_LABELS`) puts the edge's own labels into its
  `status.labels`, next to a Mac's `kubernetes.io/os` and `/arch`. The agent
  is the only writer of `status.labels`: a label dropped from the flags is
  removed at the next connect. `kubernetes.io/` keys are refused.
- **Debugging.** `--debug-addr 127.0.0.1:6060` serves pprof and `/healthz`.
  Keep it on loopback.
- **The binary.** Every release attaches `railgrid-agent-$(uname -s)-$(uname -m)`
  (Linux x86_64 and aarch64, Darwin x86_64 and arm64) to its GitHub release;
  the edge's page shows the download command for the add-on's own release.

### Keeping it running

`railgrid-agent install --credential <credential> [agent flags]` keeps a Linux
server's or a Mac's agent running with the flags given (package
`agent/install`); `railgrid-agent uninstall` removes it, and `--dry-run` on
either prints what would be written and run. The credential goes into a file
only the agent's account reads (`--credential-file`), never into the unit or
the job, and `--ssh-password` is refused: give `--ssh-private-key`, or neither.

| Who installs | What | Runs |
|---|---|---|
| root on Linux | the system unit `/etc/systemd/system/railgrid-agent.service` (`--unit-name`), state in `/var/lib/railgrid-agent` | from boot |
| a user on Linux | a user unit in `~/.config/systemd/user` | while logged in; from boot with `loginctl enable-linger` |
| a user on a Mac | the LaunchAgent `~/Library/LaunchAgents/com.railgrid.agent.<edge>.plist` | as that user, while logged in |
| root on a Mac | a LaunchDaemon in `/Library/LaunchDaemons`, run as `--worker-user` (required) | as that account, from boot |

A Mac's agent never runs as root: its harnesses run as the account it runs as.
A Kubernetes edge's agent is not installed this way but with the chart.

### Trying it locally

Tilt has two edges under **edges**, started by clicking them. Each creates its
edge in the dev user's workspace, starts something to connect and runs a real
agent for it on this machine:

| Resource | Edge | What it connects |
|---|---|---|
| `edge-kubernetes` | `KubernetesCluster` `dev-kubernetes` | a kind cluster, `railgrid-edge` |
| `edge-server` | `LinuxServer` `dev-server` | an sshd in a container, on `127.0.0.1:2222` (`railgrid` / `password`) |
| `edge-macos` | `MacOSServer` `dev-macos` | this Mac itself, its agent running as you: its harnesses, and its Remote Login if on |

`dev-server`'s agent runs on this machine, so with the default `spec.harness`
it offers the coding harnesses installed here (`claude`, `codex`), keeping
their runners' state under `.kcp/runners/`.

Without Tilt: `make dev-edge-create EDGE=server && make dev-edge-run EDGE=server`.
`make dev-edge-down` removes the kind cluster and the container. Then, as
yourself:

```sh
kubectl --server "$DEV_URL/clusters/<cluster>/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/dev-kubernetes/k8s" \
    --token <your token> get nodes
```

## Coding harnesses

A Linux server or a Mac can run coding harnesses, Claude Code and Codex, for other
add-ons: an agent's turn is dispatched to a **runner** on the machine, which
launches the CLI in a workspace directory, streams its events back, parks on
permission prompts and questions, and reports usage and the result. The
protocol is runner/v1 (`runner/`).

**What the machine offers** is the edge's `spec.harness`:

```yaml
spec:
  harness:
    mode: auto            # auto (default): every harness installed; none; explicit
    enabled: [claude]     # with explicit only
    permissionMode: acceptEdits   # or bypassPermissions: the machine's ceiling
    allowedTools: ["Bash(git *)"] # pre-approved on this machine
```

The agent watches its edge and applies a change without a restart. Its
`--harness` flag (`RAILGRID_AGENT_HARNESS`: `auto`, `none` or a list) only
seeds what it runs before it has seen the edge; the edge wins.

**The agent** runs one runner per harness the edge asks for and the machine
has: itself again, as `railgrid-agent runner --harness <name>`, on a loopback
port with a bearer it generates, restarted when it fails. It looks for the CLI
on its `PATH` and in the usual install directories. Run as root, it runs the
runners as `--runner-user` (`RAILGRID_AGENT_RUNNER_USER`), creating
`railgrid-runner` when none is named; otherwise as itself. A runner's state,
and the workspace directories and clones its turns run in, are kept under
`<state-dir>/runners/<edge>/<harness>` (as root, under the runner account's
`~/.railgrid/runner/`); switching a harness off stops the runner and keeps
them. No harness credential is kept on the machine: each turn brings its own.

The agent reports every harness it knows in `status.harnesses` (detected,
enabled, ready, version, and why not), and sums them up in the `HarnessReady`
condition.

**The verb** reaches one harness's runner through the tunnel:

```
/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/linuxservers/{edge}/harness/{harness}/runner/v1/...
/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/macosservers/{edge}/harness/{harness}/runner/v1/...
```

kcp authorizes it on `linuxservers/harness` or `macosservers/harness` (a GET as `get`, a POST as
`create`, a PUT as `update`), and the add-on checks the caller may `get` the
edge, as for every verb. The add-on forwards it with nothing of the caller's,
the caller's bearer included; the agent adds the runner's own bearer. Event
streams go through as they are written, and are not cut off by kcp's request
timeout.

### Driving a harness from another add-on

A consumer imports the protocol and two packages, none of which pulls in the
edge's side:

```go
import (
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"          // runner/v1
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"   // one runner, through the verb
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch" // an attempt from start to end
)

// cfg is a credential in the edge's workspace, addressed at exactly
// https://<kcp>/clusters/<cluster>: a bearer (or bearer file, or a
// WrapTransport adding one) of an identity that may get the LinuxServer and
// get, create and update linuxservers/harness on it (for a Mac, EdgeRef.Kind
// client.KindMacOSServer: the MacOSServer and macosservers/harness). No client certificate,
// impersonation, exec plugin or proxy; unverified TLS only with
// client.AllowInsecureTLS().
c, err := client.New(cfg, client.EdgeRef{Cluster: cluster, Edge: "build-1", Harness: "claude"})
caps, err := c.Capabilities(ctx) // ready? which harness version, which toolchains
outcome, err := dispatch.Start(ctx, dispatch.Wrap(c), runner.StartRequest{
	RequestID: ..., TaskID: ..., AttemptID: ..., AttemptEpoch: 1,
	WorkspaceID: "agent-x", // or RepositoryID + BaseCommit (+ Repository to clone)
	Instructions: prompt,
	ApprovedInput: provenance,
	HarnessCredential: &runner.HarnessCredential{Kind: "claude-oauth", Value: token},
	AskPermission: true,
}, observer)
```

`client.New` checks nothing over the network; the first call reads the edge,
refuses one that does not list the harness as enabled in `status.harnesses`,
then reads the runner's capabilities and refuses a runner whose `runnerID`
(when `EdgeRef.RunnerID` is set) or protocol is not the expected one. A 401,
403 or 404 drops the cached coordinate. `dispatch` follows the attempt to its
receipt through the event stream (`Observer` sees text, tools and
checkpoints as they happen), and holds the rules a caller must not get wrong:
the receipt, not an event, says how an attempt ended; a park is a question or
a permission prompt, answered with `dispatch.ResumeRequest`; a cancel is done
when the receipt says so; reads are retried through a tunnel outage, never a
start. It persists nothing: a caller keeps the `Position` or `Snapshot` it
returns and rejoins from it (`Rejoin`, `RejoinSnapshot`, `ResumeSnapshot`).

## From the command line

```sh
railgrid edges                    # the edges of the current workspace
railgrid ssh build-1              # a shell on a Linux edge
railgrid ssh build-1 -- uname -a  # or one command; stdin is forwarded when piped
railgrid ssh mini                 # a shell on a Mac (Remote Login on)
railgrid ssh mac/mini             # the Mac, where a Linux server is called mini too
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
| `RAILGRID_HUB_EXTERNAL_URL` | kcp's public address, put into every agent credential |
| `RAILGRID_HUB_CA_FILE` / `RAILGRID_HUB_CA_DATA` | CA agents verify that address with |
| `PORT` | listen port (8088). kcp forwards verbs, the agents' tunnels among them, to `/clusters/` |
| `RAILGRID_EDGES_TLS_CERT_FILE`, `RAILGRID_EDGES_TLS_KEY_FILE` | serve TLS with this certificate instead of plain HTTP |
| `RAILGRID_METRICS_LISTEN` | Prometheus listener |
| `POD_NAME`, `POD_IP`, `EDGES_INTERNAL_PORT` | set all three to run more than one replica |

## The server

The add-on's server is a kcp virtual-workspace root API server, the same kind
the hub serves its own virtual workspaces from (`../sdk/virtualworkspace`). It
serves one virtual workspace, `edges`, at
`/clusters/<cluster>/apis/edges.railgrid.ai/...`: the verbs (the agents'
tunnels included), the `mcp` resource and the `ui` resource, all forwarded by
kcp and all decided about by the chain, in the workspace (below). Nothing else
is served but the API server's own `/healthz`, `/livez` and `/readyz`, where
readiness includes the virtual workspace's (whether the export's
virtual workspace answers and the reconcilers are watching).

It serves plain HTTP, for an address reached only by kcp and the add-on's own
clients over a trusted network; with `RAILGRID_EDGES_TLS_CERT_FILE` and
`RAILGRID_EDGES_TLS_KEY_FILE` it serves TLS.

## Who may use a verb

What kcp forwards goes through the API server's handler chain before the
add-on sees it, like a request to any Kubernetes API server. Nothing about a
request is believed because of where it came from. The chain asks kcp, in the workspace the request is for:

- who the request's bearer is (a TokenReview). kcp forwards a caller's own
  bearer; when it has none to forward (a browser hands its token to kcp as a
  WebSocket subprotocol) kcp presents its own credential and names the caller
  in `X-Remote-User`, `X-Remote-Group` and `X-Remote-Extra-*`, which are
  believed from kcp (`system:masters`) and from nobody else;
- whether they may use the verb, and may read the object it is on (two
  SubjectAccessReviews), or, for the `mcp` resource, whether they may use it,
  or, for a file of the `ui` resource, whether they may `get` it.

A caller who may not is refused with 403 before anything looks at the object,
so the answer says nothing about whether it exists; one who may, on an object
that is not there, gets 404. Answers are reused for ten seconds. After the
gate the add-on acts as itself, through its export's virtual workspace.

A caller who authenticates to kcp with a client certificate has no bearer
either. That works while kcp presents a bearer of its own, as the embedded kcp
does; a kcp set up to present a client certificate to the add-on instead would
need the add-on to verify it, which it does not do yet.

## What it does in a workspace that binds it

The export claims, each limited to objects labelled `railgrid.ai/owner: edges`
where the type allows a label:

- `secrets`, `namespaces`: SSH credentials of servers. The `ssh-credentials`
  verb writes what the agent hands over into one Secret in `railgrid-system`,
  named after the server's UID and owned by it; a reconciler makes the
  namespace and derives the server's `status.sshCredentials`,
  `status.sshHostKey` and `SSHHostKeyChanged` from the Secret.
- `serviceaccounts`, `clusterroles`, `clusterrolebindings`: one identity per
  edge, for its agent: a ServiceAccount whose role names that edge only, with
  its token in a Secret. The edge's reconciler creates it, owned by the edge,
  and watches it: what is deleted is created again, a role whose rules
  drifted is updated, a token Secret of the wrong type is replaced, and
  anything else changed (an owner reference, a binding's role or subjects)
  is reported on the edge's `AgentIdentity` condition rather than repaired.
  The
  `agent-credential` verb hands that token out; it does not expire, and
  deleting the Secret makes kcp issue a new one. When the edge is deleted,
  its finalizer deletes the token Secret, which revokes the token at once;
  kcp's garbage collector takes the rest after the edge is gone. Until the
  revocation succeeds (in a workspace whose binding has not accepted the
  `delete` claim on secrets yet) the edge is held, and `AgentIdentity` says
  why.

An edge also carries a second finalizer, for its tunnel: on deletion the
tunnel is closed (by whichever replica holds it, asked through the tunnel's
Lease) and the Lease removed. An edge with no live tunnel is released at
once.
- `tokenreviews`, `subjectaccessreviews`: authenticating and authorizing
  every caller of a verb, agents included.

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
