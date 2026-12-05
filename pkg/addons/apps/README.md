# Apps add-on (App Studio)

Build applications with an AI assistant. A **Project** is one application: the
infrastructure Template its development sandbox runs, the code Repository its
source is in, the environments it runs in (each a set of bindings to objects
of other add-ons), and a ServiceAccount of its own. A **Session** is one
conversation with the project's assistant, private to the person who started
it. The **Studio** is the workspace's shared services (web search, a headless
browser for previews) and the model an assistant uses by default.

It is an ordinary add-on: it lives in an add-on workspace, publishes one
APIExport there (`apps.providers.railgrid.ai`, group `apps.ai.railgrid.ai`),
and reaches the workspaces that bind it only through kcp. It **requires** three
other add-ons and uses them through their APIs, as itself:

| Add-on | What apps uses |
|--------|----------------|
| `infrastructure` | `templates` (read), `instances` (created, converged, deleted), the verbs on them (`log`, `sync`, `restart`, `proxy`, `env`, `process`, `exec`, `workspace`, `image-pull-credential`, `runtime-status`) |
| `code` | `repositories` (created, released), `repositorycommits`, `packages`, `connections` (read), `repositorybuildstatuses` (a request: created, read back, deleted), the verbs `repositories/{commit,stage-commit-bundle,checkout}` and `connections/mint-registry-token` |
| `ai` | `models` (read), and `skills`: read for a project's catalog, created, updated and deleted for a caller kcp allows to |

## Layout

