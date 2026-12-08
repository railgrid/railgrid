# railgrid add-on scaffold, with a database

A starting point for a [railgrid](https://github.com/railgrid/railgrid)
add-on that keeps data of its own in Postgres: an API of your own that
workspaces of a railgrid organization bind, served by one Go binary. It ships
one example kind, `Guestbook` (the book, an object in kcp), whose entries are
rows of the add-on's database: a migration that makes the table, a verb that
signs a book (`sign`) and one that reads its entries a page at a time
(`entries`), a reconciler that keeps the book's status and deletes its rows
with it, MCP tools, and pages in the railgrid console (`portal/`: the books,
one book with its entries and a form to sign it, a create form).

This repository is generated from the guestbook add-on in
`github.com/railgrid/railgrid` (`pkg/addons/quickstart-database`,
{{RAILGRID_VERSION}}, commit `{{SOURCE_COMMIT}}`), the scaffold's `database`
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

Then rename it: API group, add-on name, module path, the table.
[AGENTS.md](AGENTS.md) lists exactly where, what belongs in a kind and what
in the database, how to add a migration and how every statement stays in its
workspace. It is written for coding agents and is the reference for people
too.

## Run

You need an add-on workspace on a railgrid hub (an organization asks the hub
for one), a kubeconfig addressing it (`<hub>/clusters/<workspace>`) as one
of its authors, and a Postgres.

```sh
RAILGRID_ADDON_KUBECONFIG=author.kubeconfig bin/addon init --url "$URL" --write-kubeconfig server.kubeconfig
RAILGRID_ADDON_KUBECONFIG=server.kubeconfig RAILGRID_ADDON_DATABASE_URL="$DATABASE" bin/addon run --url "$URL"
```

`init` installs the API (generated from `crds/`) and offers the add-on to the
organization's workspaces; `run` installs again, applies the migrations and
serves. `$URL` is where kcp reaches the server; serving also needs
`RAILGRID_ADDON_TLS_CERT_FILE`, `RAILGRID_ADDON_TLS_KEY_FILE` and
`RAILGRID_ADDON_KCP_CLIENT_CA_FILE` (see AGENTS.md). On railgrid, the "Add-on
with a database" Template runs it with a database of its own.

## Image

`make image` builds the container locally. CI (`.github/workflows/build.yaml`)
runs the checks against a Postgres service and pushes
`ghcr.io/<owner>/<repo>/addon` tagged `sha-<commit>` and `latest` on `main`,
and `<tag>` on `v*` tags. The image runs `addon run`.

## Dependencies

`go.mod` requires `github.com/railgrid/railgrid` and repeats its `replace`
directives (railgrid builds on forks of kcp and Kubernetes; a dependency's
replaces do not apply to the module that requires it). The database driver
is `github.com/lib/pq`, through the SDK. Upgrade by taking the `go.mod` of a
newer scaffold release, not by `go get -u`.
