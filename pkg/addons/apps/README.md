# Apps module (`apps.ai.railgrid.ai`)

> **Note:** The standalone `apps` (`railgrid-apps`) add-on has been retired and folded into the unified [`agents`](../agents/) add-on. This directory now holds the shared `apps.ai.railgrid.ai` API types, controllers, virtual-workspace handlers, built-in skills, preview thumbnail capture, workspace libraries, and Node SDKs (`sdk/`) embedded by `agents` and generated applications.

Build applications in Railgrid. A **Project** is one application: the
infrastructure Template its development sandbox runs, the code Repository its
source is in, the environments it runs in (each a set of bindings to objects
of other add-ons), and a ServiceAccount of its own. The **Studio** is the
workspace's shared services (web search, a headless browser for previews) and
the model project planning uses by default.

It is embedded by `agents` (`pkg/addons/agents/projects`), which publishes
`apps.ai.railgrid.ai` in `agents.providers.railgrid.ai` and uses these add-ons
through their APIs:

| Add-on | What apps uses |
|--------|----------------|
| `infrastructure` | `templates` (read), `instances` (created, converged, deleted), the verbs on them (`log`, `sync`, `restart`, `proxy`, `env`, `process`, `exec`, `workspace`, `image-pull-credential`, `actions-credential`, `runtime-status`) |
| `code` | `repositories` (created, released), `repositorycommits`, `packages`, `connections` (read), `repositorybuildstatuses` (a request: created, read back, deleted), the verbs `repositories/{commit,stage-commit-bundle,checkout}` and `connections/mint-registry-token` |
| `ai` | `models` (read), and `skills`: read for a project's catalog, created, updated and deleted for a caller kcp allows to |

## Layout

| Path | What |
|------|------|
| `apis/v1alpha1/` | the API: `Project` and `Studio` |
| `sdk/` | the Node SDKs (`@railgrid/auth-node`, `@railgrid/actions-node`) installed by generated apps |
| `controllers/` | the reconcilers embedded by `agents`: `project/` (Instances, Repository, pull credentials, the actions token, teardown), `development/` (syncing working copies), `studio/` (shared services, default model), and `thumbnail/` (project card thumbnails) |
| `backend/` | where the Studio's search and browser are: the workspace's Instances (`apps-search`, `apps-browser`), or endpoints the operator provides (`RAILGRID_AGENTS_STUDIO_SEARCH_URL`, `RAILGRID_AGENTS_STUDIO_BROWSER_URL`) |
| `preview/` | headless browser thumbnail capture via the Studio's browser |
| `virtual-workspaces/apps/verbs/` | what every verb is served through: the table, the workspace a verb acts in as the add-on, and the wire |
| `virtual-workspaces/apps/development/` | the development sandbox and preview: `sync-development`, `restart-development`, `development-exec`, `development-logs`, `development-status`, `authorize-development-preview`, `preview` |
| `virtual-workspaces/apps/release/` | releases and promotion: `release-list`, `promotion`, `promote` |
| `virtual-workspaces/apps/sharing/` | who may open a project's apps, and Railgrid Auth: `publishing`, `publishing-grants`, `preview-grants`, `authentication`, `authentication-grants` |
| `virtual-workspaces/apps/projects/` | creating projects and keeping their source: on studios `create-project`, `create-project-stream`, `create-readiness`, `development-template-list`, `import-repository-list`, `plan`; on projects `view`, `checkpoint-list`, `set-template`, `set-repository`, `scaffold`, `file-list`, `files-content`, `files-raw`, `files-upload`, `hydrate-workspace`, `restore-workspace` |
| `virtual-workspaces/apps/thumbnail/` | a project's thumbnail: `thumbnail`, and taking it for the thumbnail reconciler |
| `virtual-workspaces/apps/skills/` | a project's skill catalog: `skill-list`, `skill-detail`, `skills-create`, `skills-import`, `skills-activation`, `skill-export/{name}`, `skill/{name}` |
| `virtual-workspaces/apps/integrations/` | a project's integrations with other add-ons' objects: `integrations`, `integrations/{alias}`, `integration-actions/{alias}` |
| `virtual-workspaces/apps/addonflow/` | add-on project development requests (`request-development-addon`) |
| `virtual-workspaces/mcpserver/` | the `apps.ai.railgrid.ai` workspace `mcp` resource served under `agents` |
| `utils/integrations/` | what integrations mean: approvals, the role rules they make, the action catalog, reaching kcp as the project |
| `workspace/` | the projects' working copies: files on this replica's volume (`AGENTS_WORKSPACE_ROOT`), their ledger on each Project's `status.workspace` (`utils/projectledger`) |
| `scaffold/` | a Template's starter code, fetched and laid into a new working copy |
| `store/` | what is kept outside kcp (project thumbnails), on Postgres (`AGENTS_DATABASE_URL`) or in memory, one conformance suite for both |
| `utils/codecommit/` | the code add-on's `commit`, `stage-commit-bundle` and `checkout` verbs, called as the add-on |
| `utils/templateinfo/` | what the module reads off an infrastructure Template |
| `utils/bindings/` | what a Project's bindings mean, shared by the reconciler and the verbs that write them |
| `utils/pullcredential/` | a production Instance's registry credential, from code to infrastructure |