| Path | What |
|------|------|
| `main.go`, `init.go`, `serve.go`, `assets.go` | the binary: `init` installs the add-on, `serve` runs it |
| `apis/v1alpha1/` | the API: `Project`, `Session`, `Studio`, and `EndpointSlice` |
| `portal/` | the micro-frontend (App Studio's pages), one `main.js` defining `<railgrid-addon-apps>`, embedded (`assets.go`) and served as the export's `ui` resource; `make build-apps-portal` builds it |
| `assets/` | what `init` installs, embedded in the binary: the APIExport and the `Addon` (hand-written), the APIResourceSchemas and the `EndpointSlice` CRD (generated) |
| `controllers/` | the reconcilers under one lease: `project/` (Instances, Repository, pull credentials, teardown), `studio/` (shared services, default model), and every Project's workload identity (`sdk/workloadidentity`) |
| `virtual-workspaces/apps/` | the server's one virtual workspace: every part's verb table, merged, and dispatch |
| `virtual-workspaces/apps/verbs/` | what every verb is served through: the table, the workspace a verb acts in as the add-on, and the wire |
| `virtual-workspaces/apps/development/` | the development sandbox and preview: `sync-development`, `restart-development`, `development-logs`, `development-status`, `authorize-development-preview`, `preview` |
| `virtual-workspaces/apps/release/` | releases and promotion: `releases`, `promotion`, `promote` |
| `virtual-workspaces/apps/projects/` | creating projects and keeping their source: on studios `create-project`, `create-project-stream`, `create-readiness`, `development-templates`, `import-repositories`; on projects `view`, `checkpoints`, `set-template`, `set-repository`, `scaffold`, `files`, `files-content`, `files-raw`, `files-upload`, `hydrate-workspace`, `restore-workspace` |
| `virtual-workspaces/apps/thumbnail/` | a project's thumbnail: `thumbnail`, and keeping the one `view` reports current |
| `virtual-workspaces/apps/skills/` | a project's skill catalog: `skills`, `skill-detail`, `skills-create`, `skills-import`, `skills-activation`, `skill-export/{name}`, `skill/{name}` |
| `builtinskills/` | the skills the add-on bundles, embedded |
| `assistant/` | the project assistant on the shared engine (`pkg/addons/ai/assistant`, adk runtime): its verbs, turn plan, file and runtime tools; `workflow/`, `preview/`, `webtools/`, `actionfeed/` are its other parts |
| `workspace/` | the projects' working copies: files on this replica's volume (`APPS_WORKSPACE_ROOT`), their ledger on each Project's `status.workspace` (`utils/projectledger`) |
| `scaffold/` | a Template's starter code, fetched and laid into a new working copy |
| `store/` | what the add-on keeps outside kcp (project thumbnails), on Postgres (`APPS_DATABASE_URL`) or in memory, one conformance suite for both; the assistant's conversations are the shared assistant store on the same database, the bytes of their attachments the shared blob store (`APPS_BLOB_STORE`) |
| `utils/codecommit/` | the code add-on's `commit`, `stage-commit-bundle` and `checkout` verbs, called as the add-on |
| `utils/templateinfo/` | what the add-on reads off an infrastructure Template |
| `utils/bindings/` | what a Project's bindings mean, shared by the reconciler and the verbs that write them |
| `utils/pullcredential/` | a production Instance's registry credential, from code to infrastructure |

## How it talks to the add-ons it requires

`assets/addon.yaml` lists them under `spec.requires`. `init` binds each of them
in the add-on's own workspace, which is where the export's claims on their
kinds and verbs, written in `assets/kcp/apiexport.yaml` with no
`identityHash`, learn the identity of the export they name
(`sdk/install.BindRequirements`). A workspace binds apps only where all three
are bound, and binding apps accepts the claims.

The kinds then arrive in the add-on's own export virtual workspace: the
reconcilers read, write and watch Instances and Repositories on the same
client as Projects. A verb of theirs is called the same way: a POST of
`{"input": …}` to `<resource>/<name>/<verb>` on the workspace's client config,
which is the add-on's export virtual workspace (`sdk/verbcall`). There is no
caller credential on it; the serving add-on sees apps.

## The verbs

Each part of the add-on serves its verbs from a table of its own
(`verbs.Table`) that `virtual-workspaces/apps` merges. The wire is App
Studio's, carried over so its console ports as it is: a verb answers the HTTP
methods it did there (`preview` is a GET, a POST and a DELETE), the parameters
it took from the query string stay there (`?component=`), a body is
`{"input": <the request it took>}`, and the answer is an envelope with exactly
one of `result` (what it answered) or `error` (`code` is its reason), with the
status it answered. `development-logs` is the stream itself.

A write to a working copy (`files-content`, `files-upload`, `scaffold`,
`hydrate-workspace`, `restore-workspace`, `set-template`) schedules a sync of
it into the development sandbox, in the background and one after the other
per project, waiting for a sandbox that is still being provisioned.

The development sandbox is driven through infrastructure's verbs on the
project's development Instance: `sync`, `restart`, `log` and `process` answer
with what the sandbox answered, so they are called with `sdk/verbcall.Do`
rather than `Call`.

## The working copy and its commits

A project's source is edited in its working copy (`workspace/`): files on the
volume of the replica serving the verbs, keyed by the workspace's logical
cluster and the project's name and UID. Everything about it that has to
survive the replica (its source revision, the paths that differ from git,
the commit in flight and its receipt) is the ledger on the Project's
`status.workspace`, written under optimistic concurrency. A write through a
verb marks its paths uncommitted there; that status change wakes the Project
reconciler, which stages the paths with the code add-on, records the request,
calls the keyed `commit` verb and follows the RepositoryCommit until it lands
and the paths are clean (`controllers/project/commit.go`). `set-repository`
asks for the whole working copy to be a new Repository's first commit
(`apps.ai.railgrid.ai/initialize-repository`).

The files are on one replica's volume, and the reconcilers run on the
leader: with more than one replica, a working copy is only where the verbs
that wrote it ran.

## Skills

A project's catalog is the skills the add-on bundles (`builtinskills/`,
read-only, on until the project turns one off) and the workspace's
`ai.railgrid.ai` Skills (shared with every project and agent there, off for a
project until it turns one on, for the content it turned on). The catalog
itself is `pkg/addons/ai/skills`. Creating or importing a skill writes a Skill,
as the add-on, after asking kcp whether the caller may write it, and turns it
on for the project. Which skills a project uses is a file of its working copy,
`.agents/skills/.railgrid-catalog.json`, as App Studio kept it: it is source,
committed with the rest, restored with it.

