# Rules for coding agents working in this repository

This repository is a **railgrid add-on with a database**: an API of its own
(Kubernetes-style kinds) that workspaces of a railgrid organization bind,
served by this one Go binary, which keeps what does not fit an object in
Postgres. It was generated from the guestbook add-on of
`github.com/railgrid/railgrid` ({{RAILGRID_VERSION}}, the scaffold's
`database` flavour) and is built on its SDK:
`github.com/railgrid/railgrid/pkg/addons/sdk/addon` and `.../sdk/database`.
Your job is usually to turn the example (the kind `Guestbook`, and its
entries, rows of the database) into the add-on the user wants, its pages in
the console (`portal/`) included.

## Working contract

1. **Finish the whole job in one turn.** Do not stop to ask "shall I
   continue?" or "do you want me to...?" between steps. Ask only when the
   user must decide something you cannot (the API group they own, what a kind
   means). Report once, at the end: what changed, the result of the checks.
2. **A rename is done when nothing of the old name is left and it builds.**
   After a rename, search for every old name (`grep` for `guestbook`,
   `Guestbook`, `entries`, `Entry`, `sign`, the old group) and fix each hit,
   then run the checks below. Never report a rename as done before that.
3. **Generated files are made by the generator, never by hand.** Never edit,
   write from memory, or delete `apis/*/zz_generated.deepcopy.go` or
   `crds/*.yaml` yourself. Change the Go types, then regenerate (see
   "Generate"). Do not delete a generated file to "fix" a build: a missing
   one breaks the build and the embedded CRDs. Migrations are not generated,
   and an applied one is frozen: see "The database".
4. **Checks.** After every change: generate, then `go build ./...`,
   `go vet ./...`, `go test ./...`, and for a change under `portal/`
   `make portal` (typecheck and build) and `make portal-test`. All must pass
   before you say you are done. If one fails, fix the cause and run them
   again. `go test` includes `TestTheAddonInstalls` (`main_test.go`): it
   fails when the Go API group, the CRDs' group, the verbs' resources and
   the plurals in `UI.ResourceRoutes` disagree, or a migration is misnamed,
   which `go build` does not see and which stops the running add-on. The
   tests of the database's statements run only where
   `RAILGRID_TEST_POSTGRES_URL` is set (CI, `make test-database`); elsewhere
   they are skipped, which is not a pass: try the change in the
   development add-on.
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
| `main.go` | The add-on as one `addon.Addon` value: name, API group and version, embedded CRDs, verbs, MCP tools, reconcilers, the database (`Dependencies`), catalog text. `addon.Main` turns it into the binary. |
| `apis/v1alpha1/doc.go` | Package doc and the `+groupName=` marker: the API group. |
| `apis/v1alpha1/groupversion_info.go` | `GroupName`, `Version`, and `addKnownTypes`, which registers every kind and its list. |
| `apis/v1alpha1/types_<kind>.go` | One file per kind: Go types with kubebuilder markers. |
| `apis/v1alpha1/zz_generated.deepcopy.go`, `crds/*.yaml` | Generated. The CRDs are embedded into the binary. |
| `migrations/NNNN_<name>.sql` | The database's schema, embedded and applied in order when the add-on starts. |
| `entries/` | Every SQL statement the add-on makes, as Go functions, with their tests. |
| `controllers/<kind>.go` | The reconcilers. `guestbook.go` deletes a book's rows before the book goes. |
| `tools.go` | The add-on's MCP tools. |
| `portal/src/addon.ts` | The pages' view of the API: `GROUP`, `VERSION`, the resource refs (plurals), the TypeScript types of the kind and of the rows, `BUILD_NAME`, `elementTag`. |
| `portal/src/api.ts` | Every request the pages make (the kind through the kube client, the rows through the verbs), through `ctx.fetch`. |
| `portal/src/routes.ts` | Which page a path below the add-on's page is. |
| `portal/src/App.vue`, `portal/src/views/*.vue` | The pages. |
| `portal/src/main.ts`, `element.ts`, `context.ts` | The custom element and the console's context. Rarely changed. |
| `portal/src/portalkit/`, `portal/src/addons/`, `portal/src/lib/` | **Vendored** from railgrid's console. Never edit (see "Pages"). |
| `portal/dist/` | Build output, embedded into the binary. Only `.gitkeep` is source. |