## The verbs

Each part of the module serves its verbs from a table of its own
(`verbs.Table`) that `pkg/addons/agents/projects` merges into `agents`'s
virtual workspace: a verb answers its HTTP methods (`preview` is a GET, a POST
and a DELETE), the parameters from the query string (`?component=`), a body is
`{"input": <the request>}`, and the answer is an envelope with exactly one of
`result` or `error` (`code` is its reason), with the status it answered.
`development-logs` is the stream itself.

A write to a working copy (`files-content`, `files-upload`, `scaffold`,
`hydrate-workspace`, `restore-workspace`) advances the Project's ledger
revision and marks what it wrote uncommitted in the same status write. The
development reconciler (`controllers/development`) syncs that revision into the
sandbox, the only one that does: `sync-development` asks it (a token in
`apps.ai.railgrid.ai/sync-requested`) and waits for its answer in
`status.development`, which records the revision synced, the agents' revision
offsets and the last failure. A sandbox still being provisioned is waited for on
its Instance's events.

The development sandbox is driven through infrastructure's verbs on the
project's development Instance: `sync`, `restart`, `log` and `process` answer
with what the sandbox answered, so they are called with `sdk/verbcall.Do`
rather than `Call`. Through a kcp that cuts a request off at its deadline
(504), a sync and a command are asked for again under the same revision or
key until they end. A preview whose Instance reports `AccessReady=False`
(private access without the platform sign-in) says so instead of waiting on the
edge. A private preview is opened by a person through the platform's sign-in,
in the console's frame as anywhere; the Studio's browser (used for card
thumbnails) is signed in to it by a one-use URL from infrastructure's `access`
verb, which `agents`'s export claims (see the infrastructure README,
"Private apps").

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

## Skills

A project's catalog is the workspace's (`pkg/addons/ai/skills`, `Resolve`)
under the project's own activations: the platform's skills
(`ai.railgrid.ai` SharedSkills, read-only, on until the project turns one
off) and the workspace's `ai.railgrid.ai` Skills (shared with every project
and agent there, off for a project until it turns one on, for the content it
turned on). A skill the workspace's SkillSettings turned off is not offered
to a project. The skills the platform ships are files of the ai add-on
(`pkg/addons/ai/builtinskills`), which `ai init` seeds as SharedSkills and
the `mcp` resource's `list_guides` and `read_guide` read. Creating or importing a skill writes a Skill,
as the add-on, after asking kcp whether the caller may write it, and turns it
on for the project. Which skills a project uses is a file of its working copy,
`.agents/skills/.railgrid-catalog.json`: it is source, committed with the
rest, restored with it.

## Thumbnails

A project's thumbnail is in the store, never on the Project. Its view only
reads: the stored one, and `refreshing` while the preview has synced a later
revision of the working copy. The thumbnail reconciler (`controllers/thumbnail`)
takes the picture of the revision every development component serves when the
Project's preview checkpoint moves past the stored one. The screenshot is taken
by the Studio's browser (`preview.CaptureThumbnail`). A capture that fails is
recorded in `status.thumbnail` and retried a few times, backing off; then the
view stops reporting it refreshing until the next revision.

## Project creation & planning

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

A refused write of a working copy carries a conflict detail in the error
envelope: `error.details.conflict` `{code, path, changedFiles}`, the
workspace's code (`target_exists`, `stale_source`, `target_not_found`,
`workspace_conflict`) and the paths that changed under the caller.
`development-status` answers the development Instance's status with
`developmentComponents`, the components its logs and restart take.

## Readiness & Identity

