---
name: railgrid
description: Use when driving a railgrid platform as a user from a laptop, CI, or an AI coding agent (Claude Code, Codex, Cursor) rather than developing railgrid itself. Covers installing and signing in with the railgrid CLI, picking a workspace, kubectl against a workspace, connecting an MCP client to the workspace endpoint, enabling add-ons, building and publishing web app projects, deploying containers and databases from infrastructure templates, running hosted agents, and reaching edge clusters and servers with kubectl or ssh. Read before answering any question about railgrid CLI commands, API addresses, workspace IDs, resource kinds, or MCP tool names.
---

# railgrid for coding agents

railgrid is a multi-tenant control plane built on kcp. You work in a
**workspace**, a Kubernetes-style API you reach with `kubectl`. **Add-ons**
enabled in it (`edges`, `code`, `infrastructure`, `ai`, `agents`, and others)
add kinds, verbs on those kinds, and MCP tools. Every call runs as you, with
your RBAC in that workspace.

This skill describes the five core add-ons. A platform usually has more, from
its operator or from your own organization, and they can bring most of the
tools you see. Each brings its own kinds, tools and guides: find them as rule 2
and the MCP section say.

There are three surfaces, and no separate REST API:

| Surface | For |
|---|---|
| `railgrid` CLI | sign in, switch workspace, list edges, ssh to a server |
| `kubectl` | every object in the workspace |
| the workspace's MCP endpoint | the add-ons' tools: projects, deploys, repositories, agent runs |

| More detail | Reference |
|---|---|
| Addresses, tokens, organizations, add-ons, MCP from a client or a shell | [references/access.md](references/access.md) |
| Projects, templates and instances, repositories, agents, edges | [references/addons.md](references/addons.md) |

**When the live platform disagrees with this file, the platform wins.** Ask it:
`railgrid --help`, `kubectl api-resources`, `kubectl explain <kind>.spec`, and
MCP `tools/list`.

## Rules

1. **There is no default address.** If you do not know it, ask the user. Sign
   in to the **API** address, which is not the console's address on most
   installations.
2. **Enumerate before you name something.** Add-ons, templates and tools differ
   per workspace. Never guess a tool or template name. The prefix of a tool's
   name in `tools/list` is its add-on.
3. **Name the context.** Use `kubectl --context railgrid` in scripts. The
   current context may point into an edge's cluster or somewhere else entirely.
4. **Secrets stay out of prompts, logs, commits and template `env` values.**
   Refer to a Secret by name wherever a field takes one.
5. **Ask the user first** before you delete anything (a deleted `Repository`
   can delete the repository on GitHub), publish an app, create a long-lived
   token, or start unattended work such as an agent run or a `Schedule`, which
   spends their model budget.
6. **Tell "not yet" from "failed".** Read `.status.conditions` and its messages
   before you retry or recreate an object.
7. **Tests must not fall back to the user's real session.** Give them their own
   `--kubeconfig` file.

## Connect

```bash
command -v railgrid || curl -fsSL https://downloads.railgrid.ai/install.sh | sh   # into ~/.local/bin
railgrid login --server https://<api address>     # opens the browser
railgrid use --list                               # your workspaces and the edges in this one
railgrid use <workspace>                          # by name, <organization>/<workspace>, or ID
kubectl --context railgrid api-resources
```

- No browser on this machine: `railgrid login --server … --device`. A static
  token: `--token <token>`. `RAILGRID_SERVER` stands in for `--server`.
- The session is the context `railgrid` in the kubeconfig. After a browser or
  device sign-in it renews itself. `your railgrid session has expired` means
  the user has to run `railgrid login` again.
- `railgrid use` without arguments is interactive in a terminal, and prints the
  list when there is none.
- To try railgrid with no installation at hand, `railgrid local up` runs one on
  this computer (kind, about 10 to 15 minutes the first time). `railgrid local
  down` deletes it and everything in it.

### MCP

One endpoint per workspace serves the tools of every add-on enabled there:

```
<api address>/services/mcp/clusters/<cluster>/mcp
```

If this session already lists railgrid tools, use them. Otherwise the console's
MCP page gives a ready command, or build it as in
[references/access.md](references/access.md). Tools are named
`<add-on>__<tool>`, and the client adds its own prefix, as in
`mcp__railgrid__infrastructure__provision`.

**The MCP connection and the CLI are separate.** Each has its own workspace,
and they may differ. Compare the workspace ID in the MCP server's instructions
(or its `railgrid://workspace` resource) with the end of the server URL in
`kubectl --context railgrid config view --minify` before you use both on one
task.

Two tools have no add-on prefix, `skills_search` and `skills_read`. They read
the workspace's own guides, which match the installed release. **Search them
before you build something**: `skills_search {"query": "build app"}`, then
`skills_read {"id": "<id>"}`. The platform's own guides have ids such as
`system:build-app`, and the add-ons' ones `addon:<add-on>/<name>`.

## Pick the surface