Never write kcp `APIResourceSchema`s, `APIExport`s or other manifests: the
binary installs the API from `crds/` every time it starts, and the pages'
`ui` resource with it.

## What goes where: kinds or the database

- **A kind** (kcp is its system of record) for the desired state and the
  status of whatever users manage: watched, authorized by RBAC, listed in
  the console and visible to the assistant. A guestbook is a kind.
- **The database** for what does not fit an object: history and events,
  collections too large or too queried to be objects (one object per
  signature would not do), data derived from objects. A signature is a row.
- Never desired state in the database alone, never a copy of a kind's spec
  or status in a table that another part reads instead of the object, never
  state in process memory or local files.

{{PART:generate}}

## Turn Guestbook into your kind (in this order)

Example: kind `Notebook` (plural `notebooks`) whose rows are `notes`, in
group `notebooks.example.com`, add-on name `notebooks`. Use the user's
names.

1. **API group.** `apis/v1alpha1/groupversion_info.go`: `GroupName =
   "notebooks.example.com"`. `apis/v1alpha1/doc.go`: the comment and
   `+groupName=notebooks.example.com`. Both, the same value. Never ship
   `guestbook.railgrid.ai`, and never any `*.railgrid.ai` group.
2. **Types.** Move `apis/v1alpha1/types_guestbook.go` to
   `types_notebook.go` (`move_file`), rename `Guestbook`, `GuestbookList`,
   `GuestbookSpec`, `GuestbookStatus`, write the fields. Keep the markers
   (`object:root`, `subresource:status`), `ObservedGeneration` and
   `Conditions`, and name the plural yourself:
   `+kubebuilder:resource:path=notebooks,scope=Cluster`.
3. **Registration.** `addKnownTypes`: `&Notebook{}, &NotebookList{}`.
4. **Generate.** `crds/guestbook.railgrid.ai_guestbooks.yaml` becomes a
   `=== DELETE`, the new CRD a `=== FILE`.
5. **Schema.** The project has not run anywhere that matters yet, so
   rewrite `migrations/0001_create_entries.sql` as
   `0001_create_notes.sql` (once it has run in production, add a migration
   instead: "The database"). Keep the `workspace` column first and in the
   primary key, and the owning object's uid column.
6. **Statements.** Move `entries/` to `notes/` (package `notes`): one Go
   function per statement, every one through a `database.Workspace`, and its
   test in `notes_test.go`.
7. **Reconciler.** `controllers/guestbook.go` to `controllers/notebook.go`:
   rename, keep the finalizer pattern (rename `Finalizer` to
   `notebooks.example.com/notes`), and its delete of the object's rows.
8. **main.go.** `Name`, `Spec.Description`, `Spec.Logo` (`addon.SVGLogo(...)`), the resource variable, the verbs
   (`sign`, `entries` and their handlers), `Controllers`, the package
   comment, the import alias `guestbookv1alpha1`.
9. **tools.go.** The tools, their descriptions and schemas,
   `guestbookSummary`, and `may`'s resource.
10. **Pages** (see "Pages"): `addon.ts` (`GROUP`, `VERSION`, `guestbooks`,
    the `Guestbook` and `Entry` types and helpers, `BUILD_NAME`), the views
    `Guestbook*.vue`, `App.vue`, `api.ts` (`guestbooksAPI`, `sign`,
    `entries`), `routes.ts`, `UI.Pages` and `UI.ResourceRoutes` in
    `main.go`, `package.json`'s `name`, and `package-lock.json`'s `name`
    (both top-level and `packages[""].name`).
11. **Search** for `guestbook`, `Guestbook`, `entries`, `entry`, `sign`,
    `quickstart`: no hit may remain outside `AGENTS.md` and the vendored
    `portal/src/portalkit`, `portal/src/addons`, `portal/src/lib`.
