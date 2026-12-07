# Rules for coding agents working in this repository

This repository is a **railgrid add-on**: an API of its own (Kubernetes-style
kinds) that workspaces of a railgrid organization bind, served by this one Go
binary. It was generated from the quickstart add-on of
`github.com/railgrid/railgrid` ({{RAILGRID_VERSION}}) and is built on its SDK,
`github.com/railgrid/railgrid/pkg/addons/sdk/addon`. Your job is usually to
turn the example kind, `Greeting`, into the add-on the user wants.

## Working contract

1. **Finish the whole job in one turn.** Do not stop to ask "shall I
   continue?" or "do you want me to...?" between steps. Ask only when the
   user must decide something you cannot (the API group they own, what a kind
   means). Report once, at the end: what changed, the result of the checks.
2. **A rename is done when nothing of the old name is left and it builds.**
   After a rename, search for every old name (`grep` for `quickstart`,
   `Greeting`, `greeting`, the old group) and fix each hit, then run the
   checks below. Never report a rename as done before that.
3. **Generated files are made by the generator, never by hand.** Never edit,
   write from memory, or delete `apis/*/zz_generated.deepcopy.go` or
   `crds/*.yaml` yourself. Change the Go types, then regenerate (see
   "Generate"). Do not delete a generated file to "fix" a build: a missing
   one breaks the build and the embedded CRDs.
4. **Checks.** After every change: generate, then `go build ./...`,
   `go vet ./...`, `go test ./...`. All four must pass before you say you are
   done. If one fails, fix the cause and run them again. `go test` includes
   `TestTheAddonInstalls` (`main_test.go`): it fails when the Go API group,
   the CRDs' group and the verbs' resources disagree, which `go build` does
   not see and which stops the running add-on.
5. **Every failed edit is redone.** A file edit that was rejected (stale,
   text not found) changed nothing: read the file again and redo it, with
   `replace_file` when much of the file changes. Before reporting, check
   each file you meant to change really changed.
6. **Sandbox not ready?** If a command cannot run because the development
   sandbox is not ready (no runtime, not synced), say so once, wait, and try
   again. Do not work around it by writing generated files by hand or by
   skipping the checks.

## Layout

| Path | What it is |
|------|------------|
| `main.go` | The add-on as one `addon.Addon` value: name, API group and version, embedded CRDs, verbs, MCP tools, reconcilers, catalog text. `addon.Main` turns it into the binary. |
| `apis/v1alpha1/doc.go` | Package doc and the `+groupName=` marker: the API group. |
| `apis/v1alpha1/groupversion_info.go` | `GroupName`, `Version`, and `addKnownTypes`, which registers every kind and its list. |
| `apis/v1alpha1/types_<kind>.go` | One file per kind: Go types with kubebuilder markers. |
| `apis/v1alpha1/zz_generated.deepcopy.go` | Generated. |
| `crds/<group>_<plural>.yaml` | Generated, one per kind, embedded into the binary. |
| `controllers/<kind>.go` | The reconcilers. |
| `tools.go` | The add-on's MCP tools. |

Never write kcp `APIResourceSchema`s, `APIExport`s or other manifests: the
binary installs the API from `crds/` every time it starts.

## Generate

- **On a workstation or in CI** (the files may be written): `make generate`.
- **In an App Studio sandbox** (`exec_command`): commands there must never
  write project files. The sandbox's files are the project's working copy;
  a command that writes or deletes one makes the sandbox refuse every further
  command. So never run `make generate`, `go mod tidy`, `gofmt -w` or any
  other writing command there. Instead:
  1. `exec_command ["make", "generated"]`. It writes nothing and prints each
     generated file that must change as `=== FILE <path>` followed by its
     whole content, `=== DELETE <path>` for one that must go, and `=== END`.
  2. Write each `=== FILE` with the file tools, content exactly as printed,
     byte for byte (create the file, or replace it whole); delete each
     `=== DELETE`. Do not rewrap, reformat or shorten anything.
  3. Run `make generated` again: it must print only `=== END`. If it prints
     a file again, your copy differs: write it again.
  The first run installs `controller-gen` into `bin/` (not source) and can
  take a few minutes; pass `timeoutSeconds` up to 600.
- Dependencies: never `go mod tidy` in the sandbox. `go mod tidy -diff`
  prints the change to `go.mod`/`go.sum` without writing it; apply it with
  the file tools.
- Formatting: `gofmt -l .` lists badly formatted files; fix them by hand.

