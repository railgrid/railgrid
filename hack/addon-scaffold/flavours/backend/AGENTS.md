# Rules for coding agents working in this repository

This repository is a **railgrid add-on with a backend, a controller and a
database**: an API of its own (Kubernetes-style kinds) that workspaces of a
railgrid organization bind, served by this one Go binary; a reconciler that
derives rows of its Postgres from the kinds; and backend endpoints that its
pages, its MCP tools and anyone kcp lets use them ask questions no single
object answers. It was generated from the oncall add-on of
`github.com/railgrid/railgrid` ({{RAILGRID_VERSION}}, the scaffold's
`backend` flavour) and is built on its SDK:
`github.com/railgrid/railgrid/pkg/addons/sdk/addon` and `.../sdk/database`.
Your job is usually to turn the example (the kind `Rota`, the shifts its
reconciler plans into the database, the `shifts` and `on-call` endpoints)
into the add-on the user wants, its pages in the console (`portal/`)
included.

## Working contract

1. **Finish the whole job in one turn.** Do not stop to ask "shall I
   continue?" or "do you want me to...?" between steps. Ask only when the
   user must decide something you cannot (the API group they own, what a kind
   means). Report once, at the end: what changed, the result of the checks.
2. **A rename is done when nothing of the old name is left and it builds.**
   After a rename, search for every old name (`grep` for `oncall`, `Rota`,
   `rota`, `shift`, `on-call`, the old group) and fix each hit, then run
   the checks below. Never report a rename as done before that.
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
   fails when the Go API group, the CRDs' group, the verbs' resources, the
   endpoints and the plurals in `UI.ResourceRoutes` disagree, or a migration
   is misnamed, which `go build` does not see and which stops the running
   add-on. The tests of the database's statements run only where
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
| `main.go` | The add-on as one `addon.Addon` value: name, API group and version, embedded CRDs, endpoints, MCP tools, reconcilers, the database (`Dependencies`), pages, catalog text. `addon.Main` turns it into the binary. |
| `apis/v1alpha1/` | The API: `doc.go` (`+groupName=`), `groupversion_info.go` (`GroupName`, `Version`, `addKnownTypes`), one `types_<kind>.go` per kind; `zz_generated.deepcopy.go` is generated. |
| `crds/*.yaml` | Generated, one per kind, embedded into the binary. |
| `migrations/NNNN_<name>.sql` | The database's schema, embedded and applied in order when the add-on starts. |
| `shifts/` | The domain: how a Rota's shifts are planned, and every SQL statement the add-on makes, with their tests. |
| `controllers/rota.go` | The reconciler: plans a Rota's shifts into the database when its spec changes, writes its status, deletes its rows with it. |
| `backend.go` | The backend endpoints: `shifts` and `on-call`. |
| `tools.go` | The MCP tools, which ask what the endpoints answer. |
| `portal/src/addon.ts` | The pages' view of the API: `GROUP`, `VERSION`, the resource refs of the kinds and of the endpoints, the TypeScript types, `BUILD_NAME`, `elementTag`. |
| `portal/src/api.ts` | Every request the pages make (the kinds through the kube client, the endpoints with `endpoint`), through `ctx.fetch`. |
| `portal/src/routes.ts`, `App.vue`, `views/*.vue` | Which page a path is, and the pages. |
| `portal/src/main.ts`, `element.ts`, `context.ts` | The custom element and the console's context. Rarely changed. |
| `portal/src/portalkit/`, `portal/src/addons/`, `portal/src/lib/` | **Vendored** from railgrid's console. Never edit (see "Pages"). |
| `portal/dist/` | Build output, embedded into the binary. Only `.gitkeep` is source. |

Never write kcp `APIResourceSchema`s, `APIExport`s or other manifests: the
binary installs the API from `crds/` every time it starts, with the
endpoints and the pages' `ui` resource.

## What goes where

