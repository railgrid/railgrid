## Run it yourself

`bin/addon` has three subcommands:

- `init --url URL [--write-kubeconfig FILE]`: installs the API into the add-on
  workspace (schemas and APIExport generated from `crds/`, the address kcp
  forwards verbs to, and the `Addon` object that offers it to the
  organization's workspaces). Run once with the author's own kubeconfig;
  `--write-kubeconfig` writes the kubeconfig of the identity the server runs as.
- `serve`: serves the verbs, the tools and the pages, and runs the reconcilers.
- `run --url URL`: `init`, then `serve`. This is what the container runs, with
  the server's kubeconfig, every time it starts: a new image is a new version
  of the API.

```sh
make build   # the pages first (needs node and npm), then the binary
RAILGRID_ADDON_KUBECONFIG=author.kubeconfig bin/addon init --url "$URL" --write-kubeconfig server.kubeconfig
RAILGRID_ADDON_KUBECONFIG=server.kubeconfig RAILGRID_ADDON_URL="$URL" \
  RAILGRID_ADDON_TLS_CERT_FILE=tls.crt RAILGRID_ADDON_TLS_KEY_FILE=tls.key \
  RAILGRID_ADDON_KCP_CLIENT_CA_FILE=kcp-client-ca.crt bin/addon run
```
