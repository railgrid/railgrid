---
name: build-addon
description: Build a Railgrid add-on (its own kinds, verbs and MCP tools) on the add-on SDK, run it in this workspace and bind it.
---

An add-on is an API of the organization: kinds that workspaces bind, verbs on
them, MCP tools, and reconcilers, all served by one Go binary built on
`github.com/railgrid/railgrid/pkg/addons/sdk/addon`. This project is one when
it was created from the **addon** Template: its source is the add-on
scaffold, and the scaffold's `AGENTS.md` (always loaded) has the SDK details.
If the project has no `main.go` with an `addon.Addon` value, it is not an
add-on project: tell the person to create a new project from the "Add-on"
Template instead of converting this one.

## 1. Design before code

Agree with the person, in a few lines, on:

- the API group (a DNS name they own, never `*.railgrid.ai`) and the add-on name;
- each kind: what its `spec` asks for, what its `status` reports;
- each verb: the one action it takes on one object;
- each MCP tool: what an assistant in a bound workspace asks it.

Keep it minimal: one kind is usually enough to start.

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
6. **No routes, no manifests.** The SDK serves only the declared verbs;
   `init` installs the API from `crds/`.

## 3. Build

Edit the scaffold (rename first, as its `AGENTS.md` says), then
`make generate` after any type change, and keep `make verify-generate vet test
build` passing. Commit; the scaffold's workflow builds the image
`ghcr.io/<owner>/<repo>/addon:sha-<commit>`. Use the image of a commit whose
build succeeded; never `latest`.

## 4. Ask for it, run it, bind it

Each of these asks the person to approve, and acts as them: only an admin of
this workspace may. Explain what each does before calling it.

1. `request_addon({"displayName": "...", "bind": true})`: the hub makes the
   add-on's workspace and writes its server's kubeconfig into this workspace.
   The add-on will be offered to every workspace of the organization.
2. `list_addon_requests`: wait until the request is `Ready` and has a
   `kubeconfigSecret`. If it is `Failed`, report the `message`; do not retry
   blindly.
3. `deploy_addon({"request": "<name>", "image": "<image>"})`: runs the image as
   an Instance of the `addon` Template with that kubeconfig. Its server
   installs the API and publishes the add-on when it starts. Deploy again with
   a new image to roll out a change.
4. With `"bind": true` the hub binds it here once published
   (`binding: Bound`); otherwise `bind_addon({"request": "<name>"})`.
5. Check it works: create one object of the new kind in this workspace and
   read its `status`, or call a verb. If nothing happens, read the Instance's
   logs with the infrastructure tools.

Deleting the AddonRequest unbinds the add-on here and removes it; it waits
while another workspace still binds it.