- **A kind** (kcp is its system of record) for the desired state and the
  status of whatever users manage: watched, authorized by RBAC, listed in
  the console and visible to the assistant. A rota is a kind.
- **The database** for what does not fit an object: history and events,
  collections too large or too queried to be objects, data derived from
  objects. The shifts are rows, derived from each Rota by its reconciler.
- **An endpoint** for a question about the workspace that no single object
  answers ("who is on call now, on every rota"). An action on one object is
  a verb on it, not an endpoint.
- Never desired state in the database alone, never a copy of a kind's spec
  in a table read instead of the object, never state in process memory.

{{PART:generate}}

## Turn Rota into your kind (in this order)

Example: kind `Budget` (plural `budgets`) whose rows are `expenses`, an
endpoint `spending`, in group `budgets.example.com`, add-on name `budgets`.
Use the user's names.

1. **API group.** `GroupName` in `apis/v1alpha1/groupversion_info.go` and
   `+groupName=` in `apis/v1alpha1/doc.go`: the same value. Never ship
   `oncall.railgrid.ai`, and never any `*.railgrid.ai` group.
2. **Types.** Move `types_rota.go` to `types_budget.go` (`move_file`),
   rename `Rota`, `RotaList`, `RotaSpec`, `RotaMember`, `RotaStatus`, write
   the fields. Keep `object:root`, `subresource:status`,
   `ObservedGeneration`, `Conditions`, and name the plural yourself:
   `+kubebuilder:resource:path=budgets,scope=Cluster`. Register the kind and
   its list in `addKnownTypes`.
3. **Generate.** The old CRD is a `=== DELETE`, the new one a `=== FILE`.
4. **Schema.** Not yet run anywhere that matters: rewrite
   `migrations/0001_create_shifts.sql` as `0001_create_expenses.sql` (once
   it ran in production, add a migration instead). Keep `workspace` first
   in the primary key and the indexes, and the owning object's uid column.
5. **Domain.** Move `shifts/` to `expenses/` (package `expenses`): what the
   reconciler derives (`Plan`), one Go function per statement, every one
   through a `database.Workspace`, and the tests.
6. **Reconciler.** `controllers/rota.go` to `controllers/budget.go`: rename,
   keep its shape (finalizer, rows written before the status that says so,
   `Ready` condition, nothing on a clock) and its `Finalizer` renamed.
7. **Endpoints.** `backend.go`: rename `shifts` and `on-call`, their
   handlers, `mayReadRotas`. Then `tools.go`.
8. **main.go.** `Name`, `Spec.Description`, `Spec.Logo` (`addon.SVGLogo(...)`), the resource variable,
   `Endpoints`, `Controllers`, `UI.Pages`, `UI.ResourceRoutes`, the package
   comment, the import alias `oncallv1alpha1`.
9. **Pages** (see "Pages"): `addon.ts` (`GROUP`, `VERSION`, `rotas`,
   `shiftsEndpoint`, `onCallEndpoint`, the types, `BUILD_NAME`), `api.ts`
   (`oncallAPI`), `routes.ts`, `<Tabs>` in `App.vue`, the views, `package.json`'s
   `name`, and `package-lock.json`'s `name` (both top-level and
   `packages[""].name`).
10. **Search** for `oncall`, `Rota`, `rota`, `shift`, `on-call`,
    `quickstart`: no hit may remain outside `AGENTS.md` and the vendored
    `portal/src/portalkit`, `portal/src/addons`, `portal/src/lib`.
11. **Checks** (contract 4). Then report.

{{PART:add-kind}}

## Add a backend endpoint

An endpoint is a resource of the add-on's API that belongs to the workspace,
not to an object. kcp forwards it to the add-on, after authenticating the
caller and checking RBAC on it (members of a workspace that bound the
add-on may use all of them); nothing else reaches the add-on:

