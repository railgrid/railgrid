# Rules for coding agents working in this repository

This repository is a **railgrid add-on**: an API of its own (Kubernetes-style
kinds) that workspaces of a railgrid organization bind, served by this one Go
binary. It was generated from the quickstart add-on of
`github.com/railgrid/railgrid` ({{RAILGRID_VERSION}}) and is built on its SDK,
`github.com/railgrid/railgrid/pkg/addons/sdk/addon`. Your job is usually to
turn the example kind, `Greeting`, into the add-on the user wants, its pages
in the console (`portal/`) included.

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
   `go vet ./...`, `go test ./...`, and for a change under `portal/`
   `make portal` (typecheck and build) and `make portal-test`. All must pass
   before you say you are done. If one fails, fix the cause and run them
   again. `go test` includes `TestTheAddonInstalls` (`main_test.go`): it
   fails when the Go API group, the CRDs' group, the verbs' resources and
   the plurals in `UI.ResourceRoutes` disagree, which `go build` does not see and which stops
   the running add-on.
5. **Every failed edit is redone.** A file edit that was rejected (stale,
   text not found) changed nothing: read the file again and redo it, with
   `apps__write_file` when much of the file changes. Before reporting, check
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
| `portal/src/addon.ts` | The pages' view of the API: `GROUP`, `VERSION`, the resource refs (plurals), the kind's TypeScript type, `BUILD_NAME`, `elementTag`. |
| `portal/src/api.ts` | Every request the pages make (list, get, create, delete, verbs), through `ctx.fetch`. |
| `portal/src/routes.ts` | Which page a path below the add-on's page is. |
| `portal/src/App.vue`, `portal/src/views/*.vue` | The pages. |
| `portal/src/main.ts`, `element.ts`, `context.ts` | The custom element and the console's context. Rarely changed. |
| `portal/src/portalkit/`, `portal/src/addons/`, `portal/src/lib/` | **Vendored** from railgrid's console. Never edit (see "Pages"). |
| `portal/dist/` | Build output, embedded into the binary. Only `.gitkeep` is source. |

Never write kcp `APIResourceSchema`s, `APIExport`s or other manifests: the
binary installs the API from `crds/` every time it starts, and the pages'
`ui` resource with it.

{{PART:generate}}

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
6. **main.go.** In `definition()`: `Name: "widgets"`; `Spec.Description`;
   `Spec.Logo` (`addon.SVGLogo(...)`); the resource variable
   (`greetings` → `widgets` via `.WithResource("widgets")`); each `Verbs`
   entry's `Resource` and `Name` and its handler (`greet`); `Controllers`
   (`controllers.SetupWidgets`); the package comment. The import alias
   `quickstartv1alpha1` becomes e.g. `widgetsv1alpha1` everywhere.
7. **tools.go.** Rename the tools (`list_greetings`, `create_greeting`),
   their descriptions, input schemas, `greetingSummary`, `summarize`, and the
   resource in `may`.
8. **Module path**, only if asked: `go.mod`'s `module` line and every import
   of the old module path.
9. **Pages** (`portal/`, see "Pages"). `portal/src/addon.ts`: `GROUP` and
   `VERSION` as in step 1, `greetings` → `widgets` (the plural, exactly),
   the `Greeting` type and its helpers, `BUILD_NAME = 'widgets'`. Move
   `portal/src/views/Greeting*.vue` to `Widget*.vue` (`move_file`) and
   rename inside them, in `App.vue`, `api.ts` (`greetingsAPI`, the `greet`
   verb) and `routes.ts` (the paths `greetings`, `greetings/<name>`). In
   `main.go`, `UI.Pages` and `UI.ResourceRoutes` must name the same paths
   and the plural `routes.ts` serves. `portal/package.json` and
   `portal/package-lock.json`: `name` (both top-level `"name"` and
   `packages[""].name` in `package-lock.json`). Then `make portal`.
