<p align="center">
  <a href="https://railgrid.ai" title="Railgrid — The open platform where teams and agents build, create, and ship">
    <img src="docs/assets/images/banner.jpg" alt="Railgrid — The open platform where teams and agents build, create, and ship" width="100%">
  </a>
</p>

<p align="center">
  <a href="https://discord.gg/aAtDWEAbwD"><img src="https://img.shields.io/badge/Discord-Join%20Community-5865F2?logo=discord&logoColor=white" alt="Discord"></a>
  <a href="https://github.com/railgrid/railgrid/releases"><img src="https://img.shields.io/github/v/release/railgrid/railgrid?include_prereleases" alt="GitHub Release"></a>
  <a href="https://pkg.go.dev/github.com/railgrid/railgrid"><img src="https://pkg.go.dev/badge/github.com/railgrid/railgrid.svg" alt="Go Reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/railgrid/railgrid" alt="License"></a>
</p>

<p align="center">
  <a href="#welcome"><b>Welcome</b></a> ·
  <a href="#getting-started"><b>Getting started</b></a> ·
  <a href="#how-it-fits-together"><b>Architecture</b></a> ·
  <a href="#platform"><b>Platform</b></a> ·
  <a href="#developing-and-contributing"><b>Developing</b></a> ·
  <a href="https://railgrid.ai/docs/"><b>Docs</b></a>
</p>

# The open platform where teams and agents build, create, and ship

