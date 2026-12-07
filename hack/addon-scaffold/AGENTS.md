# Rules for coding agents working in this repository

This repository is a **railgrid add-on**: an API of its own (Kubernetes-style
kinds) that workspaces of a railgrid organization bind, served by this one Go
binary. It was generated from the quickstart add-on of
`github.com/railgrid/railgrid` ({{RAILGRID_VERSION}}) and is built on its SDK,
`github.com/railgrid/railgrid/pkg/addons/sdk/addon`. Your job is usually to
turn the example kind, `Greeting`, into the add-on the user wants.

## Layout

| Path | What it is |
|------|------------|
| `main.go` | The add-on as one `addon.Addon` value: name, API group and version, embedded CRDs, verbs, reconcilers, catalog text, claims. `addon.Main` turns it into the binary. |
| `apis/v1alpha1/` | The Go types with kubebuilder markers. `zz_generated.deepcopy.go` is generated. |
| `crds/` | One CustomResourceDefinition per kind, generated from the types and embedded into the binary. |
| `controllers/` | The reconcilers. |
| `tools.go` | The add-on's MCP tools, when it has any. |

Never hand-edit `crds/` or `zz_generated.deepcopy.go`: change the types and
run `make generate`. Never write kcp `APIResourceSchema`s or `APIExport`s:
`init` writes them from `crds/` every time it runs.

## First: rename

The scaffold still carries the quickstart's names. Change all of them before
anything else:

1. **API group**: `GroupName` in `apis/v1alpha1/groupversion_info.go` and the
   `+groupName=` marker in `apis/v1alpha1/doc.go`. Use a DNS name the user
   owns (e.g. `widgets.example.com`). Never ship `quickstart.railgrid.ai`:
   it belongs to the platform's own quickstart add-on.
2. **Add-on name**: `Name: "quickstart"` in `main.go`, a DNS label. It names the
   logs, the server's identity and the leader-election Lease.
3. **Catalog text**: `Spec.Description` in `main.go`.
4. **Module path**, if the repository is not `{{MODULE}}`:
   `go mod edit -module <new>`, then replace `{{MODULE}}` in every import.
5. `make generate`. It deletes `crds/` and writes it again, so the old
   group's CRD file goes away.

## Add a kind

1. Add `apis/v1alpha1/types_<kind>.go` with `+kubebuilder:object:root=true`,
   `+kubebuilder:subresource:status` and a `Spec`/`Status` pair; copy
   `types_greeting.go`.
2. Register it and its list in `addKnownTypes` (`groupversion_info.go`).
3. `make generate`. Every file in `crds/` is exported; nothing else is needed.

## Add a verb

A verb is an action on one object:
`POST /clusters/<workspace>/apis/<group>/<version>/<resource>/<name>/<verb>`.

1. **Verbs are served only on cluster-scoped kinds**
   (`+kubebuilder:resource:scope=Cluster`).
2. Add `addon.Verb{Resource: "<plural>", Name: "<verb>", Handle: fn}` to `Verbs`
   in `main.go`. See `greet` in `main.go`.
3. In the handler: `addon.Input(r, &in)` decodes the body `{"input": ...}`;
   answer with `addon.Result(w, v)` or `addon.Fail(w, status, code, message)`.
   `call.Name` is the object, `call.Caller` who called, and `call.Workspace` a
   client of the caller's workspace **acting as the add-on**. kcp has already
   checked that the caller may use the verb and read the object.
4. Verbs need `--url`/`RAILGRID_ADDON_URL` and the TLS variables below:
   kcp forwards the calls to the add-on's server.

## Add an MCP tool

`Tools` in `main.go` (`addon.Tool`, see `tools.go`) are the add-on's MCP
endpoint in every workspace that binds it; the hub folds them into the
workspace's MCP endpoint as `<binding>__<tool>`. A tool runs as the add-on,
and kcp only checked that the caller may reach the endpoint: **ask kcp first**
whether the caller may do what the tool is about to do (`call.Allowed`, as
`may` in `tools.go` does).