| Request | `call.Name` | `call.KubeVerb` |
|---------|-------------|-----------------|
| `GET .../<group>/<version>/<endpoint>?<query>` | empty | `list` |
| `GET .../<endpoint>/<id>` | `<id>` | `get` |
| `POST .../<endpoint>` | empty | `create` |
| `PUT`, `PATCH`, `DELETE .../<endpoint>/<id>` | `<id>` | `update`, `patch`, `delete` |

Nothing below `<id>` (`.../<endpoint>/<id>/more`) and no watch reaches it.

1. Add `addon.Endpoint{Name: "<endpoint>", Handle: fn}` to `Endpoints` in
   `main.go` (see `backend.go`). The name is a DNS label, no kind's plural,
   neither `mcp` nor `ui`.
2. In the handler: read a GET's input from `r.URL.Query()`, a body with
   `addon.Input(r, &in)` (`{"input": ...}`); answer with `addon.Result` or
   `addon.Fail`, as verbs do. Refuse methods you do not serve (`onlyGET`).
3. The handler acts as the add-on: kcp checked only that the caller may use
   the endpoint. **Ask kcp** about anything more it reads or does for them
   (`call.Allowed`, as `mayReadRotas` does), and read rows only through
   `db.Workspace(call.Cluster)`.
4. Call it from a page through `ctx.fetch`, never the global `fetch`:
   `kubeResourcePath(ctx.cluster, ref, { name })` plus the query, and read
   the answer with `endpointResult` (see `endpoint` in `api.ts`). Add a
   test of the path to `api.test.ts`.
5. An MCP tool that asks the same question calls the same Go functions
   (see `tools.go`).

## The database

The add-on's database is Postgres, at `RAILGRID_ADDON_DATABASE_URL`. `main`
makes it with `database.New(database.Options{Migrations: migrations.Files()})`
and hands it to `definition`, which lists it in `Dependencies`: the add-on
starts it when it serves, applies the migrations, and is not ready, saying
why, until it has (also when the variable is unset). Statements made before
that fail with `database.ErrNotReady`.

**Every row belongs to a workspace.** One add-on serves every workspace that
bound it from one database. Every table has a `workspace text NOT NULL`
column, first in its primary key and indexes, and is reached through the
workspace the call or reconcile is for:

```go
ws := db.Workspace(call.Cluster)            // an endpoint, a verb, a tool
ws := db.Workspace(string(req.ClusterName)) // a reconciler
rows, err := ws.Query(ctx, `SELECT person FROM shifts WHERE workspace = $1 AND rota = $2`, rota)
```

`$1` is always the workspace, filled in for you; your arguments are `$2` on.
A statement without `$1` is refused before it is sent. Below that, every
table with a `workspace` column gets a row-level security policy, so a
statement sees its workspace's rows only (not for a superuser: the add-on
logs that). Never take a workspace from a request body, a query string or
a header.

- `ws.Exec`, `ws.Query` (close the rows), `ws.QueryRow(...).Scan`: one
  transaction each; `ws.Tx(ctx, func(tx *database.Tx) error {...})` runs
  several in one (see `shifts.Replace`).
- **Add a migration:** `migrations/<next number>_<what>.sql`. They run in
  number order, once each, in one transaction, under a lock. **Never edit,
  rename or delete a migration that may have run** (the development add-on
  runs them on every restart): the add-on refuses to start when an applied
  one changed. No `CREATE INDEX CONCURRENTLY`.
- **Rows go with their object.** Key rows by the owning object's uid; the
  reconciler holds a finalizer and deletes the rows before it lets go. kcp
  deletes every object of a workspace that unbinds the add-on or is
  deleted, and waits for finalizers. Rows owned by no object are never
  cleaned up: do not make any.
- **Derived rows:** the reconciler writes them in one transaction, then the
  status (`observedGeneration`, `Ready`); a reconcile run again writes the
  same. A page reads them again when the status says a new plan is in.
- Database errors are logged, and answered with 503 `DatabaseUnavailable`
  (`databaseFailed`): never SQL or a URL in a message.
