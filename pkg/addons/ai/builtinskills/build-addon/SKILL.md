---
name: build-addon
description: Build a Railgrid add-on (its own kinds, verbs, MCP tools and pages, optionally a database and backend endpoints) on the add-on SDK, try it live in this workspace through its development add-on, then ship it as the organization's add-on.
tags: [addons, code]
---

An add-on is an API of the organization: kinds that workspaces bind, verbs on
them, MCP tools, reconcilers, and pages in the console (`portal/`, a Vite +
Vue micro-frontend embedded in the binary), all served by one Go binary built
on `github.com/railgrid/railgrid/pkg/addons/sdk/addon`. This project is one when
it was created from one of the add-on Templates: its source is a flavour of
the add-on scaffold, and its `AGENTS.md` (always loaded) has the exact
steps for that flavour. If the project has no `main.go` with an
`addon.Addon` value, it is not an add-on project: tell the person to create
a new project from an add-on Template instead of converting this one.

> **Tool names.** This guide writes project tools as `apps__*`, the name hosted Railgrid agents see. Through a workspace's own MCP endpoint (Claude Code, Codex, Cursor) the same tools are `agents__*`, for example `agents__create_project`. Use whichever prefix your tool list shows.

## Which Template

Each starts from a working add-on with pages in the console; choose by what
the add-on keeps and does. The last two columns are what each Template
declares in `spec.provides` (the words the project planner and the
New-project catalog use):

| Template | Starts from | Choose it when | persistence | compute |
|----------|-------------|----------------|-------------|---------|
| `addon` ("Add-on") | a kind, a reconciler, a verb, MCP tools | everything it keeps fits objects in the workspace (KRM): what users manage, with a status | WorkspaceObjects | AddonServer |
| `addon-database` ("Add-on with a database") | that, and a relational database (Postgres) of its own (`migrations/`, rows read and written through verbs on their object) | it also keeps rows: history, entries, collections too large or too queried to be objects | WorkspaceObjects, RelationalDatabase | AddonServer |
| `addon-backend` ("Add-on with a backend") | that, and a reconciler that derives rows from the kinds, and backend endpoints its pages and tools call | it answers questions across the workspace (search, reports, "who is on call") from data it derives | WorkspaceObjects, RelationalDatabase | AddonServer, AddonEndpoints, BackgroundReconciler |

All three declare userInterface ConsolePages.

What users manage is always a kind, in every flavour: objects in the
workspace (KRM), with kcp as their system of record, watched, authorized and
visible to the assistant. The relational database is only for what does not
fit an object. A project cannot switch Templates:
for another flavour, start a new project.

## 0. How to work

- **Work in two focused phases** instead of trying to inspect and convert the
  entire Go backend and Portal UI in one turn (reading both halves at once
  bloats context and triggers compaction loops). Ask only for what the person
  must decide (API group, what a kind means) before starting, then execute:
  - **Phase 1 — Go backend:** complete the full Go conversion without pausing
    between files—rename, API types, registration, `make generated`
    (`apis/*/zz_generated.deepcopy.go` and `crds/*.yaml`), migrations/endpoints
    (when applicable), reconciler, verbs, MCP tools, `main.go` (including a
    domain-appropriate 24×24 stroke-only SVG `Spec.Logo: addon.SVGLogo(...)`),
    and Go tests.
    Verify `make generated` prints only `=== END` and `go build ./...`,
    `go vet ./...`, and `go test ./...` pass through `apps__exec_development`.
    Report Phase 1 complete (or proceed directly to Phase 2 only if context is
    still compact; otherwise pause cleanly so Phase 2 starts in a fresh turn).
  - **Phase 2 — Portal UI:** read `ui-guide.md` (`apps__read_guide`
    `"build-addon/ui-guide.md"`) and only your own files under `portal/src/`
    (such as `portal/src/addon.ts`, `portal/src/api.ts`, `portal/src/routes.ts`,
    `portal/src/App.vue`, and `portal/src/views/`).
    Choose the right UI archetype from `ui-guide.md`: standard CRUD
    (`<Tabs>` + `<ResourcePage>`), chat-native (`<AgentThreadWorkspace>`), or
    non-chat full-bleed workbench (`<WorkbenchHeader>` + `provideWorkbenchChrome`,
    with `FullBleed: true` on `UI.Pages` / `UI.ResourceRoutes`). Rely on the
    floating Workspace Assistant overlay + `ctx.publishViewState(...)` by
    default — do not add generic `"Ask the assistant"` header buttons.
    Remember that `UI.Pages` only populates the left sidebar—for add-ons with
    2+ top-level sections, render `<Tabs>` (`@portal/portalkit/Tabs.vue`) in
    `App.vue` per `ui-guide.md`.
    Rename/build the console pages, verify `make portal` and `make portal-test`
    pass, check every item in `ui-guide.md`'s **UI & Visual Quality Review
    Checklist**, confirm no scaffold example names remain, and verify the
    development add-on serves both the API and pages (section 3).