Railgrid is an open-source, multi-tenant control plane built on [kcp](https://github.com/kcp-dev/kcp) where teams get everyday work done and build software alongside AI agents connected to their systems, infrastructure, and data. Each team gets an isolated workspace under your own identity provider, permissions, and network boundary.

Add-ons publish Kubernetes-style APIs, versioned verbs, MCP tools and console pages into each workspace. People, `kubectl`, the `railgrid` CLI and AI agents all reach them through the same control plane and the same RBAC. Kubernetes clusters, Linux hosts and other edges on private networks dial out to it over reverse tunnels.

A workspace AI agent, for example, is declared like any other resource. This one has an approval gate on its GitHub tools, a cheaper model for background work and a weekday schedule:

```yaml
apiVersion: agents.ai.railgrid.ai/v1alpha1
kind: Agent
metadata: {name: helper}
spec:
  displayName: Helper
  systemPrompt: You keep an eye on our deploys.
  runtime:
    type: Model
    model:
      modelRef: {name: gpt-5}             # an ai.railgrid.ai Model
      background: {name: gpt-5-mini}      # schedules and triggers run on this
  tools:
    interactive: {connections: [{name: github}], requireApproval: ["github:*"]}
    background: {connections: [{name: github}]}
  channels:
    - {name: primary, channelRef: {name: team-telegram}, primary: true}
---
apiVersion: agents.ai.railgrid.ai/v1alpha1
kind: Schedule
metadata: {name: morning}
spec:
  agentRef: helper
  type: cron
  schedule: "0 8 * * 1-5"
  timeZone: Europe/Vilnius
  task: Summarize what failed overnight.
```

An add-on is a Go binary on the [add-on SDK](pkg/addons/sdk/addon/addon.go). It installs its CRDs, reconciles resources across the workspaces that bind it, serves custom verbs and MCP tools, and embeds its own console micro-frontend:

```go
func main() {
	addon.Main(addon.Addon{
		Name:        "quickstart",
		Group:       quickstartv1alpha1.GroupName,
		Version:     quickstartv1alpha1.Version,
		AddToScheme: quickstartv1alpha1.AddToScheme,
		CRDs:        crds(),
		Verbs:       []addon.Verb{{Resource: "greetings", Name: "greet", Handle: greet}},
		Tools:       tools,
		Controllers: []func(mcmanager.Manager) error{controllers.SetupGreetings},
		UI: &addon.UI{
			Files: portalFiles(),
			Pages: []extensionsv1alpha1.AddonPage{{DisplayName: "Greetings", Path: "greetings"}},
		},
	})
}
```

[`pkg/addons/quickstart`](pkg/addons/quickstart) is the add-on above in full, and [railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon) is the same project exported as a standalone repository to start your own from.

Railgrid is licensed under [Apache 2.0](LICENSE) and ties you to no model vendor. This repository holds the hub (`railgrid-hub`), the Kubernetes operator (`railgrid-operator`), the CLI (`railgrid`), the edge agent (`railgrid-agent`), the Vue.js console, the add-on SDK and the core add-ons. Railgrid is pre-1.0, so `v1alpha1` APIs can change between [releases](https://github.com/railgrid/railgrid/releases).

<p align="center">
  <img src="docs/assets/images/hub-overview.svg" alt="Railgrid: the open platform where teams and agents build, create, and ship. The console, the CLI and AI agents call one hub, which reaches core add-ons, organization add-ons and edges." width="100%">
</p>

## Welcome

- [Railgrid Cloud](https://console.railgrid.ai) is the hosted control plane, with [Free, Team and Enterprise plans](https://railgrid.ai/pricing/). [Contact us](https://railgrid.ai/contact/) about Enterprise deployments and support.
- [Self-host on Kubernetes](deploy/charts/railgrid-operator/README.md): `railgrid-operator` runs the whole platform in your own cluster or VPC from one Helm install.
- The [documentation](https://railgrid.ai/docs/) has guides, concepts and tutorials for workspaces, edges, apps and agents, and the [blueprints](https://railgrid.ai/solutions/) show complete workflows that wire apps, infrastructure, repositories and agents together.
- [Build an add-on](hack/addon-scaffold/README.md) to turn an internal API or dataset into a workspace capability, with the [add-on SDK](pkg/addons/sdk/addon/addon.go) and [railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon).
- The [Discord](https://discord.gg/aAtDWEAbwD) is where to ask questions and show what you are building; the Railgrid team is there too. Releases and engineering notes go on the [blog](https://railgrid.ai/blog/).

## Getting started

If you would rather not set up a cluster, sign in to [Railgrid Cloud](https://console.railgrid.ai).

### On your computer

To try Railgrid on your own computer, you need [Docker Desktop](https://docs.docker.com/get-docker/) (or OrbStack, Colima, Rancher Desktop or Podman) with about 4 CPUs and 8 GB of memory, and the `kind`, `kubectl` and `helm` commands (`brew install kind kubectl helm` on macOS). Then:

```bash
curl -fsSL https://downloads.railgrid.ai/install.sh | sh   # the railgrid command
railgrid local up                                         # about 10 to 15 minutes the first time
```

`railgrid local up` checks the computer first and says how to fix what is missing. It offers to make your browser trust the local Railgrid, then opens the console when it is ready; you are signed in without a password. `railgrid local stop` and `railgrid local start` pause and resume it, and `railgrid local down` deletes it. To work on Railgrid itself, see [Local development](#local-development).

### On Kubernetes

To self-host on Kubernetes 1.29 or newer with `railgrid-operator`:

1. Install `railgrid-operator`. The chart is also in `deploy/charts/railgrid-operator`.

   ```bash
   helm install railgrid-operator oci://ghcr.io/railgrid/charts/railgrid-operator \
     --namespace railgrid-system --create-namespace
   ```

2. Create a `Platform` and enable an add-on. This one uses embedded kcp, the managed Dex and Postgres, and a Gateway API `Gateway` that already exists. `externalURL` is the console's address and `apiURL` is the API's; the operator routes both through the Gateway.

   ```yaml
   apiVersion: operator.railgrid.ai/v1alpha1
   kind: Platform
   metadata:
     name: railgrid
     namespace: railgrid
   spec:
     version: v0.4.0-rc.6 # a published release tag
     externalURL: https://console.example.com
     apiURL: https://api.example.com
     kcp:
       embedded: {}
     gateway:
       parentRef:
         name: public
         namespace: gateway-system
   ---
   apiVersion: operator.railgrid.ai/v1alpha1
   kind: PlatformAddon
   metadata:
     name: edges
     namespace: railgrid
   spec:
     platformRef:
       name: railgrid
   ```

   The [operator chart README](deploy/charts/railgrid-operator/README.md) covers the Gateway API routes, TLS and CA, `RuntimeCluster`, and external kcp, Postgres and OIDC. [`pkg/operator/README.md`](pkg/operator/README.md) describes the controllers.

3. Install the CLI. The installer puts the latest release in `~/.local/bin` (`RAILGRID_VERSION` and `INSTALL_DIR` override both):

   ```bash
   curl -fsSL https://downloads.railgrid.ai/install.sh | sh
   ```

   Or build it from a checkout with `make build-cli`. `go.mod` has `replace` directives for the kcp and Kubernetes forks, so `go install ...@latest` does not work.

4. Sign in, with the API's address, and point `kubectl` at workspaces and edges:

   ```bash
   railgrid login --server https://api.example.com
   railgrid use                    # interactive picker for workspaces and edges
   railgrid use prod-eu-1          # point kubectl at a workspace or a Kubernetes edge
   railgrid use --workspace        # point kubectl back at the current workspace
   railgrid edges                  # list edges in the current workspace
   railgrid ssh build-1 -- uname -a
   ```

   `railgrid --help` lists the flags and subcommands.

5. Optionally, teach your coding agent to use Railgrid. This installs the [`railgrid` skill](skills/railgrid/SKILL.md) for Claude Code and Codex:

   ```bash
   railgrid skills install
   ```

## How it fits together

<p align="center">
  <img src="docs/assets/images/overview.svg" alt="The console, the railgrid CLI, kubectl and AI agents call railgrid hub and kcp. The hub and kcp hold workspaces, tenancy, the add-on catalog and MCP federation. Core add-ons and organization add-ons serve APIs, verbs, MCP tools and console pages through kcp. Edge agents on clusters, Linux hosts and Macs behind NAT dial out over reverse tunnels." width="100%">
</p>

Two addresses face the outside. The API address is kcp's: every workspace, API and virtual workspace, the sign-in included, is served there and every request carries the caller's identity. The console address is the hub's own web listener, which serves the console and nothing else. The hub runs next to kcp, or embeds it for a single-pod `Platform` and for local development; it serves the `authentication`, `tenancy`, `extensions`, `management` and `mcp` virtual workspaces through kcp and reconciles organizations, workspaces and add-on requests.

Each add-on installs its CRDs and `APIExport` into a workspace of its own and serves its virtual resources (verbs, MCP tools and its embedded UI) back through kcp. A team's workspace binds the add-ons it wants from the catalog.

## Platform

### Capabilities

- Workspaces and tenancy. Every organization and team gets an isolated workspace on kcp (`Organization`, `Workspace`, `User`, `Membership`). Sign-in is SSO or OIDC (the operator can manage a Dex for you) or static tokens, and RBAC applies to every API, verb and tool call.
- Edges. `railgrid-agent` connects Kubernetes clusters, Linux hosts and Macs behind corporate firewalls over an outbound HTTPS reverse tunnel, so there are no inbound ports, VPN meshes or bastion hosts to run. The tunnel carries `kubectl`, SSH, Kubernetes MCP tools and coding-harness runners.
- Infrastructure. The `infrastructure` add-on provisions from platform-approved [kro](https://github.com/kro-run/kro) templates onto runtime clusters you control.
- AI and agents. The `ai` add-on holds the model machinery and uses your own LLM keys and coding-harness subscriptions; the `agents` add-on runs agents on schedules, webhooks and chat channels, with spending caps and human approval on sensitive actions, and builds and publishes SSO-protected internal web apps wired to workspace repositories, data and runtime stacks.
- One MCP endpoint per workspace. `/services/mcp/clusters/<cluster>/mcp` federates the tools of every add-on bound in the workspace, each prefixed `<addon>__<tool>`, so Claude Code, Codex and other desktop AI tools need one endpoint and no raw API keys or `.env` files on laptops. Every tool call runs through kcp as the caller.
- Add-ons and the SDK. An internal service becomes a workspace capability that grants exact, auditable verbs and tools instead of an admin key. Core and organization add-ons are standalone Go binaries on the [add-on SDK](pkg/addons/sdk/addon/addon.go), started from the [add-on scaffold](hack/addon-scaffold/README.md) ([railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon)), each with its own console micro-frontend.
- Platform services, workspace seeds and billing. Platform-wide services run in a `SystemWorkspace`, a `WorkspaceSeed` binds defaults into every team workspace ([management](pkg/hub/controllers/management/README.md)), and plans and metering can be backed by Stripe ([billing](docs/billing.md)).

### Core add-ons

| Add-on | What it does |
|---|---|
| [`edges`](pkg/addons/edges/README.md) | `KubernetesCluster`, `LinuxServer` and `MacOSServer` edges: outbound reverse tunnels, `kubectl`, SSH, per-edge MCP tools and coding-harness runners |
| [`infrastructure`](pkg/addons/infrastructure/README.md) | Curated application templates (`Template`) and lifecycle-managed `Instance`s provisioned onto a `RuntimeCluster` with [kro](https://github.com/kro-run/kro) |
| [`ai`](pkg/addons/ai/README.md) | Workspace AI machinery: `ModelProvider` (your own LLM keys or coding-harness logins), `Model`, `Skill`, `ToolConnection` and the shared assistant engine |
| [`agents`](pkg/addons/agents/README.md) | Workspace agents (`Agent`, `Run`, `Schedule`, `Webhook`, `Trigger`, `Channel`) with approval gates, spending caps and Telegram, Slack, Discord and email channels, plus web app projects (`Project`, `Studio`) |
| [`code`](pkg/addons/code/README.md) | Source-code connections, repositories, deploy keys, packages, collaborators, commits and pull requests (GitHub today) |
| [`quickstart`](pkg/addons/quickstart), [`quickstart-database`](pkg/addons/quickstart-database), [`quickstart-backend`](pkg/addons/quickstart-backend) | Minimal reference add-ons (base, database, and backend with a controller) exported to [railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon) |

## Developing and contributing

### Local development

`make tilt` starts the whole stack: the managed Dex and Postgres, the Vite dev server for the console, the hub with embedded kcp, the core add-ons and a kind cluster running `kro`.

```bash
make tilt
```

The console is at `https://console.127.0.0.1.sslip.io:8443/` and the API at `https://api.127.0.0.1.sslip.io:6443`; sign in as `admin@example.com` with the password `password`. `alice@example.com` and `bob@example.com` are ordinary users with the same password, for testing across users. Your browser has to accept the self-signed certificate of the API address once as well. The [Tiltfile](Tiltfile) documents the `TILT_ARGS` options (`--external-kcp`, `--addons=`, `--no-kro`, `--switchboard=DIR`, `--metering=DIR`, `--addons-repo=DIR`).

The `Makefile` targets you will use most (`make help` lists all of them):

| Target | What it does |
|---|---|
| `make build` | Build the hub, CLI, operator, edge agent, core add-ons and helper binaries |
| `make build-hub-portal` | Build the Vue.js console and embed it into `bin/railgrid-hub` |
| `make test` | Run the Go unit tests |
| `make test-portal` | Run the console's unit tests |
| `make e2e` | Run `test/e2e` against `bin/railgrid-hub` with embedded kcp (no Docker needed) |
| `make e2e-operator` | Run the operator end to end on a kind cluster (`kind`, `helm` and Docker required) |
| `make local-up` | `railgrid local up` with the operator chart and images built from this checkout (`make local-down` deletes it) |
| `make codegen` | Regenerate deepcopy, CRDs and APIResourceSchemas, and sync the operator chart's CRDs |
| `make verify` | Run the boilerplate, codegen, chart and scaffold checks, then `vet`, `lint`, `build` and `test` |

Prow CI gates pull requests; [hack/ci/prow/README.md](hack/ci/prow/README.md) lists the jobs and the PR commands.

### Repository layout

| Path | Contents |
|---|---|
| `apis/` | Control-plane API types (`tenancy`, `extensions`, `management`, `operator`) |
| `cmd/` | The `railgrid` CLI, `railgrid-hub`, `railgrid-operator` and the `release` tagging helper |
| `config/` | Generated CRDs (`config/crds`, `config/operator/crds`) and the embedded kcp's bootstrap manifests (`config/kcp`) |
| `deploy/` | Dockerfiles and the [`railgrid-operator`](deploy/charts/railgrid-operator/README.md) Helm chart |
| `docs/` | Published docs and diagrams |
| `hack/` | Codegen scripts, local dev helpers, the Dex login theme, Prow scripts and the add-on scaffold exporter |
| `pkg/addons/` | Core add-ons (`edges`, `code`, `infrastructure`, `ai`, `agents`), the `apps` module `agents` embeds, the quickstart flavours and `sdk/` |
| `pkg/cli/` | The `railgrid` CLI's commands and its session and kubeconfig handling |
| `pkg/hub/` | The hub server, kcp embedding and wiring, and the tenancy, management and metering controllers |
| `pkg/operator/` | `railgrid-operator` controllers (`Platform`, `PlatformAddon`, `RuntimeCluster`, `PlatformService`) |
| `pkg/virtual-workspaces/` | Virtual workspaces (`authentication`, `tenancy`, `extensions`, `management`, `mcp`) and the console handler |
| `portal/` | The Vue.js console and the shared `portalkit` and `agentkit` modules |
| `skills/` | Agent skills `railgrid skills install` puts into Claude Code and Codex |
| `test/e2e/` | End-to-end suite against embedded kcp |

## License

Apache 2.0. See [LICENSE](LICENSE).