- **Tests:** `shifts/shifts_test.go` opens a fresh schema with
  `databasetest.Open(t, migrations.Files())`; they need
  `RAILGRID_TEST_POSTGRES_URL` (`make postgres` then `make test-database`;
  CI has a Postgres). A project sandbox's commands do not see the
  database: there they are skipped.

## Add an MCP tool

`Tools` in `main.go` (`addon.Tool`, see `tools.go`) are the add-on's MCP
endpoint in every workspace that binds it; the hub folds them into the
workspace's as `<binding>__<tool>`. A tool runs as the add-on, and kcp only
checked that the caller may reach the MCP endpoint: **ask kcp first**
(`call.Allowed`, as `mayReadRotas` does).

{{PART:uses}}

{{PART:pages}}

The assistant (`context.ts`): publish bounded passive context via
`ctx.publishViewState?.(...)` (see `views/OnCall.vue` and
`views/RotaDetail.vue`) so the floating Workspace Assistant overlay knows
what the person is viewing — do not add generic `"Ask the assistant"`
buttons to headers or toolbars. `canAskAssistant(ctx)` /
`ctx.askAssistant?.(draft)` are reserved for explicit, contextual domain
actions. `subscribeAssistant(ctx, handler)` in `App.vue` hears when the
person opens one of your objects from the assistant's reply. All are absent
on an older console: use optional chaining or these helpers.

An endpoint's answer is not an object: there is no watch on it. A page asks
when it opens and again when the objects it derives from change (see
`useWatchRefresh` in `views/OnCall.vue`).

## Add a reconciler

Add `func(mcmanager.Manager) error` to `Controllers` in `main.go`; copy
`controllers/rota.go`. The manager engages every workspace that bound the
add-on (multicluster-runtime): take the workspace from `req.ClusterName`,
never from configuration. Reconcilers run on one replica at a time.

{{PART:rules}}
4. **Serve verbs and endpoints, nothing else.** The SDK serves only the
   declared verbs, endpoints, tools and pages, through kcp; do not add HTTP
   routes or a listener of your own. Lists, creates and updates of what
   users manage are the kinds themselves, through kcp.
5. **The database is not a second source of truth.** Derived rows follow
   their object; an endpoint answers from them, never decides what an
   object's status says.
6. Keep `make verify-generate vet test build` passing; CI runs the Go checks
   (`verify-generate`, `vet`, `go test ./...`, with Postgres) and portal
   checks (`portal-test`, `portal`) in parallel before building the image.

## Trying it in Railgrid

A project made from the "Add-on with a backend" Template (`addon-backend`)
has a **development add-on** (`<project>-dev`), served by the sandbox with
`go run . run` and bound in the project's workspace, and a **development
database** of its own, which the add-on reaches as
`RAILGRID_ADDON_DATABASE_URL`. Every synced Go, CRD or migration change
restarts it: it re-installs its API and applies new migrations. Try it
there: create an object, read its status, call the endpoints
(`/clusters/<workspace>/apis/<group>/<version>/<endpoint>`) and the MCP
tools. A change that does not compile, or a migration that fails, stops the
add-on: `apps__development_logs` shows why. Commands run through `apps__exec_development`
do not see the database.

The pages rebuild without a restart (`vite build --watch`, served from
`portal/dist` by `RAILGRID_ADDON_UI_DIR`): a synced page change is in the
console within seconds. `apps__exec_development` (`["make", "portal"]`) also runs the
typecheck. The console shows a development add-on's pages to its authors
only.

{{PART:ship}}

{{PART:environment}}
| `RAILGRID_ADDON_DATABASE_URL` | The add-on's Postgres, `postgres://user:password@host:5432/database`. Without it the add-on is not ready. |

The platform sets all of them in its sandbox and in production.
`RAILGRID_TEST_POSTGRES_URL` is only for the tests (see "The database").

{{PART:run}}