## Turn Greeting into your kind (in this order)

Example: kind `Widget` (plural `widgets`) in group `widgets.example.com`,
add-on name `widgets`. Use the user's names.

1. **API group.** `apis/v1alpha1/groupversion_info.go`: `GroupName =
   "widgets.example.com"`. `apis/v1alpha1/doc.go`: the comment and
   `+groupName=widgets.example.com`. Both, the same value: the CRDs take
   the group from doc.go, the add-on from `GroupName`. Never ship `quickstart.railgrid.ai`, and
   never any `*.railgrid.ai` group.
2. **Types.** Move `apis/v1alpha1/types_greeting.go` to
   `apis/v1alpha1/types_widget.go` (`move_file`), then in it rename
   `Greeting`→`Widget`, `GreetingList`→`WidgetList`, `GreetingSpec`→`WidgetSpec`,
   `GreetingStatus`→`WidgetStatus`, and write the spec and status fields the
   user wants. Keep the markers (`object:root`, `subresource:status`),
   `ObservedGeneration` and `Conditions`, and name the plural yourself:
   `+kubebuilder:resource:path=widgets,scope=Cluster`. Without `path`
   controller-gen invents it (`Todo` becomes `todoes`), and every
   `WithResource(...)` and verb `Resource` must be that exact plural.
3. **Registration.** `groupversion_info.go`, `addKnownTypes`:
   `&Widget{}, &WidgetList{}`.
4. **Generate** (see above). This replaces `zz_generated.deepcopy.go` and
   `crds/quickstart.railgrid.ai_greetings.yaml` with
   `crds/widgets.example.com_widgets.yaml` (the old CRD is a `=== DELETE`).
5. **Reconciler.** Move `controllers/greeting.go` to `controllers/widget.go`;
   rename `GreetingReconciler`, `SetupGreetings`, `Message`, the controller
   `Named(...)`, and every `quickstartv1alpha1.Greeting`. Write the real
   reconcile logic (status only on change, `observedGeneration`, a `Ready`
   condition).
6. **main.go.** In `definition()`: `Name: "widgets"`; `Spec.Description`; the resource variable
   (`greetings` → `widgets` via `.WithResource("widgets")`); each `Verbs`
   entry's `Resource` and `Name` and its handler (`greet`); `Controllers`
   (`controllers.SetupWidgets`); the package comment. The import alias
   `quickstartv1alpha1` becomes e.g. `widgetsv1alpha1` everywhere.
7. **tools.go.** Rename the tools (`list_greetings`, `create_greeting`),
   their descriptions, input schemas, `greetingSummary`, `summarize`, and the
   resource in `may`.
8. **Module path**, only if asked: `go.mod`'s `module` line and every import
   of the old module path.
9. **Search** for `quickstart`, `Greeting`, `greeting`, `greet` (unless you
   kept that verb on purpose): no hit may remain outside `AGENTS.md`. Fix
   every hit in Go, YAML and README; a hit in `groupversion_info.go` means
   step 1 is not done.
10. **Checks** (contract 4). Then report.

## Add a kind

1. `apis/v1alpha1/types_<kind>.go`, as in step 2 above.
2. Register it and its list in `addKnownTypes`.
3. Generate. Every file in `crds/` is installed; nothing else is needed.

## Add a verb

A verb is an action on one object:
`POST /clusters/<workspace>/apis/<group>/<version>/<resource>/<name>/<verb>`.

1. **Verbs are served only on cluster-scoped kinds**
   (`+kubebuilder:resource:scope=Cluster`).
2. Add `addon.Verb{Resource: "<plural>", Name: "<verb>", Handle: fn}` to `Verbs`
   in `main.go`. See `greet` in `main.go`.
3. In the handler: `addon.Input(r, &in)` decodes the body `{"input": ...}`;
   answer with `addon.Result(w, v)` or `addon.Fail(w, status, code, message)`.
   `call.Name` is the object, `call.Caller` who called, and `call.Workspace` a
   client of the caller's workspace **acting as the add-on**. kcp has already
   checked that the caller may use the verb and read the object.

## Add an MCP tool

`Tools` in `main.go` (`addon.Tool`, see `tools.go`) are the add-on's MCP
endpoint in every workspace that binds it; the hub folds them into the
workspace's MCP endpoint as `<binding>__<tool>`. A tool runs as the add-on,
and kcp only checked that the caller may reach the endpoint: **ask kcp first**
whether the caller may do what the tool is about to do (`call.Allowed`, as
`may` in `tools.go` does).

