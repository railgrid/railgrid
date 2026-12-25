# Prow CI (v2 branch)

Prow runs on the railgrid-dev cluster at https://prow-dev.railgrid.ai (log in
with GitHub, or pass a `railgrid-dev` OIDC bearer token; railgrid org members
only). Its deployment and configuration live in `railgrid/ops`
(`cicd/apps/railgrid-dev/prow/`). This branch owns its own job definitions and
what they run.

| File | What |
| ---- | ---- |
| `/.prow.yaml` | The jobs: name, trigger, image, resources. Read from the PR's own HEAD |
| `hack/ci/prow/job.sh` | What each job runs. One `case` per job, Makefile targets only |
| `/test/e2e/` | The end-to-end suite the `e2e` job runs |
| `/OWNERS` | Who can approve |

The CI image (`ghcr.io/railgrid/railgrid-ci`) is built from `main`
(`hack/ci/prow/image/`). Keep its Go version on this branch's `go.mod` `go`
line; a newer `go.mod` still works, the toolchain is downloaded on each run.

## Jobs

All of them are required and path-scoped in `/.prow.yaml`: Markdown-only PRs
start none, pure-frontend PRs skip Go jobs (`build` still runs when shared UI
kit or quickstart portals change, to run `verify-addon-scaffold`), and Go-only
PRs skip `portal`.

| Job | Runs | Locally |
| --- | ---- | ------- |
| `pull-railgrid-v2-build` | build, license headers, generated code, vet | `make build verify-boilerplate verify-codegen vet` |
| `pull-railgrid-v2-lint` | golangci-lint, e2e suite included | `make lint` |
| `pull-railgrid-v2-test` | Go unit tests with `-race` | `make test GOFLAGS=-race` |
| `pull-railgrid-v2-portal` | portal build and type check, hub with the portal embedded, portal unit tests | `make build-hub-portal test-portal` |
| `pull-railgrid-v2-e2e` | the end-to-end suite | `make e2e` |
| `pull-railgrid-v2-e2e-hosted` | the hosted add-ons' end-to-end tests with the hub running them in-process (`placement: Hub`) | `make e2e-hosted` |

## The e2e suite

`make e2e` builds the hub and runs `test/e2e` (build tag `e2e`, so `make test`
does not pick it up). The suite starts the hub binary with an embedded kcp in
a temporary directory, on ports the kernel picks, and drives it the way a
tenant does: through kcp's address with a static bearer token. It needs no
Docker and does not collide with a running `tilt up`.

It covers sign-in and the personal organization, a shared organization's
workspaces and members with what each can reach in kcp, the workspace
kubeconfig, and organization and account deletion. It also takes an add-on
from request to use: its workspace, publishing an APIExport through the
Addon, binding it into a team workspace and using its API there. It does not
cover OIDC sign-in (that needs Dex) or the portal in a browser.

On failure the test output ends with the tail of the hub log; in Prow the
whole log is the `hub.log` artifact.

`test/e2e/operator` (`make e2e-operator`) runs the operator on a kind cluster
and is not a Prow job: the jobs are not privileged and have no Docker. Run it
locally before changing the operator, its chart or the images.

## Fetching logs programmatically

Headless environments, CLIs, and agents can fetch Prow logs and artifacts
without completing the browser OAuth redirect flow by sending a `railgrid-dev`
OIDC ID token from `railgrid get-token`:

```bash
set -o pipefail
# Requires a prior: railgrid login --server https://api-dev.railgrid.ai
TOKEN=$(railgrid get-token --server https://api-dev.railgrid.ai | jq -er .status.token)
curl -fsS -H "Accept: application/json" -H "Authorization: Bearer $TOKEN" \
  "https://prow-dev.railgrid.ai/log?job=<job>&id=<id>"
```

The same `Authorization: Bearer $TOKEN` header also works for `/gcs/...`
artifacts (such as `hub.log`) and `/prowjobs.js`.

`-H "Accept: application/json"` makes invalid or expired tokens return `401` so
`curl -f` exits non-zero; with default `curl` (`Accept: */*`), oauth2-proxy
falls back to a `302` login redirect that `curl -f` treats as success.

## Working with it

| Comment on a PR | Effect |
| --------------- | ------ |
| `/test all` or `/test pull-railgrid-v2-build` | Run all jobs, or one |
| `/retest` | Re-run failed jobs |
| `/ok-to-test` | Org member: allow tests on a PR from outside the org |
| `/approve`, `/approve cancel` | Approver from `OWNERS`: add or remove `approved` |
| `/hold`, `/hold cancel` | Stop or resume merging |
| `/override pull-railgrid-v2-<job>` | Approver: waive one job on this PR |