- **Skip vendored portal directories:** do NOT list, search inside, or read
  `portal/src/portalkit`, `portal/src/agentkit`, `portal/src/addons`, or
  `portal/src/lib` (nor `portal/dist` or `portal/node_modules`) unless you are
  explicitly debugging an import or type error. `ui-guide.md` and `AGENTS.md`
  already document the vendored `@portal/portalkit/...` (including `Tabs.vue`)
  and `@portal/agentkit/...` primitives to import, so you do not need to crawl
  those directories.
- **Done means:** none of the example's names left (AGENTS.md, contract 2,
  lists them: `Greeting`, `Guestbook` or `Rota`, and the rest) outside
  `AGENTS.md` and the vendored `portal/src/portalkit`, `portal/src/agentkit`,
  `portal/src/addons`, `portal/src/lib` (search for them, fix every hit, pages
  included), `make generated` prints only `=== END`, `make portal` and
  `make portal-test` pass (when the project has `portal/`), every item in
  `ui-guide.md`'s **UI & Visual Quality Review Checklist** passes, and
  `go build ./...`, `go vet ./...`, `go test ./...` pass
  through `apps__exec_development` (`go test` checks the add-on would install: same
  API group in `groupversion_info.go` and `doc.go`, verbs on the CRD's
  plural, set with `+kubebuilder:resource:path=<plural>`). Then confirm the
  development add-on serves it (section 3).
- **A rejected file edit changed nothing.** Read the file again and redo it
  (`apps__write_file` for larger changes); never report an edit that failed as
  done.
- **Generated files:** never write, edit or delete
  `apis/*/zz_generated.deepcopy.go` or `crds/*.yaml` from your own knowledge.
  Run `apps__exec_development` (`project`, `argv: ["make", "generated"]`) and write exactly what it prints
  (AGENTS.md, "Generate"). If make answers "No rule to make target
  'generated'" (a project from an earlier scaffold), first add it: read this
  skill's resource `generated.mk`, create it unchanged as `generated.mk` in
  the project root, and add the line `include generated.mk` to the
  `Makefile` after the `generate` target. Never run a command that writes project files in
  the sandbox (`make generate`, `go mod tidy`, `gofmt -w`): the sandbox then
  refuses every further command.
- **Slow first build:** the first `go build` or `make generated` downloads
  and compiles the SDK's dependencies; give `apps__exec_development` a
  `timeoutSeconds` of up to 600 (each call waits up to ~90s; if `state` is
  `"running"`, re-call with `idempotencyKey: <requestID>` to keep waiting).
- **Sandbox not ready:** if `apps__exec_development` says the runtime is not ready or
  not synced, say so once, wait, and retry. Do not improvise around it.