12. **Checks** (contract 4). Then report.

{{PART:add-kind}}

## The database

The add-on's database is Postgres, at `RAILGRID_ADDON_DATABASE_URL`. `main`
makes it with `database.New(database.Options{Migrations: migrations.Files()})`
and hands it to `definition`, which lists it in `Dependencies`: the add-on
starts it when it serves, applies the migrations, and is not ready, saying
why, until it has (also when the variable is unset). Statements made before
that fail with `database.ErrNotReady`.

**Every row belongs to a workspace.** One add-on serves every workspace that
bound it from one database. Every table has a `workspace text NOT NULL`
column, first in its primary key and its indexes, and is reached through
the workspace the call or reconcile is for:

```go
ws := db.Workspace(call.Cluster)            // a verb, an endpoint, a tool
ws := db.Workspace(string(req.ClusterName)) // a reconciler
rows, err := ws.Query(ctx, `SELECT id, body FROM notes WHERE workspace = $1 AND notebook_uid = $2`, uid)
```

`$1` is always the workspace, filled in for you; your arguments are `$2` on.
A statement without `$1` is refused before it is sent. Below that, the SDK
gives every table with a `workspace` column a row-level security policy, so
a statement sees its workspace's rows only (Postgres does not apply it to a
superuser: the add-on logs that, and then the queries alone keep workspaces
apart). Never take a workspace from a request body, a query string or a
header: only from `call.Cluster` or `req.ClusterName`.

- `ws.Exec`, `ws.Query` (close the rows), `ws.QueryRow(...).Scan`: one
  transaction each. `ws.Tx(ctx, func(tx *database.Tx) error {...})` runs
  several in one; an error rolls it back.
