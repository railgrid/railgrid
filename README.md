<p align="center">
  <a href="https://railgrid.ai" title="Railgrid — Own the platform your infrastructure, apps, and agents run on">
    <img src="docs/assets/images/banner.svg" alt="Railgrid: one open control plane for infrastructure, internal apps, and governed AI agents. The console, the CLI and AI agents call one hub, which reaches core add-ons, organization add-ons and edges." width="100%">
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
  <a href="#getting-started"><b>Getting Started</b></a> ·
  <a href="#how-it-fits-together"><b>Architecture</b></a> ·
  <a href="#platform"><b>Platform</b></a> ·
  <a href="#developing-and-contributing"><b>Developing</b></a> ·
  <a href="https://railgrid.ai/docs/"><b>Docs</b></a>
</p>

# Own the Platform Your Infrastructure, Apps, and Agents Run On

**Railgrid** is an open-source, multi-tenant control plane built on [kcp](https://github.com/kcp-dev/kcp) that unifies your infrastructure, internal apps, and AI agents inside isolated, governed workspaces — under your own identity, permissions, and security boundary.

Add-ons publish Kubernetes-style APIs, versioned verbs, MCP tools, and console pages into each workspace. People, `kubectl`, the `railgrid` CLI, and AI agents reach them through one control plane under the same RBAC, while outbound reverse tunnels connect Kubernetes clusters, Linux hosts, and other Edges behind private networks.

For example, declare a workspace AI agent with approval gates, a background model, and a cron schedule:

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

Or build an add-on in Go with the [add-on SDK](pkg/addons/sdk/addon/addon.go) that installs its CRDs, reconciles resources across bound workspaces, serves custom verbs and MCP tools, and embeds its own console micro-frontend:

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

See [`pkg/addons/quickstart`](pkg/addons/quickstart) and the standalone [railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon) template to start your own add-on.

Railgrid is open source under the [Apache 2.0 license](LICENSE) and model-neutral from the ground up. This repository contains the hub (`railgrid-hub`), Kubernetes operator (`railgrid-operator`), CLI (`railgrid`), edge agent (`railgrid-agent`), Vue.js console, add-on SDK, and core add-ons. Railgrid is pre-1.0, and `v1alpha1` APIs may change between [releases](https://github.com/railgrid/railgrid/releases).

## Welcome

- **[Railgrid Cloud](https://console.railgrid.ai)**: Start in minutes on the hosted control plane with [Free, Team, and Enterprise plans](https://railgrid.ai/pricing/), or [contact us](https://railgrid.ai/contact/) for Enterprise deployments and support.
- **[Self-Host on Kubernetes](deploy/charts/railgrid-operator/README.md)**: Run the full platform in your own VPC or cluster with one Helm install using `railgrid-operator`.
- **[Documentation](https://railgrid.ai/docs/)**: Guides, concepts, and tutorials for workspaces, edges, apps, and agents.
- **[Blueprints & Solutions](https://railgrid.ai/solutions/)**: End-to-end workflows wiring apps, infrastructure, repositories, and agents together.
- **[Build an Add-on](hack/addon-scaffold/README.md)**: Turn internal APIs and data into workspace capabilities using the [add-on SDK](pkg/addons/sdk/addon/addon.go) and [railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon).
- **[Community Discord](https://discord.gg/aAtDWEAbwD)**: Ask questions, share what you are building, and talk with the Railgrid team.
- **[Blog](https://railgrid.ai/blog/)**: Engineering notes, releases, and product updates.

## Getting Started

Want to skip cluster setup? Sign in to **[Railgrid Cloud](https://console.railgrid.ai)** or run the full stack locally with [`make tilt`](#local-development).

To self-host Railgrid on Kubernetes (`1.29+`) with `railgrid-operator`:

1. **Install `railgrid-operator`**:

   ```bash
   helm install railgrid-operator oci://ghcr.io/railgrid/charts/railgrid-operator \
     --namespace railgrid-system --create-namespace
   ```

   You can also install directly from `deploy/charts/railgrid-operator`.

2. **Create a `Platform` and enable an add-on**:

   Apply a `Platform` (here using embedded kcp, managed Dex, managed Postgres, and an existing Gateway API `Gateway`) alongside any `PlatformAddon`s you want to run:

   ```yaml
   apiVersion: operator.railgrid.ai/v1alpha1
   kind: Platform
   metadata:
     name: railgrid
     namespace: railgrid
   spec:
     version: v0.4.0-rc.1 # match a published release tag
     externalURL: https://console.example.com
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

   See [the operator chart README](deploy/charts/railgrid-operator/README.md) for Gateway API, TLS/CA, `RuntimeCluster`, and external kcp/Postgres/OIDC configuration, and [`pkg/operator/README.md`](pkg/operator/README.md) for controller details.

3. **Build the CLI**:

   Build `bin/railgrid` from a checkout (`go.mod` carries `replace` directives for kcp and Kubernetes forks, so build from a clone rather than `go install ...@latest`):

   ```bash
   make build-cli
   ```

4. **Sign in and connect to workspaces and edges**:

   ```bash
   railgrid login --server https://console.example.com
   railgrid use                    # interactive picker for workspaces and edges
   railgrid use prod-eu-1          # point kubectl at a workspace or a Kubernetes edge
   railgrid use --workspace        # point kubectl back at the current workspace
   railgrid edges                  # list edges in the current workspace
   railgrid ssh build-1 -- uname -a
   ```

   Run `railgrid --help` for flags and subcommands.

## How It Fits Together

<p align="center">
  <img src="docs/assets/images/overview.svg" alt="The console, the railgrid CLI, kubectl and AI agents call railgrid hub and kcp. The hub and kcp hold workspaces, tenancy, the add-on catalog and MCP federation. Core add-ons and organization add-ons serve APIs, verbs, MCP tools and console pages through kcp. Edge agents on clusters, Linux hosts and Macs behind NAT dial out over reverse tunnels." width="100%">
</p>

kcp is the single front door for APIs, workspaces, virtual workspaces, and the console. The hub runs alongside kcp (or embeds it in a single-pod `Platform` and local development), serves the `authentication`, `tenancy`, `extensions`, `management`, `mcp`, and `portal` virtual workspaces, and reconciles organizations, workspaces, and add-on requests.

Each add-on installs its CRDs and `APIExport` into its own add-on workspace and serves virtual resources (verbs, MCP tools, and its embedded UI) back through kcp. Tenant workspaces bind the add-ons they want from the catalog; kcp routes every request with the caller's identity.

## Platform

### Capabilities

- **One boundary per team (Workspaces & Tenancy).** Every organization and team gets an isolated, governed workspace backed by kcp (`Organization`, `Workspace`, `User`, `Membership`), enforced by SSO / OIDC (including the operator-managed Dex) or static tokens and RBAC on every API, verb, and tool call.
- **Reach private networks safely (Edges).** Connect Kubernetes clusters, Linux hosts, and Macs behind corporate firewalls with `railgrid-agent` over outbound HTTPS reverse tunnels — no open inbound ports, VPN meshes, or bastion hosts — for `kubectl`, SSH, Kubernetes MCP tools, and coding-harness runners.
- **Ship internal apps on infrastructure you control (Infrastructure & App Studio).** Provision from platform-approved [kro](https://github.com/kro-run/kro) templates (`infrastructure`) and build and publish SSO-protected internal web apps (`apps`) wired to workspace repositories, data, and runtime stacks.
- **Run governed AI agents with budgets and approvals (AI & Agents).** Model-neutral AI machinery (`ai`) using your own LLM keys and coding-harness subscriptions, paired with scheduled, webhook, and channel-connected agents (`agents`) with hard spending caps and human sign-off on sensitive actions.
- **One governed MCP endpoint per workspace.** `/services/mcp/clusters/<cluster>/mcp` federates the tools of every add-on bound in a workspace (prefixed `<addon>__<tool>`), letting desktop AI tools such as Claude Code and Codex work through one endpoint without raw API keys or `.env` files on laptops. Every tool call runs through kcp as the caller.
- **Connect internal APIs and data (Add-ons & SDK).** Turn internal services into reusable workspace capabilities that grant exact, auditable verbs and tools instead of admin keys. Core and organization add-ons are standalone Go binaries built on the [add-on SDK](pkg/addons/sdk/addon/addon.go) and [add-on scaffold](hack/addon-scaffold/README.md) ([railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon)), each embedding its own console micro-frontend.
- **Platform services, workspace seeds, and billing.** Run platform-wide services in a `SystemWorkspace` and bind defaults into every team workspace via `WorkspaceSeed` ([management](pkg/hub/controllers/management/README.md)), with optional Stripe-backed plans and metering ([billing](docs/billing.md)).

### Core Add-ons

| Add-on | What it does |
|---|---|
| [`edges`](pkg/addons/edges/README.md) | `KubernetesCluster`, `LinuxServer`, and `MacOSServer` edges: outbound reverse tunnels, `kubectl`, SSH, per-edge MCP tools, and coding-harness runners |
| [`infrastructure`](pkg/addons/infrastructure/README.md) | Curated application templates (`Template`) and lifecycle-managed `Instance`s provisioned onto a `RuntimeCluster` via [kro](https://github.com/kro-run/kro) |
| [`ai`](pkg/addons/ai/README.md) | Model-neutral workspace AI machinery: `ModelProvider` (bring your own LLM keys or coding-harness logins), `Model`, `Skill`, `ToolConnection`, and the shared assistant engine |
| [`apps`](pkg/addons/apps/README.md) | App Studio: build and publish SSO-protected internal web apps (`Project`, `Session`, `Studio`) combining `infrastructure`, `code`, and `ai` |
| [`agents`](pkg/addons/agents/README.md) | Autonomous workspace assistants (`Agent`, `Run`, `Schedule`, `Webhook`, `Trigger`, `Channel`) with approval gates, spending caps, and Telegram, Slack, Discord, and email channels |
| [`code`](pkg/addons/code/README.md) | Source-code connections, repositories, deploy keys, packages, collaborators, commits, and pull requests (on GitHub today) |
| [`quickstart`](pkg/addons/quickstart), [`quickstart-database`](pkg/addons/quickstart-database), [`quickstart-backend`](pkg/addons/quickstart-backend) | Minimal reference add-ons (base, database, and backend+controller flavours) exported to [railgrid/scaffold-addon](https://github.com/railgrid/scaffold-addon) |

## Developing and Contributing

### Local development

Start the full local dev loop (managed Dex, Postgres, Vite portal dev server, hub with embedded kcp, core add-ons, and a `kro` kind cluster):

```bash
make tilt
```

Then open `https://console.127.0.0.1.sslip.io:6443/services/portal/` and sign in as `admin@example.com` / `password`. See [Tiltfile](Tiltfile) for `TILT_ARGS` options (`--external-kcp`, `--addons=`, `--no-kro`, `--switchboard=DIR`, `--metering=DIR`, `--addons-repo=DIR`).

Common `Makefile` targets (`make help` lists all of them):

| Target | What it does |
|---|---|
| `make build` | Build the hub, CLI, operator, edge agent, core add-ons, and helper binaries |
| `make build-hub-portal` | Build the Vue.js portal and embed it into `bin/railgrid-hub` |
| `make test` | Run Go unit tests |
| `make test-portal` | Run portal unit tests |
| `make e2e` | Run `test/e2e` against `bin/railgrid-hub` with embedded kcp (no Docker needed) |
| `make e2e-operator` | Run the operator end-to-end on a kind cluster (`kind`, `helm`, and Docker required) |
| `make codegen` | Regenerate deepcopy, CRDs, APIResourceSchemas, and sync operator chart CRDs |
| `make verify` | Run boilerplate, codegen, chart, scaffold, `vet`, `lint`, `build`, and `test` checks |

Pull requests are gated by Prow CI; see [hack/ci/prow/README.md](hack/ci/prow/README.md) for jobs and PR commands.

### Repository layout

| Path | Contents |
|---|---|
| `apis/` | Control-plane API types (`tenancy`, `extensions`, `management`, `operator`) |
| `cmd/` | `railgrid` CLI, `railgrid-hub`, `railgrid-operator`, and the `release` tagging helper |
| `config/` | Generated CRDs (`config/crds`, `config/operator/crds`) and embedded kcp bootstrap manifests (`config/kcp`) |
| `deploy/` | Dockerfiles and the [`railgrid-operator`](deploy/charts/railgrid-operator/README.md) Helm chart |
| `docs/` | Published docs and diagrams |
| `hack/` | Codegen scripts, local dev helpers, Dex login theme, Prow scripts, and the add-on scaffold exporter |
| `pkg/addons/` | Core add-ons (`edges`, `code`, `infrastructure`, `ai`, `apps`, `agents`), quickstart flavours, and `sdk/` |
| `pkg/cli/` | Core `railgrid` CLI commands and session/kubeconfig management |
| `pkg/hub/` | Hub server, kcp embedding/wiring, tenancy/management/metering controllers |
| `pkg/operator/` | `railgrid-operator` controllers (`Platform`, `PlatformAddon`, `RuntimeCluster`, `PlatformService`) |
| `pkg/virtual-workspaces/` | Virtual workspaces (`authentication`, `tenancy`, `extensions`, `management`, `mcp`, `portal`) |
| `portal/` | Main Vue.js console SPA and shared `portalkit` / `agentkit` modules |
| `test/e2e/` | End-to-end suite against embedded kcp |

## License

Apache 2.0. See [LICENSE](LICENSE).