| You want to | Use |
|---|---|
| See what exists | `kubectl --context railgrid get <kind>`, or an add-on's `list_*` and `get_*` tools |
| Build a web app | `agents__create_project`, then its file and development tools |
| Deploy an image, a database or a cron job | `infrastructure__provision`, or an `Instance` with kubectl |
| Write a document, a spreadsheet or slides | the `worksuite__*` tools, if that add-on is enabled; `skills_search` finds its guides |
| Commit to a managed repository | `code__commit_files` |
| See why a build failed | `code__build_status` |
| Run a hosted agent | `agents__run_agent`, then `agents__get_run` |
| Use a cluster behind an edge | `railgrid use <edge>`, then `kubectl` |
| Use a server or a Mac | `railgrid ssh <edge> -- <command>` |
| Enable an add-on | the console, or an `AddonBinding` ([references/access.md](references/access.md)) |

## Playbook: build and publish a web app

Needs the `agents`, `infrastructure` and `code` add-ons, and a Ready code
`Connection` when the source should be kept in a git repository.

1. Read the platform's guide: `skills_read {"id": "system:build-app"}`. It may
   write the tools `apps__…`, as agents inside the platform see them. Here they
   are `agents__…`.
2. `agents__list_templates`. Take `simple-webapp` for one container or a
   single-page app, `application` for web + API + Postgres. The `addon*`
   templates are for railgrid add-ons only.
3. `agents__create_project` with `name`, `displayName` and `templateName`.
4. `agents__list_files`, then `agents__read_file` on `AGENTS.md` and
   `package.json`: the scaffold's contract.
5. Edit with `agents__write_file`, `agents__edit_file` and
   `agents__delete_file`. The platform commits the edits itself.
6. `agents__sync_development`, then `agents__development_status` and
   `agents__development_logs`. `agents__exec_development` runs the tests.
7. When the user asks to publish, check `agents__list_checkpoints` and call
   `agents__promote_project`. It promotes the latest built release, or the one
   `commitSHA` or `releaseID` names.

An edit that was saved, a sync that succeeded and an app that works are three
separate facts. Report only what you checked. A private preview answers an
anonymous `curl` with a redirect to sign-in, which is not a failure.

If the project tools do not work, a sandbox without a project still does:
`infrastructure__provision` with `values.railgridMode: development`, then
`infrastructure__dev_sync` and `infrastructure__dev_exec`. Tell the user what
they give up: such an app has no project, no repository and no releases.

## Playbook: deploy a container or a database

```bash
kubectl --context railgrid get templates.infrastructure.railgrid.ai
kubectl --context railgrid get template.infrastructure.railgrid.ai simple-webapp -o jsonpath='{.spec.agent.usage}'
kubectl --context railgrid apply -f - <<'YAML'
apiVersion: infrastructure.railgrid.ai/v1alpha1
kind: Instance
metadata: {name: shop-db}
spec:
  template: database
  values: {name: shop-db}
---
apiVersion: infrastructure.railgrid.ai/v1alpha1
kind: Instance
metadata: {name: shop}
spec:
  template: simple-webapp
  values:
    name: shop
    image: ghcr.io/example/shop:1.0.0
    port: 8080
    access: private            # public is the default
    connections: {database: shop-db}
YAML
kubectl --context railgrid get instances.infrastructure.railgrid.ai
```

Read the template's `usage` first: it is the contract for ports, environment
and connections. The app's address, port included, is `.status.url` of the
Instance (`infrastructure__get_instance` returns it under `status`). `spec.exposure: internal` on a template means its instances
never get a URL.

## Playbook: work on an edge

```bash
railgrid edges                         # name, type and whether the agent is connected
railgrid use prod-eu-1                 # kubectl now talks to the cluster behind the edge
kubectl get nodes
railgrid use --workspace               # and back
railgrid ssh build-1 -- uname -a       # Linux, Mac or Windows; mac/<name> when names clash
```

`railgrid` commands and `kubectl --context railgrid` keep talking to the
workspace while kubectl's current context points into an edge.

## When something fails

| You see | It means |
|---|---|
| `not logged in` / `your railgrid session has expired` | run `railgrid login`; the user completes it |
| `the server doesn't have a resource type …` | the add-on is not enabled here, or the context is wrong |
| `Some resources are temporarily unavailable: [mcp… ui…]` | a harmless kubectl warning in a workspace; ignore it |
| MCP answers 401 | the token is expired, revoked or missing |
| MCP answers 403 `you have no access to this workspace` | just that, or the wrong `<cluster>` in the URL |
| `503: the add-on runs without a runtime cluster` | the platform has nowhere to run workloads; tell the user, do not retry |
| `HTTP 502` from every project tool | the server behind the projects API is not reachable. Try once more, then tell the user. In a workspace from before `agents` took over projects, an old `apps` binding next to `agents` causes it: `kubectl --context railgrid get apibindings.apis.kcp.io agents -o yaml` then says `bound by other APIBindings`. Unbinding `apps` cuts off the Projects made under it, so list them and ask first |
| `internal_error` or `service_unavailable` from a tool | usually a short outage behind the add-on. Send the same call again with the **same** `requestID`: it finishes what was started, where a new one can leave a duplicate |
| `runtime status: … connection refused` from `dev_sync` | the sandbox is still starting; wait a few seconds and send it again |
| curl: `SSL certificate problem` | a local installation with its own CA; see [references/access.md](references/access.md) |
| an object stays not Ready | read `.status.conditions[].message` |
