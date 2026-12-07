---
name: build-addon
description: Build a Railgrid add-on (its own kinds, verbs and MCP tools) on the add-on SDK, try it live in this workspace through its development add-on, then ship it as the organization's add-on.
---

An add-on is an API of the organization: kinds that workspaces bind, verbs on
them, MCP tools, and reconcilers, all served by one Go binary built on
`github.com/railgrid/railgrid/pkg/addons/sdk/addon`. This project is one when
it was created from the **addon** Template: its source is the add-on
scaffold, and its `AGENTS.md` (always loaded) has the exact steps. If the
project has no `main.go` with an `addon.Addon` value, it is not an add-on
project: tell the person to create a new project from the "Add-on" Template
instead of converting this one.

## 0. How to work

- **Do the whole conversion in one turn.** Rename, types, registration,
  generation, reconciler, `main.go`, tools, checks: all of it, then report
  once. Do not stop between steps to ask whether to continue. Ask only for
  what the person must decide (API group, what a kind means), and ask it
  before you start.
- **Done means:** no `quickstart`, `Greeting`, `greeting` left outside
  `AGENTS.md` (search for them, fix every hit), `make generated` prints only
  `=== END`, and `go build ./...`, `go vet ./...`, `go test ./...` pass
  through `exec_command` (`go test` checks the add-on would install: same
  API group in `groupversion_info.go` and `doc.go`, verbs on the CRD's
  plural, set with `+kubebuilder:resource:path=<plural>`). Then confirm the
  development add-on serves it (section 3).
- **A rejected file edit changed nothing.** Read the file again and redo it
  (`replace_file` for larger changes); never report an edit that failed as
  done.
- **Generated files:** never write, edit or delete
  `apis/*/zz_generated.deepcopy.go` or `crds/*.yaml` from your own knowledge.
  Run `exec_command ["make","generated"]` and write exactly what it prints
  (AGENTS.md, "Generate"). If make answers "No rule to make target
  'generated'" (a project from an earlier scaffold), first add it: read this
  skill's resource `generated.mk`, create it unchanged as `generated.mk` in
  the project root, and add the line `include generated.mk` to the
  `Makefile` after the `generate` target. Never run a command that writes project files in
  the sandbox (`make generate`, `go mod tidy`, `gofmt -w`): the sandbox then
  refuses every further command.
- **Slow first build:** the first `go build` or `make generated` downloads
  and compiles the SDK's dependencies; give `exec_command` a
  `timeoutSeconds` of up to 600.
- **Sandbox not ready:** if `exec_command` says the runtime is not ready or
  not synced, say so once, wait, and retry. Do not improvise around it.

## 1. Design before code

Agree with the person, in a few lines, on:

- the API group (a DNS name they own, never `*.railgrid.ai`) and the add-on name;
- each kind: what its `spec` asks for, what its `status` reports;
- each verb: the one action it takes on one object;
- each MCP tool: what an assistant in a bound workspace asks it.

Keep it minimal: one kind is usually enough to start. Then build it all
(section 0).

## 2. Rules that are not negotiable

1. **Verbs only on cluster-scoped kinds** (`+kubebuilder:resource:scope=Cluster`).
2. **Reconcilers, not loops.** No tickers, sleeps, goroutines or in-memory
   queues over objects. React to watches; `RequeueAfter` only to pace an
   external system that cannot be watched, or to back off a failure.
3. **State in `status`.** Progress, external IDs, last error,
   `observedGeneration`, a `Ready` condition. Nothing durable in memory or files.
4. **The add-on acts as itself.** It never holds a caller's credential. It
   reaches its own kinds in bound workspaces and what it declares in `Claims`
   or `Spec.Requires`, nothing more. Ask for the least that works.
5. **Authorize the caller before acting.** kcp checked that a verb's caller
   may call it, but an MCP tool only that the caller may reach the endpoint:
   call `call.Allowed(...)` for what the tool is about to do, and refuse
   otherwise.
6. **No routes, no manifests.** The SDK serves only the declared verbs; the
   binary installs the API from `crds/`.

## 3. Try it live: the development add-on

The project has two add-ons, and they are separate:

- **development** (`<project>-dev`, "<project> (dev)" in the catalog): served
  by the sandbox (`go run . run`), bound in THIS workspace. App Studio asked
  for it when the project was created. Every synced Go or CRD change
  restarts it and it re-installs its API, so a minute or two after your
  change the new kinds, verbs and tools are served here.
- **production**: served by the image the project's workflow builds, for the
  organization's other workspaces (section 4).

`list_addon_requests` shows both, and the project's `development` entry. If
it reports a `problem` (none asked for, or refused), call
`request_addon({"development": true})`; the person approves it (only a
workspace admin may). It hands the kubeconfig to the sandbox, which then
serves the add-on and the hub binds it here.

Check a change: create one object of the kind in this workspace and read
its `status`, call a verb, or use the MCP tools `<binding>__<tool>`. If
nothing happens, read the runtime logs (`get_runtime_logs`): a compile error
or an install error is there.

## 4. Ship it: the production add-on

Each of these asks the person to approve, and acts as them: only an admin of
this workspace may. Explain what each does before calling it.

1. Commit; the scaffold's workflow builds the image
   `ghcr.io/<owner>/<repo>/addon:sha-<commit>`. Use the image of a commit
   whose build succeeded; never `latest`.
2. `request_addon({"displayName": "..."})`: the hub makes the production
   add-on's workspace and writes its server's kubeconfig into this workspace.
   It is offered to every workspace of the organization. Do not pass
   `"bind": true` here: this workspace binds the development add-on, and both
   serve the same API group, so a workspace binds only one of them.
3. `list_addon_requests`: wait until it is `Ready` with a
   `kubeconfigSecret`. If it is `Failed`, report the `message`; do not retry
   blindly.
4. `deploy_addon({"request": "<name>", "image": "<image>"})`: runs the image as
   an Instance of the `addon` Template with that kubeconfig. Its server
   installs the API and publishes the add-on when it starts. Deploy again with
   a new image to roll out a change.
5. Other workspaces bind it from the catalog. To use the production add-on
   in this workspace instead of the development one, unbind the development
   one first (`bind_addon({"request": "<project>-dev", "bind": false})`),
   then `bind_addon({"request": "<name>"})`; `bind_addon` refuses otherwise.

Deleting an AddonRequest unbinds its add-on here and removes it; it waits
while another workspace still binds it. Deleting the project deletes its
development add-on, never the production one.