## Add a reconciler

Add `func(mcmanager.Manager) error` to `Controllers` in `main.go`; copy
`controllers/greeting.go`. The manager engages every workspace that bound the
add-on (multicluster-runtime): take the workspace from `req.ClusterName` with
`mgr.GetCluster`, never from configuration. Reconcilers run on one replica at a
time (leader election, handled by the SDK).

## Rules

1. **Reconcilers, not loops.** No tickers or `for { sleep }` over objects, no
   goroutines or in-memory queues that own state. A change in one object that
   affects another is a watch (`Watches` with a mapping function), not a
   requeue. `RequeueAfter` only paces polling of an external system that
   cannot be watched, or backs off a failed call.
2. **State lives in `status`.** Every durable fact (progress, external IDs,
   last error) is a field on the object. Never process memory, local files or
   a ConfigMap of the add-on's own. Reconcile idempotently: compare first,
   write `status` only on change, set `observedGeneration` and a `Ready`
   condition.
3. **The add-on acts as itself in bound workspaces.** It never holds a
   caller's credential. It can reach its own kinds there and what it claims,
   nothing else. Anything more (e.g. `Secrets` with a label, another add-on's
   kinds) is declared: `Claims` (`install.Claim`; a claim on core `secrets` must
   set `MatchLabels`) or `Spec.Requires` for another add-on. Ask for the
   least that works.
4. **Serve verbs, nothing else.** The SDK serves only the declared verbs; do
   not add HTTP routes or a REST API. Lists, creates and updates are the
   kinds themselves, through kcp.
5. Keep `make verify-generate vet test build` passing; CI runs exactly these.

## Trying it in App Studio

A project made from the "Add-on" Template has a **development add-on**
(`<project>-dev`, "<project> (dev)" in the catalog), served by the sandbox
with `go run . run` and bound in the project's workspace. Every synced Go or
CRD change restarts it, and it re-installs its API: within a few minutes
the new kinds, verbs and tools are served in the project's workspace. Try
them there: create an object and read its status, call a verb, or use the
MCP tools (`<binding>__<tool>`). A change that does not compile stops the
add-on until it does: `get_runtime_logs` shows the compiler's error, and
`go build ./...` through `exec_command` shows it too.

## Environment

| Variable | Meaning |
|----------|---------|
| `RAILGRID_ADDON_KUBECONFIG` | Kubeconfig of the add-on's identity in its add-on workspace (`KUBECONFIG` if unset). |
| `RAILGRID_ADDON_URL` | Address kcp reaches this server at; same as `--url`. Required when there are verbs. |
| `RAILGRID_ADDON_TLS_CERT_FILE`, `RAILGRID_ADDON_TLS_KEY_FILE` | The server's certificate, one kcp trusts. |
| `RAILGRID_ADDON_KCP_CLIENT_CA_FILE` | CA of the client certificate kcp presents. Without it and the certificate, no forwarded call is served. |
| `PORT` | Port the server listens on; 8080 if unset. |
| `RAILGRID_METRICS_LISTEN` | Metrics address; `:9090` if unset, empty disables. |

The platform sets all of them in its sandbox and in production.

## Run it yourself

`bin/addon` has three subcommands:

- `init --url URL [--write-kubeconfig FILE]`: installs the API into the add-on
  workspace (schemas and APIExport generated from `crds/`, the address kcp
  forwards verbs to, and the `Addon` object that offers it to the
  organization's workspaces). Run once with the author's own kubeconfig;
  `--write-kubeconfig` writes the kubeconfig of the identity the server runs as.
- `serve`: serves the verbs and runs the reconcilers.
- `run --url URL`: `init`, then `serve`. This is what the container runs, with
  the server's kubeconfig, every time it starts: a new image is a new version
  of the API.

```sh
make build
RAILGRID_ADDON_KUBECONFIG=author.kubeconfig bin/addon init --url "$URL" --write-kubeconfig server.kubeconfig
RAILGRID_ADDON_KUBECONFIG=server.kubeconfig RAILGRID_ADDON_URL="$URL" \
  RAILGRID_ADDON_TLS_CERT_FILE=tls.crt RAILGRID_ADDON_TLS_KEY_FILE=tls.key \
  RAILGRID_ADDON_KCP_CLIENT_CA_FILE=kcp-client-ca.crt bin/addon run
```