- **Add a migration:** a new file `migrations/<next number>_<what>.sql`,
  such as `0002_add_notes_pinned.sql`. They run in number order, once each,
  in one transaction, under a lock (replicas and restarts are safe). **Never
  edit, rename or delete a migration that may have run** (the development
  add-on runs them on every restart): the add-on refuses to start when an
  applied one changed. Undo a mistake with a new migration. A migration
  that moves data sees every workspace's rows. No `CREATE INDEX
  CONCURRENTLY` (it cannot run in a transaction).
- **Rows go with their object.** Key rows by the owning object's uid, and
  have the reconciler hold a finalizer on it and delete its rows before it
  lets go (see `controllers/guestbook.go`). kcp deletes every object of a
  workspace that unbinds the add-on or is deleted, and waits for
  finalizers, so rows owned by an object never outlive it. Rows owned by no
  object are never cleaned up: do not make any.
- Errors of the database are the add-on's to log, not the caller's to
  read: answer 503 `DatabaseUnavailable` (see `databaseFailed` in
  `main.go`), and never put SQL or a URL in a message.
- **Tests:** `entries/entries_test.go` opens a fresh schema with
  `databasetest.Open(t, migrations.Files())`. They need
  `RAILGRID_TEST_POSTGRES_URL`: on a workstation `make postgres` then
  `make test-database`; CI has a Postgres service. In a project sandbox
  commands do not see the database, so these tests are skipped there.
- **Run it against a database yourself:** `make postgres` prints a
  `RAILGRID_ADDON_DATABASE_URL` to export before `make run`.

## Add a verb

A verb is an action on one object:
`POST /clusters/<workspace>/apis/<group>/<version>/<resource>/<name>/<verb>`
(GET works too, with its input in the query string, like `entries`).

1. **Verbs are served only on cluster-scoped kinds**
   (`+kubebuilder:resource:scope=Cluster`).
2. Add `addon.Verb{Resource: "<plural>", Name: "<verb>", Handle: fn}` to
   `Verbs` in `main.go`. See `sign` and `readEntries` in `main.go`.
3. In the handler: `addon.Input(r, &in)` decodes the body `{"input": ...}`;
   answer with `addon.Result(w, v)` or `addon.Fail(w, status, code, message)`.
   `call.Name` is the object, `call.Caller` who called, `call.Cluster` the
   workspace (for `db.Workspace`), and `call.Workspace` a client of the
   caller's workspace **acting as the add-on**. kcp has already checked that
   the caller may use the verb and read the object.

## Add an MCP tool

`Tools` in `main.go` (`addon.Tool`, see `tools.go`) are the add-on's MCP
endpoint in every workspace that binds it; the hub folds them into the
workspace's MCP endpoint as `<binding>__<tool>`. A tool runs as the add-on,
and kcp only checked that the caller may reach the endpoint: **ask kcp first**
whether the caller may do what the tool is about to do (`call.Allowed`, as
`may` in `tools.go` does: what the verb it stands for would need).

{{PART:uses}}

{{PART:pages}}

The assistant (`context.ts`): publish bounded passive context via
`ctx.publishViewState?.(...)` (see `views/GuestbookDetail.vue`) so the
floating Workspace Assistant overlay knows what the person is viewing — do
not add generic `"Ask the assistant"` buttons to headers or toolbars.
`canAskAssistant(ctx)` / `ctx.askAssistant?.(draft)` are reserved for
explicit, contextual domain actions. `subscribeAssistant(ctx, handler)` in
`App.vue` hears when the person opens one of your objects from the
assistant's reply: return `true` when the page shows it itself, `false` to
let the console navigate to its route. All are absent on an older console:
use optional chaining or these helpers.

Rows are not objects: there is no watch on them. A page reads them when it
opens and again after it changed them (see `loadEntries` in
`GuestbookDetail.vue`), and watches the owning object with
`useWatchRefresh` for the rest.

## Add a reconciler

Add `func(mcmanager.Manager) error` to `Controllers` in `main.go`; copy
`controllers/guestbook.go` (the database reaches it as an argument). The
manager engages every workspace that bound the add-on (multicluster-runtime):
take the workspace from `req.ClusterName` with `mgr.GetCluster`, never from
configuration. Reconcilers run on one replica at a time.

{{PART:rules}}
4. **Serve verbs, nothing else.** The SDK serves only the declared verbs; do
   not add HTTP routes, a REST API or a listener of your own. Lists, creates
   and updates of what users manage are the kinds themselves, through kcp;
   rows are read and written through verbs on the object they belong to.
5. **The database is not a second source of truth.** A row never decides
   what a kind's status says without the reconciler reading it; write rows
   before the status that says they exist, idempotently, so a reconcile run
   again writes the same.
6. Keep `make verify-generate vet test build` passing; CI runs the Go checks
   (`verify-generate`, `vet`, `go test ./...`, with Postgres) and portal
   checks (`portal-test`, `portal`) in parallel before building the image.

## Trying it in Railgrid

A project made from the "Add-on with a database" Template (`addon-database`)
has a **development add-on** (`<project>-dev`, "<project> (dev)" in the
catalog), served by the sandbox with `go run . run` and bound in the
project's workspace, and a **development database** of its own, which the
development add-on reaches as `RAILGRID_ADDON_DATABASE_URL`. Every synced Go,
CRD or migration change restarts it: it re-installs its API and applies new
migrations. Try the change there: create an object, call a verb, read its
rows back, use the MCP tools (`<binding>__<tool>`). A change that does not
compile, or a migration that fails, stops the add-on until it is fixed:
`apps__development_logs` shows why. Commands run through `apps__exec_development` do not see
the database: test SQL through the development add-on, not with `psql`.

The pages rebuild without a restart: the sandbox runs `vite build --watch`
on `portal/` and the add-on serves `portal/dist` from disk
(`RAILGRID_ADDON_UI_DIR`), so a synced page change is in the console within
seconds. `apps__exec_development` (`["make", "portal"]`) also runs the typecheck, which the
watcher skips. The console shows a development add-on's pages to its authors
only.

{{PART:ship}}

{{PART:environment}}
| `RAILGRID_ADDON_DATABASE_URL` | The add-on's Postgres, `postgres://user:password@host:5432/database`. Without it the add-on is not ready. |

The platform sets all of them in its sandbox and in production.
`RAILGRID_TEST_POSTGRES_URL` is only for the tests (see "The database").

{{PART:run}}
