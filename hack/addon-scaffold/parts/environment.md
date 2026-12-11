## Environment

| Variable | Meaning |
|----------|---------|
| `RAILGRID_ADDON_KUBECONFIG` | Kubeconfig of the add-on's identity in its add-on workspace (`KUBECONFIG` if unset). |
| `RAILGRID_ADDON_URL` | Address kcp reaches this server at; same as `--url`. Required when kcp forwards calls to the server (verbs, endpoints, MCP tools including generated read tools, or pages). |
| `RAILGRID_ADDON_TLS_CERT_FILE`, `RAILGRID_ADDON_TLS_KEY_FILE` | The server's certificate, one kcp trusts. |
| `RAILGRID_ADDON_KCP_CLIENT_CA_FILE` | CA of the client certificate kcp presents. Without it and the certificate, no forwarded call is served. |
| `PORT` | Port the server listens on; 8080 if unset. |
| `RAILGRID_METRICS_LISTEN` | Metrics address; `:9090` if unset, empty disables. |
| `RAILGRID_ADDON_UI_DIR` | Development: serve the pages from this directory (`portal/dist`), read on every request, instead of the copy in the binary. |