10. **Search** for `quickstart`, `Greeting`, `greeting`, `greet` (unless you
   kept that verb on purpose): no hit may remain outside `AGENTS.md` and the
   vendored `portal/src/portalkit`, `portal/src/addons`, `portal/src/lib`.
   Fix every hit in Go, TypeScript, Vue, YAML and README; a hit in
   `groupversion_info.go` means step 1 is not done.
11. **Checks** (contract 4). Then report.

{{PART:add-kind}}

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
4. **Name it for what it does, and a list as a list.** The verb's name is
   kebab-case and is also its kind: the SDK serves `mint-token` as
   `MintTokenRequest`. A verb that only lists a collection is named
   `<kind>-list` (`issue-list`, kind `IssueListRequest`), never a bare plural
   (`issues`) or `list-issues`. If you write Go types for a verb's bodies,
   they are `<Verb>Request` and `<Verb>Response` (`IssueListRequest`,
   `IssueListResponse`): one type per direction, never one type holding both,
   and never a `Kind`/`KindList` pair, which is for stored kinds only.

## Add an MCP tool

`Tools` in `main.go` (`addon.Tool`, see `tools.go`) are the add-on's MCP
endpoint in every workspace that binds it; the hub folds them into the
workspace's MCP endpoint as `<binding>__<tool>`. A tool runs as the add-on,
and kcp only checked that the caller may reach the endpoint: **ask kcp first**
whether the caller may do what the tool is about to do (`call.Allowed`, as
`may` in `tools.go` does).

{{PART:uses}}

{{PART:pages}}

The assistant (`context.ts`): publish bounded passive context via
`ctx.publishViewState?.(...)` (see `views/GreetingDetail.vue`) so the
floating Workspace Assistant overlay knows what the person is viewing — do
not add generic `"Ask the assistant"` buttons to headers or toolbars.
`canAskAssistant(ctx)` / `ctx.askAssistant?.(draft)` are reserved for
explicit, contextual domain actions. `subscribeAssistant(ctx, handler)` in
`App.vue` hears when the person opens one of your objects from the
assistant's reply: return `true` when the page shows it itself (it already
shows that object: read it again), `false` to let the console navigate to
its route. All are absent on an older console: use optional chaining or
these helpers.

## Add a reconciler

Add `func(mcmanager.Manager) error` to `Controllers` in `main.go`; copy
`controllers/greeting.go`. The manager engages every workspace that bound the
add-on (multicluster-runtime): take the workspace from `req.ClusterName` with
`mgr.GetCluster`, never from configuration. Reconcilers run on one replica at a
time (leader election, handled by the SDK).

{{PART:rules}}
4. **Serve verbs, nothing else.** The SDK serves only the declared verbs; do
   not add HTTP routes or a REST API. Lists, creates and updates are the
   kinds themselves, through kcp.
5. Keep `make verify-generate vet test build` passing; CI runs the Go checks
   (`verify-generate`, `vet`, `go test ./...`) and portal checks
   (`portal-test`, `portal`) in parallel before building the image.

## Trying it in Railgrid

A project made from the "Add-on" Template has a **development add-on**
(`<project>-dev`, "<project> (dev)" in the catalog), served by the sandbox
with `go run . run` and bound in the project's workspace. Every synced Go or
CRD change restarts it, and it re-installs its API: within a few minutes
the new kinds, verbs and tools are served in the project's workspace. Try
them there: create an object and read its status, call a verb, or use the
MCP tools (`<binding>__<tool>`). A change that does not compile stops the
add-on until it does: `apps__development_logs` shows the compiler's error, and
`go build ./...` through `apps__exec_development` shows it too.

The pages rebuild without a restart: the sandbox runs `vite build --watch`
on `portal/` and the add-on serves `portal/dist` from disk
(`RAILGRID_ADDON_UI_DIR`), so a synced page change is in the console within
seconds (the console loads each new build itself). A page that does not
build shows in `apps__development_logs`; `apps__exec_development` (`["make", "portal"]`) also
runs the typecheck, which the watcher skips. The console shows a
development add-on's pages to its authors only.

{{PART:ship}}

{{PART:environment}}

The platform sets all of them in its sandbox and in production.

{{PART:run}}
