# Add-ons: kinds and tools

`tools/list` and `kubectl explain` have the full, current shapes. Every add-on
also has generated `list_<plural>` and `get_<singular>` tools for its kinds,
which only read.

These are the core add-ons. For any other add-on in the workspace, the same
three questions answer what it is: `kubectl api-resources` for its kinds,
`tools/list` for its tools, `skills_search` for its guides.

| Add-on | API group (`v1alpha1`) | Kinds |
|---|---|---|
| `agents` | `apps.ai.railgrid.ai` | `Project`, `Studio`, `Session` |
| `agents` | `agents.ai.railgrid.ai` | `Agent`, `Run`, `Schedule`, `Webhook`, `Trigger`, `Channel` |
| `ai` | `ai.railgrid.ai` | `ModelProvider`, `Model`, `Skill`, `SharedSkill`, `SkillSettings`, `ToolConnection` |
| `code` | `code.railgrid.ai` | `Connection`, `Repository`, `RepositoryCommit`, `RepositoryCheckout`, `RepositoryBuildStatus`, `PullRequest`, `DeployKey`, `Collaborator`, `Package` |
| `infrastructure` | `infrastructure.railgrid.ai` | `Template` (read-only catalog), `Instance` |
| `edges` | `edges.railgrid.ai` | `KubernetesCluster`, `LinuxServer`, `MacOSServer`, `WindowsServer` |

These kinds are cluster-scoped, so no `-n`. Use the full resource name in
scripts (`instances.infrastructure.railgrid.ai`), since short names can clash
between add-ons.

## Projects (`agents`)

A project is one web app: its source, a development sandbox, and production.
Its tools are served by the `agents` add-on. The platform's guides write them
`apps__…`, as its hosted agents see them; use the prefix `tools/list` shows.

| Step | Tools |
|---|---|
| Find, create | `list_projects`, `get_project`, `list_templates`, `create_project`, `select_project_template` |
| Source | `list_files`, `read_file`, `write_file`, `edit_file`, `delete_file` |
| Sandbox | `sync_development`, `development_status`, `development_logs`, `restart_development`, `exec_development` |
| Release | `list_checkpoints`, `promote_project` |
| Guides | `list_guides`, `read_guide` |

- `read_file` returns a `version`. Pass it as `expectedVersion` when you
  replace the file. On a conflict, read the file again.
- `exec_development` takes `argv` and runs no shell. For pipes use
  `["sh", "-c", "…"]`. A command still running returns a `requestID`: pass it
  as `idempotencyKey` to keep waiting instead of starting it twice.
- `simple-webapp` has the component `app`, with static files in `public/`.
  `application` has `web` and `api`, with static files in `web/public/`, and
  its own Postgres in `DATABASE_URL`.
- Servers listen on `0.0.0.0:$PORT`. Keep the `dev` and `start` scripts in
  `package.json` working, and `/api/health` on `application`. The database may
  still be starting, so retry the first connection and run migrations inside
  that same retry.
- Do not add a commit of your own to publish edits. The platform commits the
  working copy.

## Templates and instances (`infrastructure`)

Tools: `list_templates`, `describe_template`, `provision`, `list_instances`,
`get_instance`, `update_instance`, `delete_instance`, and for instances in
development mode `dev_sync`, `dev_exec`, `dev_logs`, `dev_restart`.

- Platforms ship templates such as `simple-webapp`, `application`, `worker`,
  `cron-job`, `database` and `redis-cache`. An operator may offer others.
- `provision` takes `template`, `name` and `values`. The inputs are in
  `describe_template`, or `.spec.schema` of the `Template`.
- `update_instance` merges into `values`: send only what changes, `null`
  removes. Roll a new image this way. Deleting and provisioning again loses a
  database's data.
- `spec.template` cannot be changed on an existing `Instance`.
- `values.railgridMode: development` runs a sandbox you push source to with
  `dev_sync`, without building an image. It cannot be changed later.
- `get_instance` returns the app's address in `status.url`. A private app has
  one too; it asks for sign-in.
- No tool shows the runs or logs of a `cron-job`. A Ready instance means the
  schedule is in place, not that a run succeeded.
- `connections.database` and `connections.cache` name a `database` or
  `redis-cache` instance of the same workspace, and inject `DATABASE_URL` or
  `REDIS_URL`. That Postgres has no TLS: use `sslmode=disable`.
- `env` values are stored in plain text on the `Instance`. Do not put secrets
  there.

## Repositories (`code`)

A `Connection` is one git account (GitHub today) and names the Secret with its
token. The console's "Connect with GitHub" makes both. A `Repository` belongs
to a connection.

- `commit_files` writes and deletes files in one commit. Send images and other
  binaries as base64 with `encoding: "base64"`.
- `checkout_repository` returns the tree inline, so it suits small repositories.
- `build_status` gives the last run of the build workflow with the log tail of
  each failed job. `rebuild` runs it again.
- `delete_repository` deletes the repository on the git host too, unless it was
  registered there as an existing one to keep.

## Hosted agents (`agents`, `ai`)

An `Agent` runs on a `Model`, or on a coding harness (Claude Code, Codex) on an
edge. `kubectl get models.ai.railgrid.ai` shows the models and which are Ready.

- `run_agent {agent, task}` answers at once with the run's name. `get_run`
  says how it went.
- A run in phase `PendingApproval` waits for a person to answer in the console.
- An `Agent` that is not Ready says why in its conditions, for example
  `ModelUsable`, `PermissionsReady` or `BackendReady`.
- A `Schedule` (`type: cron`, `schedule`, `timeZone`, `agentRef`, `task`) runs
  an agent on the clock. `spec.suspend: true` pauses it.

## Edges (`edges`)

An edge is a cluster or machine whose agent dials out to railgrid, so nothing
has to reach it from outside. Connect one with the console's wizard, which
gives the command to run there. That command holds the edge's credential.

- `list_edges` and `get_edge_status` say whether an edge is connected. With a
  Kubernetes edge connected, its cluster's tools are listed under `edges__` too.
- Everyone who reaches a cluster through its edge acts there as the agent's one
  identity, often cluster-admin. Be careful with writes.
- `railgrid ssh <edge>` opens a shell and needs a terminal. In scripts, put the
  command after `--`. A Mac needs Remote Login on, Windows its OpenSSH Server.