## Thumbnails

A project's thumbnail is in the store, never on the Project. Its view reports
the stored one and, when the preview has synced a later revision of the
working copy, has a new one taken in the background, of the revision every
development component serves. The screenshot is the shared browser's, through
the assistant's preview inspection (`virtual-workspaces/apps.Options.CaptureThumbnail`);
until that is ported none is taken, and the stored ones are served.

## The assistant

A Session is one conversation, private to the person who started it: only
they see it or act in it. The canonical surface is the shared assistant's
verbs on projects (`sessions`, `create-session`, `edit-session`,
`discard-session`, `items`, `events`, `turn`, `steer`, `interrupt`,
`continue`, `respond`, `turn-status`), with App Studio's `attachments`
beside them; App Studio's Session verbs on
sessions (`turn`, `review`, `steer`, `interrupt`, `continue`, `approval`,
`input`, `items`, `events`, `active-turn`, `turn-status`, `edit`, `discard`,
`approval-mode`) are aliases over the same engine, for its console. A
session's Session object is created and deleted with it and its status
follows its turns. Turns run on the adk runtime with the session's Model,
else the Project's assigned one (`status.model`, [Readiness](#readiness)),
on which the add-on grants the Project's ServiceAccount `use`
([Identity](#identity)); the conversations are kept on `APPS_DATABASE_URL`, else in
memory. A session's approval mode (`on_request`, `always_ask`, `never`) is in
its settings. A turn's change to the working copy is recorded uncommitted
under the turn's attribution and synced into the development sandbox. A
session without a title is titled after its first turn by its model, in one
small bounded call (`assistant/title.go`), else by its first line.

A message's `skills` are qualified ids of the project's catalog
(`system:project-summary`, `workspace:deploy`), checked against it: every
skill the project has on is listed in the turn's system prompt, a picked one
is there whole, and `load_skill` and `read_skill_resource` read the others
(`assistant/skills.go`).

Files a person attaches go through `attachments` on projects: `GET` lists
the caller's uploads to the project (App Studio's receipt `{id, filename,
contentType, kind, sizeBytes, sha256, createdAt, draft?, expiresAt?}`),
`POST` uploads one (multipart `file`, `clientAttachmentID?`, `draft?=true`;
201 with its receipt and a `Location`, 200 for a retried id), `GET /{id}`
answers its bytes and `DELETE /{id}` deletes a draft (204). A message carries
them by id (`turn`'s `attachments`); the turn binds them to its session, and
they reach the model only when it is asked (the shared
`pkg/addons/ai/assistant/attachments`): an image shown, a text file up to 32
KiB inline, a larger one through `read_chat_attachment`, any other file named,
which `import_attachment` copies into the working copy. A preview screenshot
a turn takes is kept the same way, bound to the turn: it is what an action
row's `capture` names. Receipts are in the assistant store, bytes in the blob
store `APPS_BLOB_STORE`: `file` (the default) under `APPS_BLOB_DIR`, for one
replica, or `s3`, configured as `APPS_S3_*` (the agents add-on's
`AGENTS_*`, the same names). A deleted project's sessions and attachments go
with it (`controllers/project/teardown.go`).

A refused write of a working copy carries App Studio's conflict detail in
the error envelope: `error.details.conflict` `{code, path, changedFiles}`,
the workspace's code (`target_exists`, `stale_source`, `target_not_found`,
`workspace_conflict`) and the paths that changed under the caller.
`development-status` answers the development Instance's status with
`developmentComponents`, the components its logs and restart take.

## Readiness

A Project is assigned the Model its assistant runs on when a session picks
none, in `status.model`: `spec.model`, a person's choice, if it is a Model
of the workspace; else the Studio's `defaultModel`; else the workspace's
default Model; else the oldest Ready one. It follows the Models and the
Studio. `status.conditions` say whether its assistant can take a turn:
`IdentityReady`, `ModelAssigned` (False, with why, when the workspace has no
usable Model), `PermissionsReady` (the role and binding below grant what it
runs on and kcp, asked then, lets its ServiceAccount use each) and their
conjunction, `Ready`. Until `Ready` is True a `turn`, `continue` or `review`
is refused with 409, naming the condition and why (`controllers/readiness.go`).

## Identity

Every Project gets a ServiceAccount in its workspace, owned by it and named
after it and its UID, recorded on `status.serviceAccount`
(`sdk/workloadidentity`). With it the add-on keeps one ClusterRole and one
ClusterRoleBinding, named like the ServiceAccount, labelled
`railgrid.ai/owner: apps` and owned by the Project (kcp's garbage collector
removes them with it), granting `use` on the Models the Project's turns run
on, by name: `status.model` and every Model one of the Project's Sessions
names; and `get`, `list` on `apis.kcp.io` `apibindings`, so a turn can find
the add-ons bound in the workspace (the one rule without names). A session may pick any Model of the workspace, so
the role grants the ones picked, as they are picked, rather than every
Model: the Session object carries its Model in the annotation
`apps.ai.railgrid.ai/model`, written when the session is created or edited
(and by its next turn, for a session from before), and the role follows the
Sessions and the Studio. A session switched to a Model nobody used before
has its grant a moment after the edit; a turn started in that moment is
refused. Skills are read by the add-on, never used by the identity, so they
are not in the role. A role or binding edited by hand is put back; one whose
label was taken off is reported, not taken over. Anything else a project's
workload may do is RBAC the workspace's people write.

The add-on writes the role and binding through its export (the claims on
`clusterroles` and `clusterrolebindings`, selected by its label). kcp
forwards such a write with a workspace admin's warrant, so whoever may start
a session on a Project can have its ServiceAccount granted the use of any
Model of the workspace.

A turn resolves its Model through the ai add-on (`pkg/addons/ai/resolve`)
as the add-on: the Model, its ModelProvider and the provider's Secret, which
carries `railgrid.ai/owner: ai`. The export claims `modelproviders`, and
its one `secrets` claim selects `railgrid.ai/owner In (apps, ai)`: the
add-on's own Secrets and the assistant credentials, and no others.

## Install

1. Start the hub with `--core-addons=...,ai,infrastructure,code,apps`. It
   creates `root:railgrid:system:addons:apps` with an empty `Addon`.
2. Install ai, infrastructure and code first, then apps, with a kubeconfig
   that may write there and read the required add-ons' Addons (kcp's admin):

   ```sh
   make apps-init ADDON_KUBECONFIG=addon.kubeconfig
   make run-apps
   ```

   The dev loop does both (`make apps-dev-init`, the Tiltfile's `apps-init`
   and `apps`), after the three it requires.

The server listens on `PORT` (8087), and on `RAILGRID_METRICS_LISTEN` for
metrics.

## What is not here yet

This is the first round of the port of App Studio. It has the API, the
wiring, the reconcilers and the identity. Still to come:

- **The verbs**: sharing and publishing (`preview-grants`, `authentication`,
  `publishing`) and integrations. The export has no verb entry until each is
  served (`verbs_test.go` keeps them equal).
- **The assistant's remainder**: `verify_development_runtime`,
  `set_runtime_env`, deferred (tool_search) add-on tools, stored
  screenshots and attachments, a private preview's sign-in handoff for the
  browser, model-written session titles, and the project teardown purging
  the assistant's records (`controllers/project/teardown.go`).
- **Planning from a prompt**: creating an app from an idea without a
  Template takes a model to choose one (`plan`, and `create-project`'s
  inference); `create-project` asks for `templateName` instead.
- **Replicas**: a working copy pinned to the replica that has it.
