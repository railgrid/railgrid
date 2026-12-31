# railgrid add-on scaffold

A starting point for a [railgrid](https://github.com/railgrid/railgrid)
add-on: an API of your own that workspaces of a railgrid organization bind,
served by one Go binary. It ships one example kind, `Greeting`, a reconciler
that writes its status, a verb, `greet`, MCP tools, pages in the railgrid
console (`portal/`: a list, a detail page with the verb and passive view state
for the workspace assistant, a create form), and whatever else the quickstart add-on
demonstrates at this release (see `main.go`).

This repository is generated from the quickstart add-on in
`github.com/railgrid/railgrid` (`pkg/addons/quickstart`, {{RAILGRID_VERSION}},
commit `{{SOURCE_COMMIT}}`) on every railgrid release. Do not send changes
here; change the quickstart add-on there. Copy this repository (or seed a
project from it) to start your own add-on.

## Start

```sh
make generate   # deepcopy + CRDs from apis/ (installs controller-gen {{CONTROLLER_GEN_VERSION}} into bin/)
make build      # the pages (portal/dist/main.js, needs node 22 and npm), then bin/addon embedding them
make test       # the pages' tests and go test
```

`go build ./...` works without node too: the binary then embeds no pages
(`portal/dist` holds only `.gitkeep` until `make portal` builds it), and the
add-on is offered without them. `portal/src/portalkit`, `portal/src/addons`
and `portal/src/lib` are copies of the railgrid console's source the pages
import: vendored, not to be edited.

Then rename it: API group, add-on name, module path.
[AGENTS.md](AGENTS.md) lists exactly where, how to add kinds, verbs and
reconcilers, and the rules an add-on follows. It is written for coding agents
and is the reference for people too.

## Run

You need an add-on workspace on a railgrid hub (an organization asks the hub
for one) and a kubeconfig addressing it (`<hub>/clusters/<workspace>`) as one
of its authors.

```sh
RAILGRID_ADDON_KUBECONFIG=author.kubeconfig bin/addon init --url "$URL" --write-kubeconfig server.kubeconfig
RAILGRID_ADDON_KUBECONFIG=server.kubeconfig bin/addon run --url "$URL"
```

`init` installs the API (generated from `crds/`) and offers the add-on to the
organization's workspaces; `run` installs again and serves the verbs and
reconcilers. `$URL` is where kcp reaches the server; serving verbs also needs
`RAILGRID_ADDON_TLS_CERT_FILE`, `RAILGRID_ADDON_TLS_KEY_FILE` and
`RAILGRID_ADDON_KCP_CLIENT_CA_FILE` (see AGENTS.md).

## Image

`make image` builds the container locally. CI (`.github/workflows/build.yaml`)
pushes `ghcr.io/<owner>/<repo>/addon` tagged `sha-<commit>` and `latest` on
`main`, and `<tag>` on `v*` tags. The image runs `addon run` by default; its
entrypoint is the binary alone, so the railgrid operator runs `addon init` and
`addon serve` from the same image.

## Dependencies

`go.mod` requires `github.com/railgrid/railgrid` and repeats its `replace`
directives (railgrid builds on forks of kcp and Kubernetes; a dependency's
replaces do not apply to the module that requires it). Upgrade by taking the
`go.mod` of a newer scaffold release, not by `go get -u`.