- **Pages:** every request through `ctx.fetch` (`portal/src/api.ts`), only
  the console's components (`@portal/portalkit/...`, `@portal/agentkit/...` when
  wrapping `agents`, and `k-*` classes), never edit (and skip reading unless
  debugging an import error) the vendored directories
  (`portal/src/portalkit`, `portal/src/agentkit`, `portal/src/addons`,
  `portal/src/lib`), never write `portal/dist` or `portal/node_modules` (build
  output; the sandbox's watcher rebuilds the pages on every sync). Before
  writing custom CSS, dashboard cards, or conversational views, read this
  skill's `ui-guide.md` (`apps__read_guide` `"build-addon/ui-guide.md"`) for the
  exact `--color-*` tokens (Light theme is default), `k-*` recipes,
  `@portal/agentkit/agentClient` usage, and the mandatory **UI & Visual Quality
  Review Checklist**. For 2+ top-level sections, render `<Tabs>`
  (`@portal/portalkit/Tabs.vue`) in `App.vue` (`UI.Pages` only populates the
  sidebar). AGENTS.md, "Pages", has the rules and how to add a
  page; its "Turn ... into your kind" renames them.

## 1. Design before code

Agree with the person, in a few lines, on:

- the API group (a DNS name they own, never `*.railgrid.ai`), the add-on name,
  and its icon (`Spec.Logo` via `addon.SVGLogo`);
- each kind: what its `spec` asks for, what its `status` reports;
- each verb: the one action it takes on one object;
- each MCP tool: what an assistant in a bound workspace asks it;
- with a database: each table, and the object each row belongs to;
- with a backend: each endpoint, the question about the workspace it answers;
- the UI archetype (Standard CRUD vs. Chat-Native vs. Full-Bleed Workbench
  with `<WorkbenchHeader>` and `FullBleed: true` on `UI.Pages` /
  `UI.ResourceRoutes`), the top-level sections (`UI.Pages` + `<Tabs>` in
  `App.vue`), and pages: a list and a detail page per kind (as the example's
  pages do), which verbs get a button, and what `ctx.publishViewState(...)`
  reports to the floating Workspace Assistant (avoid generic `"Ask the
  assistant"` header buttons).

Keep it minimal: one kind is usually enough to start. Then build Phase 1
(Go backend) followed by Phase 2 (Portal UI) as laid out in section 0.

## 2. Rules that are not negotiable

1. **Verbs only on cluster-scoped kinds** (`+kubebuilder:resource:scope=Cluster`).
2. **Reconcilers, not loops.** No tickers, sleeps, goroutines or in-memory
   queues over objects. React to watches; `RequeueAfter` only to pace an
   external system that cannot be watched, or to back off a failure.
3. **State in `status`.** Progress, external IDs, last error,
   observed state of referenced objects from other add-ons,
   `observedGeneration`, and a `Ready` condition. Never snapshot observed
   foreign state into `spec` on write, and keep nothing durable in memory or files.
4. **The add-on acts as itself.** It never holds a caller's credential. It
   reaches its own kinds in bound workspaces and what it declares in `Claims`
   or `Uses`, nothing more. Ask for the least that works.
5. **Authorize the caller before acting.** kcp checked that a verb's caller
   may call it, but an MCP tool only that the caller may reach the endpoint:
   call `call.Allowed(...)` for what the tool is about to do, and refuse
   otherwise.
6. **Caller identity & workspace directory.** Read verified caller metadata via
   `call.CallerIdentity()`. On kcp-forwarded OIDC calls, custom `railgrid.ai/*`
   extras (`UserID`, `DisplayName`, `WorkspaceRole`) may be empty — call
   `call.ResolveCaller(ctx)` to fill them transparently from the SDK's
   server-scoped cached workspace directory (ServiceAccounts and complete extras
   return immediately with zero lookups). For member lists or batch enrichment
   (comments, feeds), use `call.Directory()` (`List`, `IndexByRBACIdentity`,
   `IndexByUserID`), which reuses one shared cache and HTTP client per server.
7. **No routes, no manifests.** The SDK serves only the declared verbs,
   endpoints, tools and pages, all through kcp; the binary installs the API
   from `crds/`.
8. **Rows belong to a workspace and to an object** (database flavours).
   Every table has a `workspace` column; every statement goes through
   `db.Workspace(call.Cluster)` (or `req.ClusterName`) with `$1` the
   workspace. Rows are keyed by their object's uid and deleted by its
   reconciler before its finalizer goes.
9. **Never edit a migration production applied.** Until the first
   promotion, write the schema freely: replace the scaffold's `0001` with
   your own, edit or renumber files. The development database is
   disposable: when the migrations diverge from what it applied, the add-on
   drops its schema and applies them again from the first (its rows are
   lost, and its log says so). Once a migration reached production, a schema
   change is a new file in `migrations/` with the next number: production
   refuses to start when an applied one changed.
9. **No float fields in CRD schemas.** `controller-gen` rejects `float64` /
   `float32` by default; use scaled integers (e.g. `int64`) or
   `resource.Quantity`, or pass `crd:allowDangerousTypes=true` to
   `controller-gen crd` in the `Makefile` if a float is required.

## 2a. Building on another add-on

"Track my edges' CPU and memory", "open a pull request when ...": an add-on
that reads another add-on's kinds or calls its verbs declares it in `Uses` in
`main.go` (AGENTS.md, "Using another add-on"), one `addon.Use` per add-on:
its name (`edges`, or an organization's `addon-...`), its API group, and each
kind or `<plural>/<verb>` with the Kubernetes verbs used (`get` for a GET,
`create` for a POST). That is the requirement and the claims at once; init
refuses a claim on a group nothing required serves, and says what to add.

- A workspace binds the add-on only next to what it uses. Binding it there is
  what lets its server read those kinds and call those verbs there, as
  itself; a claim added later applies on the next init, with no re-bind.
- Its kinds: a reconciler's `cl.GetClient()` (unstructured) or
  `dynamic.NewForConfig(cl.GetConfig())`; a verb's `call.Workspace`. Its
  verbs: `verbcall.Call`, `verbcall.CallWithOptions` (`WithTimeout`,
  `WithMaxResponseBytes`, `WithHeader`), or `verbcall.Do` with
  `cl.GetConfig()` or `call.Config`.
- **Watching kinds from an optional `Use`:** Include `"watch"` alongside
  `"get"` and `"list"` in `Uses`. Because `init` prunes claims for absent
  `Optional: true` add-ons, inspect your published `APIExport`'s
  `spec.permissionClaims` (`apis.kcp.io/v1alpha2`, `apiexports`, via
  `mgr.GetLocalManager().GetConfig()`) at controller setup and conditionally
  register `mcbuilder.Watches(&unstructured.Unstructured{GVK: ...}, mapFn)`
  only for present groups. Write observed foreign fields into `status`, never
  back into `spec`; ignore `NotFound`/`NoMatch`/`Forbidden` in workspaces
  without the optional add-on.
- Edges: `pkg/addons/sdk/edges`. `Uses: []addon.Use{edges.UseKubernetesClusters()}`;
  list `edges.KubernetesClusters`, then `edges.KubernetesConfig(cfg, name)`
  is a `rest.Config` of that cluster's Kubernetes API through the edges
  add-on's `k8s` verb: node capacity and allocatable from `Nodes().List`,
  usage from `metrics.k8s.io` when the cluster serves it (404 is "no
  metrics-server"). An edge cluster cannot be watched from here: reconcile a
  kind of yours with `RequeueAfter` (a minute), keep the latest sample in its
  `status`, store the history in the database flavour's table, and record a
  502 (no agent connected) in a condition.
- Typed cross-add-on SDKs (zero coupling to the serving add-on, matching
  `sdk/edges`; combine multiple capabilities for the same API group into one
  `addon.Use`):
  - Infrastructure (`pkg/addons/sdk/infrastructure`): `UseTemplatesRead()`,
    `UseInstancesExec()` (least-privilege exec-only via `allowUnsynced: true`),
    `UseSandboxInstances()`; `Client` (`CreateInstance` with tighten-only
    `InstanceLifecycle`, `WaitReady`, `Sync`, `ExecRun` with ephemeral `Stdin`,
    `WorkspaceList` / `WorkspaceRead` / `WorkspaceMutate`, `RuntimeStatus`).
  - Code (`pkg/addons/sdk/code`): `UseRepositoriesRead()`, `UseCloneTokens()`,
    `UsePullRequests()`, `UseReviews()`, `UseSnapshotPublish()`; `Client`
    (`ResolveTarget`, `MintCloneToken`, `BranchHead`, `GetRemotePullRequest`,
    `FindPullRequest`, `CreatePullRequest`, `StageSnapshot`, `PublishSnapshot`,
    `SubmitReview`, `UpsertComment`, `MarkPullRequestReady`).
  - Agents (`pkg/addons/sdk/agents`): `UseAgentsRead()`, `UseAgentsRun()`,
    `UseRunTraces()`, `UseWebhookDeliveries()`; `Client` (`StartRun`,
    `CancelRun`, `GetTrace`, `ListWebhookDeliveries`).
- Repo sandboxes (`pkg/addons/sdk/sandbox`): `Uses()` (least-privilege
  `UseInstancesExec` + `UseCloneTokens`) / `UseFull()` (adds
  `UseSandboxInstances` + `repositories/pull-request` for `CheckoutPR`);
  `Ensure` (`universal-coding-sandbox` with controller-managed idle TTL, no
  dummy `/sync` stub), `Exec` (ephemeral `Stdin`), `CheckoutRef` /
  `CheckoutPR` (zero on-disk git tokens), `CleanupCheckout`, `ExportBundle` /
  `ExportBundleWithOptions` (canonical snapshot bundles for `StageSnapshot`).

## 2b. Skills your add-on ships

When using the add-on well takes know-how (how to lay out a deck, which
verb comes first), ship it as a skill, not as tool descriptions:

- A directory per skill with a `SKILL.md`: YAML frontmatter with `name`,
  `description` (one line, what an agent decides by) and `tags` (a list:
  what the skill is about, such as `slides`, `design`, `writing`, `data`),
  then the instructions. Longer material goes in files beside it
  (`reference/*.md`) that the `SKILL.md` points to. A skill adapted from
  someone else's work says so in the frontmatter, not in the instructions:
  `license` and, under `metadata`, `author`, `source` and `changes`. The
  console shows that as the skill's credit.
- Embed the directory (`//go:embed skills`) and pass it as `Skills` in
  `main.go`. Every workspace that binds the add-on then has the skills in
  its catalog, where any agent finds them with `skills_search` and reads
  them with `skills_read`.
- A page says what it is about so the right skills are offered without a
  search: put `skillTags` (up to 8 tags) in the view state it publishes,
  `ctx.publishViewState?.({ mode: 'editor', skillTags: ['slides', 'design'] })`.
  Add `skillTags` only when `ctx.viewStateSkillTags` is true: a console
  before it drops a whole view state that carries them.
  Tag by subject, never by tool name: a skill tagged `writing` serves every
  page that writes.

## 2c. Who in a workspace may use it

By default every member of a workspace that binds the add-on holds every verb
on every kind, verb and endpoint of it; that is right for most add-ons. An
add-on whose objects belong to people (a document only its owner and those
they share it with may open) narrows that in `main.go`:

```go
MemberAccess: &addon.MemberAccess{Rules: []addon.MemberRule{
	{Resources: []string{"documents"}, Verbs: []string{"create"}},
	{Resources: []string{"search"}, Verbs: []string{"get"}},
}},
```

- Members then hold only these rules (in the add-on's own group: a kind's
  plural, a `<plural>/<verb>`, an endpoint; lower-case Kubernetes verbs, no
  `*`) and the add-on's `mcp` and `ui`. The workspace's admins keep
  everything. A workspace Token holds all a member does. An agent given
  workspace access holds these rules at most, and is not a member: grant it
  more per object, like a person. `init` refuses a resource the add-on does
  not export.
- `ResourceNames` narrows a rule to named objects. With it, `create` is only
  for a `<plural>/<verb>`: creating an object names none, so `init` refuses it.
- The add-on grants the rest per object itself: ClusterRoles and
  ClusterRoleBindings it writes through a claim on
  `rbac.authorization.k8s.io` `clusterroles` and `clusterrolebindings`, kept
  by a reconciler.
- For what every member gets, write a ClusterRole labelled
  `install.WorkspaceMembersAggregationLabel`:
  `install.WorkspaceMembersAggregationValue`
  (`rbac.railgrid.ai/aggregate-to-workspace-members: "true"`) and no binding:
  kcp aggregates it into `railgrid:workspace-members`, which every member and
  their Tokens hold, and agents do not.
- To ask whether a caller is a member of the workspace, `call.Allowed` the
  marker: verb `install.WorkspaceMemberVerb` (`use`) on
  `install.WorkspaceMemberResource` (`workspacemembers`) in
  `install.WorkspaceMemberGroup` (`extensions.railgrid.ai`). It says no for an
  agent.
- Members can still write RBAC in their workspace: they cannot grant what
  they do not hold, but can re-share what they hold, label a role of theirs
  into the members' aggregation, or delete your projected RBAC until your
  reconciler puts it back. Treat a member's grant as theirs to pass on.

## 3. Try it live: the development add-on

The project has two add-ons, and they are separate:

- **development** (`<project>-dev`, "<project> (dev)" in the catalog): served
  by the sandbox (`go run . run`), bound in THIS workspace. Railgrid asked
  for it when the project was created. Every synced Go, CRD or migration
  change restarts it and it re-installs its API (and applies new
  migrations), so a minute or two after your change the new kinds, verbs,
  endpoints and tools are served here. A database flavour's development
  add-on has a development database of its own; commands run through
  `apps__exec_development` do not see it, so its tests are skipped there: try the
  change through the add-on.
- **production**: served by the image the project's workflow builds, for the
  organization's other workspaces (section 4).

The workspace's `AddonRequest` objects track both (`<project>-dev` and
`<project>-prod`), and `apps__get_project` shows the project's `developmentAddon`
status. If it reports a `problem` (none asked for, or refused — for example when
a request was authored before a workspace admin signed in), have a workspace
admin click **Request / Retry development add-on** on the project's **Add-on**
card (`POST /apis/apps.ai.railgrid.ai/v1alpha1/projects/<name>/request-development-addon`).
Once the hub marks the request Ready, it hands the kubeconfig to the sandbox,
which then serves the add-on and binds it here.

Check a change: create one object of the kind in this workspace and read
its `status`, call a verb or an endpoint, or use the MCP tools
`<binding>__<tool>`. If nothing happens, read the runtime logs
(`apps__development_logs`): a compile error or an install error is there. The
pages are under the development add-on in the console's navigation, for the
project's authors: a page change is there seconds after its sync (no restart);
a page that does not build is in the runtime logs, and `make portal` shows its
type errors.

## 4. Ship it: promote, like any project

Shipping an add-on is promoting the project, in its Publishing tab, exactly
as for any Railgrid project. You do not promote and there is no tool that
runs an image: tell the person what to do and what will happen.

1. Commit. The scaffold's workflow builds the image
   `ghcr.io/<owner>/<repo>/addon:sha-<commit>`; the Publishing tab offers the
   commit once that build succeeded, pinned by its digest.
2. A workspace admin deploys it (the tab refuses anyone else, and says so):
   only an admin may ask for an add-on, and its server runs with their
   authority. The first promotion asks the hub, as them, for the production
   add-on `<project>-prod`, shown in the catalog under the project's name; a
   database flavour's production database is made then, with the size the
   deployment configuration chose (`database.size`, fixed after the first
   deployment). Railgrid runs the image as the Instance `<project>-prod`
   once the hub has written the add-on server's kubeconfig; the tab shows
   each step and what it waits for. The server applies its migrations,
   installs the API and publishes the add-on to the organization's
   workspaces when it starts.
3. Every later promotion of a new commit rolls the same Instance to that
   commit's digest; the data stays. Promoting an OLDER release than the one
   in production is a rollback: the older server re-installs its older API
   (fields only the newer one has are no longer served) and serves on over
   a database whose newer migrations it does not know. There is no
   down-migration; the promotion is refused until the person accepts that.
4. Pages: the add-on's authors see a new build of its pages at once. Members
   of each workspace that binds it see the new build only once an admin of
   that workspace has approved it on the add-on's page there. Nobody
   approves for another workspace.
5. Binding: this workspace keeps the development add-on bound; other
   workspaces bind the production one from their **Add-ons** page. Both serve
   the same API group, so a workspace binds only one: to switch this
   workspace to the production add-on, an admin first unbinds `<project>-dev`
   on its `AddonRequest` (`spec.bind: false`) or from the **Add-ons** catalog
   and then binds `<project>-prod`.

Deleting an AddonRequest unbinds its add-on here and removes it; it waits
while another workspace still binds it. Deleting the project deletes its
development add-on and its production Instance (so the production add-on's
server stops), never the production add-on itself: delete its AddonRequest
for that.