`pkg/addons/agents/projects/readiness.go` assigns each Project's Model in
`status.model` (`spec.model`, else the Studio's `defaultModel`, else the
workspace's default Model, else the oldest Ready one) and maintains
`IdentityReady`, `ModelAssigned`, `PermissionsReady`, and `Ready` conditions.

`pkg/addons/agents/projects/controllers.go` manages every Project's
ServiceAccount in its workspace (`sdk/workloadidentity`), owned by the Project
and labelled `railgrid.ai/owner: agents`, granting `use` on `status.model`,
`FindAddons`, `ReadCatalog`, and approved integration grants.

## Integrations

An integration is a binding of a project's environment to another add-on's
object: a `providerReference` (an object that exists already; attached and
detached by the verbs), or a `providerResource` the project owns whose
actions someone approved. Its `allowedActions` are verbs of that add-on on
the object, each an action `<verb>/<api version>` ("env/v1alpha1") that a
person reviewed and approved: the record names the contract they reviewed
(`schemaDigest`), who approved it and when, and who revoked it and when.

**The role.** Every action in force is a rule of the Project's role:
`create` on `<resource>/<verb>` of that object, by name, and `get` on that
object, which the serving add-on's server checks before it serves a verb
(`utils/integrations.Grants`). With one in force the ServiceAccount may also
`get` its Project and call its own `integration-actions`. Revoking or detaching
takes the rule out. Every Project's ServiceAccount may also `get` the
workspace's `railgrid:workspace-tools` ClusterRole, which the catalog is read
from. An approval goes through the verbs only when kcp lets the person approving
call that verb on that object themselves (a SubjectAccessReview as them), so
the project never gets what its people do not have.

**The catalog** is discovery, read as the Project's ServiceAccount and reused
for 30 seconds per workspace: the workspace's add-on bindings
(`workloadidentity.FindAddons`), the `<resource>/<verb>` rules of the hub-kept
`railgrid:workspace-tools` role, and API discovery for their versions and kinds.
Of an add-on that narrows what members get (`MemberAccess`), that role holds
only what a member does, so the catalog offers only those verbs.
`apps.ai.railgrid.ai` is omitted from the catalog (`SkipGroup`).

**The verbs** (on projects):

| Verb | |
|------|--|
| `GET integrations` | `{items, available, discovery, providers, listed, runtime}`: integrations, candidates and discovery status, the catalog as provider entries, and the application's actions address and token |
| `POST integrations` | `{environment?, alias, provider, kind?, resourceRef, allowedActions?, consentAccepted}`: attach (201); the caller must be able to read the object |
| `PATCH integrations/{alias}` | `{allowedActions, consentAccepted}`: the whole declaration; new or changed actions are approvals, revocations need no catalog |
| `DELETE integrations/{alias}` | detach a `providerReference` (204) |
| `POST integration-actions/{alias}` | `{action, actionVersion?, input}` (sent as `{"input": input}`) or `{action, body}`: call an approved action as the Project, with a token of its ServiceAccount; the answer's `result` is the action's |

**The application.** While an action is in force the reconciler mints a
token of the Project's ServiceAccount and hands it to infrastructure's
`actions-credential` verb on the development sandbox's Instance, as itself,
the way a production Instance's pull credential is handed to
`image-pull-credential`. The development overlay mounts it at
`RAILGRID_ACTIONS_TOKEN_FILE`; a new token replaces the file in place, so the
app reads it without a restart. The sandbox is also told the actions context
(`railgridActionsBaseURL`, `…Project`, `…ProjectUID`, `…Environment`,
`…Instance`; `utils/bindings.WithActions`), which the application calls with
`@railgrid/actions-node` (`sdk/actions-node`, released from `actions-node/v*`
tags).

## Sharing, publishing and Railgrid Auth

Who may open a project's apps is kcp RBAC, asked by the access gate in
front of each Instance (the infrastructure README, "Private apps"): get on
the Instance's `access` subresource. The workspace's members hold it. The
Project says what each channel is, and the reconciler lays it onto the
Instance's `access` input: `spec.sharing.preview.mode` onto the development
sandbox (private or public), `spec.sharing.publishing.mode` onto production
(public is public; shared and private are private at the gate, and differ in
whether the app reads as published).

Sharing with someone else is a **grant**, which the add-on never writes. It
is a ClusterRole allowing get on `instances/access` of that one Instance
(`apps-access-<instance>`) and a ClusterRoleBinding of it to the person
(`apps-access-<instance>-<hash>`), labelled `railgrid.ai/owner: agents` and
`apps.ai.railgrid.ai/app-access: <instance>`, owned by the Instance so they
go with it. The console writes them as the person sharing, so kcp's
escalation check stands between a member and anything they do not hold
themselves; the grant verbs only list the grants and, on a POST, answer the
objects to write. Revoking is deleting the binding. The check stops a member
granting what they lack, not re-granting what they hold: a member who can
open an app can share it on. Members write RBAC in their workspace, which no
admission policy narrows yet (the management README, "What members hold of
add-ons").

**The verbs** (on projects):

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
Instance itself, which a grant does not give. The bundled `railgrid-auth`
skill tells an app what to expect: the app verifies the assertion with
`@railgrid/auth-node` (`sdk/auth-node`, released from `auth-node/v*` tags),
whose pinned version the skill names.
