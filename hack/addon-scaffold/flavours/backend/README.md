# railgrid add-on scaffold, with a backend, a controller and a database

A starting point for a [railgrid](https://github.com/railgrid/railgrid)
add-on with everything an add-on can have: an API of your own that
workspaces of a railgrid organization bind, a reconciler that derives data
from it into the add-on's Postgres, backend endpoints that answer questions
across the workspace from that data, MCP tools, and pages in the railgrid
console, all served by one Go binary through kcp. It ships one example kind,
`Rota` (an on-call rota: who takes turns, from when), whose shifts the
reconciler plans into the database whenever the rota changes; the endpoints
`shifts` and `on-call` (who is on call now, on every rota); the tools
`who_is_on_call` and `list_shifts`; and pages (`portal/`: who is on call now
and this week, the rotas, one rota with its planned shifts, a create form).

This repository is generated from the oncall add-on in
`github.com/railgrid/railgrid` (`pkg/addons/quickstart-backend`,
{{RAILGRID_VERSION}}, commit `{{SOURCE_COMMIT}}`), the scaffold's `backend`
flavour. Do not send changes here; change the add-on there. Copy this
repository (or seed a project from it) to start your own add-on.

## Start

```sh
make generate        # deepcopy + CRDs from apis/ (installs controller-gen {{CONTROLLER_GEN_VERSION}} into bin/)
make build           # the pages (portal/dist/main.js, needs node 22 and npm), then bin/addon embedding them
make test            # the pages' tests and go test (the database's tests are skipped without a Postgres)
make postgres        # a Postgres in Docker, for the database's tests and for running the add-on
make test-database   # go test with the database's tests, against it
```

Then rename it: API group, add-on name, module path, the table, the
endpoints. [AGENTS.md](AGENTS.md) lists exactly where, what belongs in a
kind, a row or an endpoint, how to add an endpoint and call it from a page,
and how every statement stays in its workspace. It is written for coding
agents and is the reference for people too.

## Run

You need an add-on workspace on a railgrid hub (an organization asks the hub
for one), a kubeconfig addressing it (`<hub>/clusters/<workspace>`) as one
of its authors, and a Postgres.

```sh
RAILGRID_ADDON_KUBECONFIG=author.kubeconfig bin/addon init --url "$URL" --write-kubeconfig server.kubeconfig
RAILGRID_ADDON_KUBECONFIG=server.kubeconfig RAILGRID_ADDON_DATABASE_URL="$DATABASE" bin/addon run --url "$URL"
```

`init` installs the API (generated from `crds/`, with the endpoints) and
offers the add-on to the organization's workspaces; `run` installs again,
applies the migrations and serves. `$URL` is where kcp reaches the server;
serving also needs `RAILGRID_ADDON_TLS_CERT_FILE`,
`RAILGRID_ADDON_TLS_KEY_FILE` and `RAILGRID_ADDON_KCP_CLIENT_CA_FILE` (see
AGENTS.md). On railgrid, the "Add-on with a backend" Template runs it with a
database of its own.

## Image

`make image` builds the container locally. CI (`.github/workflows/build.yaml`)
runs the checks against a Postgres service and pushes
`ghcr.io/<owner>/<repo>/addon` tagged `sha-<commit>` and `latest` on `main`,
and `<tag>` on `v*` tags. The image runs `addon run`.

## Dependencies

`go.mod` requires `github.com/railgrid/railgrid` and repeats its `replace`
directives (railgrid builds on forks of kcp and Kubernetes; a dependency's
replaces do not apply to the module that requires it). The database driver
is `github.com/lib/pq`. Upgrade by taking the `go.mod` of a newer scaffold
release, not by `go get -u`.
