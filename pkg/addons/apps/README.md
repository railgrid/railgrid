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
| `infrastructure` | `templates` (read), `instances` (created, converged, deleted), the verbs on them (`log`, `sync`, `restart`, `proxy`, `env`, `process`, `exec`, `workspace`, `image-pull-credential`, `actions-credential`, `runtime-status`) |
| `code` | `repositories` (created, released), `repositorycommits`, `packages`, `connections` (read), `repositorybuildstatuses` (a request: created, read back, deleted), the verbs `repositories/{commit,stage-commit-bundle,checkout}` and `connections/mint-registry-token` |
| `ai` | `models` (read), and `skills`: read for a project's catalog, created, updated and deleted for a caller kcp allows to |

## Layout

| Path | What |
|------|------|
| `main.go`, `init.go`, `serve.go`, `assets.go` | the binary: `init` installs the add-on, `serve` runs it |
| `apis/v1alpha1/` | the API: `Project`, `Session`, `Studio`, and `EndpointSlice` |
| `portal/` | the micro-frontend (App Studio's pages), one `main.js` defining `<railgrid-addon-apps>`, embedded (`assets.go`) and served as the export's `ui` resource; `make build-apps-portal` builds it |
| `assets/` | what `init` installs, embedded in the binary: the APIExport and the `Addon` (hand-written), the APIResourceSchemas and the `EndpointSlice` CRD (generated) |
| `controllers/` | the reconcilers under one lease: `project/` (Instances, Repository, pull credentials, the actions token, teardown), `studio/` (shared services, default model), and every Project's workload identity (`sdk/workloadidentity`) |
| `virtual-workspaces/apps/` | the server's one virtual workspace: every part's verb table, merged, and dispatch |
| `virtual-workspaces/apps/verbs/` | what every verb is served through: the table, the workspace a verb acts in as the add-on, and the wire |
| `virtual-workspaces/apps/development/` | the development sandbox and preview: `sync-development`, `restart-development`, `development-logs`, `development-status`, `authorize-development-preview`, `preview` |
| `virtual-workspaces/apps/release/` | releases and promotion: `releases`, `promotion`, `promote` |
| `virtual-workspaces/apps/sharing/` | who may open a project's apps, and Railgrid Auth: `publishing`, `publishing-grants`, `preview-grants`, `authentication`, `authentication-grants` |
| `virtual-workspaces/apps/projects/` | creating projects and keeping their source: on studios `create-project`, `create-project-stream`, `create-readiness`, `development-templates`, `import-repositories`, `plan`; on projects `view`, `checkpoints`, `set-template`, `set-repository`, `scaffold`, `files`, `files-content`, `files-raw`, `files-upload`, `hydrate-workspace`, `restore-workspace` |
| `virtual-workspaces/apps/thumbnail/` | a project's thumbnail: `thumbnail`, and taking it for the thumbnail reconciler |
| `virtual-workspaces/apps/skills/` | a project's skill catalog: `skills`, `skill-detail`, `skills-create`, `skills-import`, `skills-activation`, `skill-export/{name}`, `skill/{name}` |
| `virtual-workspaces/apps/integrations/` | a project's integrations with other add-ons' objects: `integrations`, `integrations/{alias}`, `integration-actions/{alias}`, and the assistant's integration tools |
| `utils/integrations/` | what integrations mean: approvals, the role rules they make, the action catalog, reaching kcp as the project |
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
`hydrate-workspace`, `restore-workspace`, the assistant's tools) advances the
Project's ledger revision and marks what it wrote uncommitted in the same
status write. The development reconciler (`controllers/development`) syncs
that revision into the sandbox, the only one that does: `sync-development`
asks it (a token in `apps.ai.railgrid.ai/sync-requested`) and waits for its
answer in `status.development`, which records the revision synced, the
agents' revision offsets and the last failure. A sandbox still being
provisioned is waited for on its Instance's events.

The development sandbox is driven through infrastructure's verbs on the
project's development Instance: `sync`, `restart`, `log` and `process` answer
with what the sandbox answered, so they are called with `sdk/verbcall.Do`
rather than `Call`. Through a kcp that cuts a request off at its deadline
(504), a sync and a command are asked for again under the same revision or
key until they end. The preview tools' check that the preview serves the
working copy waits, on the Project's events, for the reconciler's sync of
that revision, and when the preview is still behind it says how the last one
failed. A preview whose Instance
reports `AccessReady=False` (private access without the platform sign-in)
says so instead of waiting on the edge. A private preview is opened by a
person through the platform's sign-in, in the console's frame as anywhere;
the Studio's browser (the preview tools, a card's thumbnail) is signed in to
it by a one-use URL from infrastructure's `access` verb, which the export
claims (see the infrastructure README, "Private apps").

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

