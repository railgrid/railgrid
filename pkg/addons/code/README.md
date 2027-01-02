# Code add-on

Manages source-code repositories and their access on a git host (GitHub today)
for a workspace. A **Connection** holds the credential for one account;
**Repositories**, **DeployKeys**, **Collaborators**, commits, checkouts and
pull requests are declared next to it and reconciled onto the host. Every one
of them is also an MCP tool.

Deletion runs in order. A Connection is held while Repositories use it, and
keeps its credential Secret (a finalizer of its own) and renews its token
meanwhile. A Repository first removes its DeployKeys and Collaborators: deploy
keys are revoked on the host in every case; collaborator grants are revoked
when the remote is deleted and kept when it is retained (the Collaborator
says `GrantRetained`). Anything held says what it waits for on its Ready or
`InUse` condition.

It is an ordinary add-on: it lives in an add-on workspace, publishes one
APIExport there, and reaches the workspaces that bind it only through kcp. The
hub knows nothing about it.

## Layout

The code is laid out by what each part is to kcp.

| Path | What |
|------|------|
| `main.go`, `init.go`, `serve.go` | the binary: `init` installs the add-on, `serve` runs it |
| `apis/v1alpha1/` | the API: the nine stored kinds, the request kinds of the verbs and of the `mcp` and `ui` resources (`subresources.go`), and `EndpointSlice` |
| `assets/` | what `init` installs, embedded in the binary: the APIExport and the `Addon` (hand-written), the APIResourceSchemas and the `EndpointSlice` CRD (generated) |
| `controllers/` | the reconcilers, one package per kind, and `controllers.go`, which runs them on one multicluster manager under leader election |
| `virtual-workspaces/code/` | what kcp forwards, the add-on server's one virtual workspace: hands a verb to the actions and the `mcp` resource to the MCP server, and serves the micro-frontend as the `ui` resource, once the server has decided who asked and that they may |
| `virtual-workspaces/actions/` | the verbs: custom subresources on `repositories`, `connections` and `pullrequests` |
| `virtual-workspaces/mcpserver/` | the workspace's `mcp` resource: the tools, acting as the caller |
| `backend/` | the git host behind a Connection (`GitBackend`; `github/` is the one there is) |
| `utils/` | a Connection's credential (`tenant`); the transient artifacts kept outside kcp (`stores`, over `commitbundle`, `commitexec`, `snapshotstore`, `objectstore`); "Connect with GitHub" (`oauthgithub`), served as objects of the `ui` resource |
| `portal/` | the micro-frontend: the add-on's pages in the console, built to one `main.js` and embedded in the binary |
| `../sdk/` | what any add-on needs: its server (`virtualworkspace`), its reach into the workspaces that bound it (`workspaces`), install, leader election |

## Install

Code is a core add-on: the platform runs it once, and the workspaces of every
organization bind the same APIExport.

1. Start the hub with `--core-addons=edges,code`. It creates the add-on's
   workspace, `root:railgrid:system:addons:code`, with an `Addon` in it that
   names no export yet.