## Add a reconciler

Add `func(mcmanager.Manager) error` to `Controllers` in `main.go`; copy
`controllers/greeting.go`. The manager engages every workspace that bound the
add-on (multicluster-runtime): take the workspace from `req.ClusterName` with
`mgr.GetCluster`, never from configuration. Reconcilers run on one replica at a
time (leader election, handled by the SDK).

## Rules

1. **Reconcilers, not loops.** No tickers or `for { sleep }` over objects, no
   goroutines or in-memory queues that own state. A change in one object that
   affects another is a watch (`Watches` with a mapping function), not a
   requeue. `RequeueAfter` only paces polling of an external system that
   cannot be watched, or backs off a failed call.
2. **State lives in `status`.** Every durable fact (progress, external IDs,
   last error) is a field on the object. Never process memory, local files or
   a ConfigMap of the add-on's own. Reconcile idempotently: compare first,
   write `status` only on change, set `observedGeneration` and a `Ready`
   condition.
3. **The add-on acts as itself in bound workspaces.** It never holds a
   caller's credential. It can reach its own kinds there and what it claims,
   nothing else. Anything more (e.g. `Secrets` with a label, another add-on's
   kinds) is declared: `Claims` (`install.Claim`; a claim on core `secrets` must
   set `MatchLabels`) or `Spec.Requires` for another add-on. Ask for the
   least that works.
4. **Serve verbs, nothing else.** The SDK serves only the declared verbs; do
   not add HTTP routes or a REST API. Lists, creates and updates are the
   kinds themselves, through kcp.
5. **No manifests.** Do not write Kubernetes manifests to install the API:
   `init` installs it.
6. Keep `make verify-generate vet test build` passing; CI runs exactly these.

## Environment

| Variable | Meaning |
|----------|---------|
| `RAILGRID_ADDON_KUBECONFIG` | Kubeconfig of the add-on's identity in its add-on workspace (`KUBECONFIG` if unset). |
| `RAILGRID_ADDON_URL` | Address kcp reaches this server at; same as `--url`. Required when there are verbs. |
| `RAILGRID_ADDON_TLS_CERT_FILE`, `RAILGRID_ADDON_TLS_KEY_FILE` | The server's certificate, one kcp trusts. |
| `RAILGRID_ADDON_KCP_CLIENT_CA_FILE` | CA of the client certificate kcp presents. Without it and the certificate, no forwarded call is served. |
| `PORT` | Port the server listens on; 8080 if unset. |
| `RAILGRID_METRICS_LISTEN` | Metrics address; `:9090` if unset, empty disables. |

## Run it

`bin/addon` has three subcommands:

- `init --url URL [--write-kubeconfig FILE]`: installs the API into the add-on
  workspace (schemas and APIExport generated from `crds/`, the address kcp
  forwards verbs to, and the `Addon` object that offers it to the
  organization's workspaces). Run once with the author's own kubeconfig;
  `--write-kubeconfig` writes the kubeconfig of the identity the server runs as.
- `serve`: serves the verbs and runs the reconcilers.
- `run --url URL`: `init`, then `serve`. This is what the container runs, with
  the server's kubeconfig, every time it starts: a new image is a new version
  of the API.

```sh
make build
RAILGRID_ADDON_KUBECONFIG=author.kubeconfig bin/addon init --url "$URL" --write-kubeconfig server.kubeconfig
RAILGRID_ADDON_KUBECONFIG=server.kubeconfig RAILGRID_ADDON_URL="$URL" \
  RAILGRID_ADDON_TLS_CERT_FILE=tls.crt RAILGRID_ADDON_TLS_KEY_FILE=tls.key \
  RAILGRID_ADDON_KCP_CLIENT_CA_FILE=kcp-client-ca.crt bin/addon run
```

`author.kubeconfig` points at `<hub>/clusters/<add-on workspace>` with a
credential holding the authors' role there. A workspace that binds the add-on
then gets its kinds; creating an object makes the reconciler write its status.