A project's thumbnail is in the store, never on the Project. Its view only
reads: the stored one, and `refreshing` while the preview has synced a later
revision of the working copy. The thumbnail reconciler (`controllers/thumbnail`)
takes the picture of the revision every development component serves when the
Project's preview checkpoint moves past the stored one. The screenshot is the
shared browser's, through the assistant's preview inspection
(`thumbnail.Options.Capture`, built in `serve.go`). A capture that fails is
recorded in `status.thumbnail` and retried a few times, backing off; then the
view stops reporting it refreshing until the next revision.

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

A person can annotate the development preview: the preview bridge the
template's dev server loads reports the element they point at, and the
annotation (the element, its page, their note) goes with their next message
as `turn`'s `annotations`, kept on the message's data. Its picture is taken by
the Studio's browser (`annotation-capture` on projects: the same page at the
same viewport, cut to the element) and is one of the message's image
attachments, named by the annotation's `attachmentID`. The model is shown the
picture with the message and told of each annotation in the turn's
instructions: the note as the person's request, the element's facts as
untrusted data (`assistant/annotations.go`).

Creating a project writes the Project only. The Project reconciler claims a
Repository to import, creates a new one, and lays down the source (the
Template's scaffold, or the imported tree), reported by the
`RepositoryClaimed` and `SourceSeeded` conditions; `create-project` answers
once the source is laid down (or after a bound), `create-project-stream`
streams those conditions' messages, and both answers carry the project's
`setup` (`ok`, `waiting` or `failed`, with a line).

A project can be created from a prompt alone: `plan` on studios asks a model
for a name and the Template of the workspace's catalog that fits, creating
nothing (the wizard's review), and `create-project` without a `templateName`
plans the same way, streamed as its first step ("Planning project"). The
model is the Studio's `defaultModel`, else the workspace's default, else its
oldest Ready one; the caller must hold `use` on it, and the add-on calls it
with the key it resolves (`virtual-workspaces/apps/projects/plan.go`).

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

## Integrations

An integration is a binding of a project's environment to another add-on's
object: a `providerReference` (an object that exists already; attached and
detached by the verbs), or a `providerResource` the project owns whose
actions someone approved. Its `allowedActions` are verbs of that add-on on
the object, each an action `<verb>/<api version>` ("env/v1alpha1") that a
person reviewed and approved: the record names the contract they reviewed
(`schemaDigest`), who approved it and when, and who revoked it and when.

**The role.** Every action in force is a rule of the Project's role
([Identity](#identity)): `create` on `<resource>/<verb>` of that object, by
name, and `get` on that object, which the serving add-on's server checks
before it serves a verb (`utils/integrations.Grants`, `controllers/uses.go`).
With one in force
the ServiceAccount may also `get` its Project and call its own
`integration-actions`. Revoking or detaching takes the rule out. Every
Project's ServiceAccount may also `get` the workspace's
`railgrid:workspace-tools` ClusterRole, which the catalog is read from. An
approval goes through the verbs only when kcp lets the person approving call
that verb on that object themselves (a SubjectAccessReview as them), so the
project never gets what its people do not have; a Project edited by hand is
granted what it names, like a Model a Session picks.

**The catalog** is discovery, read as the Project's ServiceAccount and
reused for 30 seconds per workspace: the workspace's add-on bindings
(`workloadidentity.FindAddons`), the `<resource>/<verb>` rules of the
hub-kept `railgrid:workspace-tools` role (the one record in a workspace of
the verbs its add-ons serve), and API discovery for their versions and
kinds. The add-ons' APIExports and verb Request schemas live in their own
workspaces, which neither the add-on's identity, a Project's, nor a
workspace member can read; so an action's contract is its address and the
verb envelope (`{"input": …}` in, `{"result": …}` out) and its digest is of
that (`utils/integrations.NewAction`). apps' own verbs are left out.

**Automatic integrations.** `GET integrations` offers, as `available`, the
objects of the catalog's resources that the add-on's export reaches (it
lists them as itself), that kcp lets the caller read, with the actions kcp
lets the caller call on each; the console lists the other resources' objects
as the person (`listed` says which the add-on did). Nothing is attached or
approved without a person: v1's server-granted automatic actions are gone.

**The verbs** (on projects):

| Verb | |
|------|--|
| `GET integrations` | `{items, available, discovery, providers, listed, runtime}`: App Studio's integrations, candidates and discovery status, the catalog as App Studio's provider entries, and the application's actions address and token |
| `POST integrations` | `{environment?, alias, provider, kind?, resourceRef, allowedActions?, consentAccepted}`: attach (201); the caller must be able to read the object |
| `PATCH integrations/{alias}` | `{allowedActions, consentAccepted}`: the whole declaration; new or changed actions are approvals, revocations need no catalog |
| `DELETE integrations/{alias}` | detach a `providerReference` (204) |
| `POST integration-actions/{alias}` | `{action, actionVersion?, input}` (sent as `{"input": input}`) or `{action, body}` (sent as it is, for agents' and infrastructure's runtime verbs, which take their request whole): call an approved action as the Project, with a token of its ServiceAccount; the answer's `result` is the action's |

A call is refused before anything is sent when the action is not approved,
revoked, of another version than the object's, or changed since it was
reviewed; when the caller is a person kcp would not let call it themselves;
and when the caller is another Project's ServiceAccount. kcp decides the
call itself on the Project's role.

**The application.** While an action is in force the reconciler mints a
token of the Project's ServiceAccount and hands it to infrastructure's
`actions-credential` verb on the development sandbox's Instance, as itself,
the way a production Instance's pull credential is handed to
`image-pull-credential`. infrastructure keeps it beside the workload and the
development overlay mounts it at `RAILGRID_ACTIONS_TOKEN_FILE`; a new token
replaces the file in place, so the app reads it without a restart. The add-on
keeps no copy. The Instance records only until when the token handed over is
good (the annotation `apps.ai.railgrid.ai/actions-token-expires-at`): that is
the one clock, and a new token is handed over when half of it is left (five
minutes of a ten-minute token). When the last action is revoked the token is
cleared through the same verb, which deletes it, and the record goes.

The sandbox is also told App Studio's actions context (`railgridActionsBaseURL`,
`…Project`, `…ProjectUID`, `…Environment`, `…Instance`;
`utils/bindings.WithActions`), which infrastructure's development overlay
turns into the application's environment: `RAILGRID_ACTIONS_BASE_URL` is the
project's `integration-actions` at `RAILGRID_ACTIONS_EXTERNAL_URL`, where
sandboxes reach kcp (unset, none). With it goes `railgridActionsCABundle`, the
CA the add-on trusts kcp with (its kubeconfig's), which the app adds to the
system roots (`NODE_EXTRA_CA_CERTS`): kcp's dev certificate is self-signed. In
the dev loop `RAILGRID_ACTIONS_EXTERNAL_URL` is the console's address
(`APPS_ACTIONS_EXTERNAL_URL`), which the kro kind cluster resolves to the host
(`dev-kro-up`, `hack/dev/coredns.sh --alias`). `GET integrations` reports the
address, and whether a token that has not expired reached the sandbox. The
assistant's tools and the `integration-actions` verb mint their own. The
application calls its actions with `@railgrid/actions-node` (`sdk/actions-node`,
released from `actions-node/v*` tags), which reads both variables.

**The assistant** gets `list_integrations`, `attach_integration` (no
action approved by it) and `call_integration_action`, acting for the person
whose session it is, and the project's integrations in its prompt.

## Sharing, publishing and Railgrid Auth

Who may open a project's apps is kcp RBAC, asked by the access gate in
front of each Instance (the infrastructure README, "Private apps"): get on
the Instance's `access` subresource. The workspace's members hold it. The
Project says what each channel is, and the reconciler lays it onto the
Instance's `access` input: `spec.sharing.preview.mode` onto the development
sandbox (private or public), `spec.sharing.publishing.mode` onto production
(public is public; shared and private are private at the gate, and differ in
whether the app reads as published). A project that never chose keeps what
its promotion wrote, private for a first one.

Sharing with someone else is a **grant**, which the add-on never writes. It
is a ClusterRole allowing get on `instances/access` of that one Instance
(`apps-access-<instance>`) and a ClusterRoleBinding of it to the person
(`apps-access-<instance>-<hash>`), labelled `railgrid.ai/owner: apps` and
`apps.ai.railgrid.ai/app-access: <instance>`, owned by the Instance so they
go with it. The console writes them as the person sharing, so kcp's
escalation check stands between a member and anything they do not hold
themselves; the grant verbs only list the grants (the label is what the
export's claim on clusterrolebindings selects) and, on a POST, answer the
objects to write. Revoking is deleting the binding. A person is named as kcp
names them: someone who signs in with an email is `railgrid:<email>`, the
platform's OIDC username prefix, so the verbs take an email.

**The verbs** (on projects; App Studio's shapes):

| Verb | |
|------|-|
| `GET publishing` | `{published, publication: {name, uid, mode, host, url, ready, phase, error, target}, grants, policy}`; `error` is the gate's `AccessReady=False` |
| `POST publishing` | `{mode}`: `public`, or `restricted` (also `members`, `shared`, `private`); empty keeps it. Needs a promoted production |
| `DELETE publishing` | unpublish: policy private; the grants stay and are answered, for the console to offer removing |
| `GET publishing-grants`, `preview-grants` | `{items: [{name, uid, user, email, publication, revoked, phase}]}` |
| `POST publishing-grants`, `preview-grants` | `{user}` (an email, or `railgrid:<email>`): `{items, grant, write: {clusterRole, clusterRoleBinding}, exists}`. The channel must be private; `system:` identities are refused |
| `GET`, `POST authentication` | `{enabled}`: Railgrid Auth on or off; `{enabled, supported, supportReason, supportMessage, environments: [{environment, instance, runtimeExists, configured, runtimeReady, reason, message}], appId, message}`. On needs a Template with a proven `railgrid-auth` v1 capability |
| `GET`, `POST authentication-grants` | production's grants; POST takes `{user, appId}` with `appId` `<project uid>/production`, and Railgrid Auth on |

**Railgrid Auth** is the app's own sign-in of its users through its gate,
which forwards a hub-signed assertion to the app's `/api`
(`pkg/virtual-workspaces/authentication/apps_identity.go`). A person may sign
in to production when they may open it (members, and grants), and to the
development preview when they are a member: the hub asks for get on the
Instance itself, which a grant does not give. The assistant's
`get_project_authentication` and `configure_project_authentication` are the
verb's, and the bundled `railgrid-auth` skill tells an app what to expect:
the app verifies the assertion with `@railgrid/auth-node` (`sdk/auth-node`,
released from `auth-node/v*` tags), whose pinned version the skill names.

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

   Run as a Kubernetes Job, `init` cannot leave a file for the server:
   `--write-kubeconfig-secret [<namespace>/]<name>` writes the same kubeconfig
   to a Secret of the cluster the Job runs in, under the key `kubeconfig`, for
   the server's Deployment to mount (`RAILGRID_PROVIDER_KUBECONFIG`). The
   namespace defaults to the pod's own. `init` writes it with the pod's service
   account, which needs `get`, `create` and `update` on Secrets in that
   namespace; it still installs with `RAILGRID_PROVIDER_KUBECONFIG`, kcp's
   admin. A Secret that exists keeps its labels, annotations, owner references
   and other keys. Both flags may be given. The kubeconfig carries the server
   address of the kubeconfig `init` ran with, so that address must be one the
   server's pod reaches too.

The server listens on `PORT` (8087), and on `RAILGRID_METRICS_LISTEN` for
metrics.

## What is not here yet

This is the first round of the port of App Studio. It has the API, the
wiring, the reconcilers and the identity. Still to come:

- **The actions token in the running application**: infrastructure has no
  verb that takes it into an Instance ([Integrations](#integrations)).
- **The assistant's remainder**: `verify_development_runtime`,
  `set_runtime_env`, deferred (tool_search) add-on tools, stored
  screenshots and attachments, model-written session titles, and the project teardown purging
  the assistant's records (`controllers/project/teardown.go`).
- **Replicas**: a working copy pinned to the replica that has it.