2. Install the add-on into that workspace, once, with a kubeconfig that may
   write there (kcp's admin, pointed at the workspace):

   ```sh
   make code-init ADDON_KUBECONFIG=addon.kubeconfig
   # = railgrid-code init --url http://localhost:8083 --write-kubeconfig .kcp/code.kubeconfig
   ```

   `init` applies the schemas and the APIExport, writes the add-on's
   `EndpointSlice` (`--url`, the address kcp forwards the export's verbs to),
   binds the export in the add-on's own workspace (so the console can read the
   `ui` resource there), brings the workspace's `Addon` to
   `assets/addon.yaml`, and creates the ServiceAccount the server runs as,
   writing its kubeconfig.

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

3. Run the server with that kubeconfig:

   ```sh
   make run-code
   ```

In the dev loop `make code-dev-init` does step 2 with `.kcp/admin.kubeconfig`
(Tilt runs it). `make run-code` sources `pkg/addons/code/.env` when it exists,
which is where `GITHUB_OAUTH_*` and the transient store's settings go for the
dev loop.

A team workspace then binds **Code** from its add-on catalog. Binding accepts
the export's permission claims. `init` is idempotent; after an upgrade that
ships new schemas, run it again.

## The pages in the console

`portal/` is a Vite project that builds to a single `main.js` defining the
custom element `<railgrid-addon-code>`. `make build-code` builds and embeds it.
The server serves each file as an object of the export's `ui` resource,
`GET /clusters/<cluster>/apis/code.railgrid.ai/v1alpha1/ui/main.js`, which kcp
forwards like any other. The Addon says so (`spec.ui`: the group and version),
and the hub reads the bundle that way from the add-on's own workspace; the
console loads it from its own path, `/addons/code/main.js`.
The pages read and write the workspace's objects in kcp through the console's
`fetch`, as the signed-in user, like `kubectl` does: the server has no API of
its own for them. A Connection is a pasted token (a PAT), a token from
"Connect with GitHub", or a GitHub App's installation, which the page can
create.

### Connect with GitHub

GitHub's OAuth web flow, in a popup. Its three endpoints are objects of the
`ui` resource too, served by the add-on's virtual workspace and reached on the
console's own origin through the hub, like `main.js`:

| Object | What |
|--------|------|
| `oauth-config` | whether the flow is on, and the scopes it asks for |
| `oauth-start` | redirects the popup to GitHub, with the state the page made |
| `oauth-callback` | where GitHub sends the popup back: exchanges the code for a token with the client secret, and answers a page that holds the result as inert JSON |

The callback is on the console's origin, so the page that opened the popup
reads the result out of it, checks the state and stores the token as the
signed-in user, as it does a pasted one (`type: oauth`). The callback runs no
script and nothing is posted between windows. Register a GitHub **OAuth App**
with the callback `<console>/addons/code/oauth-callback`. If
the app issues expiring user tokens, the page stores the refresh token and
expiry next to the token. The Connection controller, and only it, renews the
token with the app's refresh grant ahead of the expiry, writes the new pair
back and records the expiry on `status.credentialExpiresAt`; everything else
reads the Secret.

### Create a GitHub App

**Connections → Use a GitHub App** creates an App with GitHub's App manifest
flow, in a popup, and needs no configuration: the App belongs to the account or
organization of the person who confirms it, not to the platform.

1. The page posts the manifest (`portal/src/githubApp.ts`: the name, the
   permissions, the addresses below) to GitHub, which asks the person to
   confirm the App.
2. GitHub sends the popup to `github-app-created`, an object of the `ui`
   resource like the sign-in's. It exchanges the one-time code for the App's ID
   and private key and answers a page that holds them as inert JSON. The page
   that opened the popup reads them, checks the state, and moves the popup on
   to the App's install page.
3. After the install GitHub sends the popup to `github-app-installed`, with the
   installation's ID.
4. The person reviews the connection and creates it: a Connection of
   `type: github-app` and a Secret with `appID`, `installationID` and
   `privateKey`, written as the signed-in user.

The server keeps nothing between the steps. The private key is only in the page
until the connection is created; if the page is closed first, generate a new key
on GitHub and use **I already have an App**, which takes the three values by
hand. One installation is one Connection, and its owner must be the account the
App is installed on. The App has no webhook. The flow is for github.com only; an
App on GitHub Enterprise Server is entered by hand.

The shared components are the console's (`portal/src/portalkit`), imported
from source. The pages are those of the earlier code provider: connections,
repositories with their deploy keys, collaborators and packages, and the two
creation flows.

## Verbs

Every verb is a `"<resource>/<verb>"` entry of the APIExport with virtual
storage: a caller addresses it in kcp like any kube path,

```
POST /clusters/{cluster}/apis/code.railgrid.ai/v1alpha1/repositories/{name}/branch-list
```

kcp authenticates them, authorizes `create` on the subresource with the
workspace's RBAC, and forwards the request to the server. The body is
`{"input": {...}}` and the answer carries exactly one of `result` or `error`
(`virtual-workspaces/actions/wire.go`). Every repository input names `repository` (owner/name),
`repositoryUID` and `connectionUID`: the objects the caller looked at, which
the server pins against its own read before opening any credential.

On `repositories`: `branch-list`, `branch-head`, `find-pull-request`,
`pull-request`, `pull-request-list`, `create-pull-request`, `feedback`, `comment-list`,
`prepare-snapshot`, `publish-snapshot`, `stage-snapshot`, `commit`,
`stage-commit-bundle`, `checkout`, `mint-clone-token`. On `connections`:
`mint-registry-token`, `repository-list`. On `pullrequests`: `submit-review`, `upsert-comment`,
`ready`. What each does is in `virtual-workspaces/actions/`; `verbs_test.go`
keeps this list and the APIExport together.

`pull-request-list` lists the repository's open pull requests, newest
first, 50 a page. The answer is shaped like a Kubernetes list,
`{metadata: {continue}, items}`: `metadata.continue`, when set, is sent back
as the input's `continue` for the next page; `base` narrows to one base
branch. Each entry is what `pull-request` answers, with
the `title` and the `author` the forge shows and without `merged` and
`mergeableState`, which only a read of the one pull request computes. Pull
requests from forks are listed too: `headRepository` differs from
`repository`.

A PullRequest adopts an existing pull request with `spec.number`. When its
head branch is in another repository (a fork), `spec.headRepository` names
that repository as owner/name, and the PullRequest is observe-and-review
only: Code reads its head, state, checks and conversation and posts the
reviews and comments asked for, and never moves the branch or writes the
title and body (`desiredHead` and `publication` are refused, and the field
does not change). Without `headRepository` a fork's pull request is not
adopted, so nothing that pushes takes a fork's branch for its own. The
`ready` verb still refuses a fork's pull request.

`repository-list` is what the Connection's credential reaches on the git host,
whether or not it is imported: a GitHub App's installation answers what it was
granted, a token everything its account can see. Its input is `connectionUID`
and `continue`, and the answer is shaped like a Kubernetes list. The import page
offers it as a checklist.

`submit-review` and `upsert-comment` do not write the forge: they record the
review or comment on the PullRequest (`spec.reviewRequests`,
`spec.managedComments`) and wait for the PullRequest controller, which claims
each write in the status before making it and settles it there
(`status.reviewOperations`, `status.commentOperations`). A retry with the same
key waits on the same write. Editing a pull request's title or body, or
commenting, is the PullRequest's spec, not a repository verb.

## The server

The add-on's server is a kcp virtual-workspace root API server, the same kind
the hub serves its own virtual workspaces from (`../sdk/virtualworkspace`). It
serves one virtual workspace, `code`, at
`/clusters/<cluster>/apis/code.railgrid.ai/...`: the verbs, the `mcp` resource
and the `ui` resource, all forwarded by kcp and all decided about by the chain,
in the workspace (below). Nothing else is served but the API server's own
`/healthz`, `/livez` and `/readyz`, where readiness includes the virtual
workspace's: whether the export's virtual workspace answers and the
reconcilers are watching.

It serves plain HTTP, for an address reached only by kcp and the add-on's own
clients over a trusted network; with `RAILGRID_CODE_TLS_CERT_FILE` and
`RAILGRID_CODE_TLS_KEY_FILE` it serves TLS.

## Who may use a verb

What kcp forwards goes through the API server's handler chain before the
add-on sees it, like a request to any Kubernetes API server. Nothing about a
request is believed because of where it came from. The chain asks kcp, in the workspace the request is for:

- who the request's bearer is (a TokenReview). kcp forwards a caller's own
  bearer; when it has none to forward (a browser hands its token to kcp as a
  WebSocket subprotocol) kcp presents its own credential and names the caller
  in `X-Remote-User`, `X-Remote-Group` and `X-Remote-Extra-*`, which are
  believed from kcp (`system:masters`) and from nobody else;
- whether they may use the verb, and may read the object it is on (two
  SubjectAccessReviews), or, for the `mcp` resource, whether they may use it,
  or, for a file of the `ui` resource, whether they may `get` it.

A caller who may not is refused with 403 before anything looks at the object,
so the answer says nothing about whether it exists; one who may, on an object
that is not there, gets 404. Answers are reused for ten seconds. After the
gate the add-on acts as itself, through its export's virtual workspace; the
`mcp` resource's tools act as the caller instead, with the bearer they came
with.

## MCP

The workspace's `mcp` resource is the add-on's MCP endpoint:

```
POST /clusters/{cluster}/apis/code.railgrid.ai/v1alpha1/mcp
```

kcp authorizes it as `create` on `mcp` and forwards it. Its tools act **as the
caller**, with the bearer kcp forwarded: `list_connections`,
`list_repositories`, `create_connection`, `create_repository`,
`delete_repository`, `commit_files`, `checkout_repository`, `build_status`,
`rebuild`, `add_deploy_key`, `add_collaborator`, `remove_collaborator`. The
hub's MCP endpoint for a workspace folds them in as `code__<tool>`.

## Configuration (`serve`)

| Variable | Meaning |
|----------|---------|
| `RAILGRID_PROVIDER_KUBECONFIG` | the kubeconfig `init --write-kubeconfig` wrote |
| `RAILGRID_CONSOLE_URL` | the console's public address |
| `PORT` | listen port (8083). kcp forwards the verbs, `mcp` and `ui` to `/clusters/` |
| `GITHUB_OAUTH_CLIENT_ID`, `GITHUB_OAUTH_CLIENT_SECRET` | turn "Connect with GitHub" on: a GitHub OAuth App's |
| `GITHUB_OAUTH_REDIRECT_URL` | the callback registered on the OAuth App; by default `RAILGRID_CONSOLE_URL` + `/addons/code/oauth-callback` |
| `GITHUB_OAUTH_SCOPES` | scopes the flow asks for (default: repo, workflow, delete_repo, read:org, admin:public_key, read:packages) |
| `RAILGRID_CODE_TLS_CERT_FILE`, `RAILGRID_CODE_TLS_KEY_FILE` | serve TLS with this certificate instead of plain HTTP |
| `RAILGRID_METRICS_LISTEN` | Prometheus listener |
| `CODE_BUNDLE_STORE` | `file` (default, one replica) or `s3` for the transient stores |
| `CODE_COMMIT_BUNDLE_DIR` | where the `file` store keeps bundles and staged snapshots |
| `CODE_S3_ENDPOINT`, `CODE_S3_BUCKET`, `CODE_S3_REGION`, `CODE_S3_PREFIX`, `CODE_S3_USE_SSL`, `CODE_S3_ACCESS_KEY_ID`, `CODE_S3_SECRET_ACCESS_KEY` | the `s3` store |

## What it does in a workspace that binds it

The export claims:

- `secrets`, limited to objects labelled `railgrid.ai/owner: code`: a
  Connection's credential (written by the pages, read by the reconcilers) and
  a DeployKey's generated private key (written by the reconciler, owned by the
  DeployKey).
- `tokenreviews`, `subjectaccessreviews`: authenticating and authorizing every
  caller of a verb, of `mcp` and of `ui`.

## Changing the API

`make codegen` regenerates deepcopy, the `EndpointSlice` CRD and the
APIResourceSchemas from `apis/v1alpha1`, and updates the schema names in
`assets/kcp/apiexport.yaml`. That file is otherwise hand-written: it is where
the permission claims and the verbs are declared. A verb needs an entry there,
a request kind in `apis/v1alpha1/subresources.go`, and a row in
`virtual-workspaces/actions/server.go`'s table.

## Not here yet

Taken out of the earlier code provider until there is something to run them
against:

- The **command line**: `railgrid commit` and the repository commands.
- Packaging: a Helm chart and self-hosting by an organization.
- Metering of repositories.
- The dashboard tile on the console's workspace overview.
- The catalogue metadata of each verb (schemas, risk, consent) the provider's
  CatalogEntry carried; limits are constants in `virtual-workspaces/actions/server.go`.
