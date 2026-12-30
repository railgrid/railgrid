# Access: addresses, tokens, organizations, add-ons, MCP

## Addresses

Everything is served on the **API address**, the one `railgrid login --server`
takes. The console is a web page on an address of its own and serves no API.

| Path on the API address | What |
|---|---|
| `/clusters/<cluster>` | a workspace, or a cluster-scoped API of it: what kubectl talks to |
| `/services/mcp/clusters/<cluster>/mcp` | the workspace's MCP endpoint |
| `/services/tenancy` | your organizations |
| `/services/tenancy/clusters/<org>` | an organization's workspaces |
| `/services/tenancy/clusters/<org>:<workspace>` | a workspace's tokens |
| `/services/extensions/clusters/<org>:<workspace>` | the add-on catalog, and what is enabled |

`<org>` and `<workspace>` are IDs (UUIDs), never display names. `<cluster>` is
another ID, the workspace's kcp cluster. All three can be read from the
session:

```bash
CTX="kubectl --context railgrid"
SERVER=$($CTX config view --minify -o jsonpath='{.clusters[0].cluster.server}')
API=${SERVER%%/clusters/*}; CLUSTER=${SERVER##*/}

$CTX --server "$API/services/tenancy" get organizations.tenants.railgrid.ai
ORG=<id>
$CTX --server "$API/services/tenancy/clusters/$ORG" get workspaces.tenants.railgrid.ai   # the CLUSTER column is <cluster>
WS=<id>
```

A verb on an object is a path below the object:
`/clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>`.

## Enabling an add-on

```bash
$CTX --server "$API/services/extensions/clusters/$ORG:$WS" get addons.extensions.railgrid.ai          # the catalog
$CTX --server "$API/services/extensions/clusters/$ORG:$WS" get addonbindings.extensions.railgrid.ai   # what is enabled
$CTX --server "$API/services/extensions/clusters/$ORG:$WS" create -f - <<'YAML'
apiVersion: extensions.railgrid.ai/v1alpha1
kind: AddonBinding
metadata: {name: infrastructure}
YAML
```

Only a workspace admin can enable one. It accepts the permissions the add-on
asks for in the workspace, so ask the user first. An add-on that requires
others is refused until they are enabled (`… requires …; bind that first`):
`agents` requires `ai` and `edges`. Its kinds are served once the binding's
phase is `Bound`.

## Tokens

- **Your session.** After a browser or device sign-in, kubectl fetches a
  short-lived token by itself. It carries everything you may do.
- **A workspace Token**, for an MCP client or a machine. It does not expire,
  is revoked by deleting it, and holds the workspace's tools role rather than
  your own permissions: what any member may do with the bound add-ons, and
  nothing an add-on grants only to you or only to admins. The bearer is shown once, in the answer to creating it.

```bash
TOKEN=$($CTX --server "$API/services/tenancy/clusters/$ORG:$WS" create -o jsonpath='{.status.token}' -f - <<'YAML'
apiVersion: tenants.railgrid.ai/v1alpha1
kind: Token
metadata:
  name: laptop-claude
spec:
  description: Claude Code on my laptop
YAML
)
$CTX --server "$API/services/tenancy/clusters/$ORG:$WS" get tokens.tenants.railgrid.ai
$CTX --server "$API/services/tenancy/clusters/$ORG:$WS" delete tokens.tenants.railgrid.ai laptop-claude
```

Do not print a token or write it into a repository.

## Connecting an MCP client

```bash
URL="$API/services/mcp/clusters/$CLUSTER/mcp"

claude mcp add --transport http railgrid "$URL" -H "Authorization: Bearer $TOKEN"

export RAILGRID_MCP_TOKEN="$TOKEN"          # Codex reads it at every start
codex mcp add railgrid --url "$URL" --bearer-token-env-var RAILGRID_MCP_TOKEN
```

Any other client takes the same URL and `Authorization` header. The connection
belongs to one workspace: `railgrid use` does not move it. Restart the client's
session to pick up the tools.

## MCP from a shell

The endpoint holds no session, so a tool call is one request. It answers as a
server-sent event.

```bash
# After a browser or device sign-in. With a workspace Token, set TOKEN to that instead.
TOKEN=$(railgrid get-token --server "$API" | jq -r .status.token)

rpc() {
  curl -sS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' "$API/services/mcp/clusters/$CLUSTER/mcp" -d "$1" |
    sed -n 's/^data: *//p'
}
rpc '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}' | jq -r '.result.tools[].name'
rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"edges__list_edges","arguments":{}}}' | jq .result
```

On a local installation the certificate is not publicly trusted. The session's
context has its CA, so give curl that rather than `-k`:

```bash
CA=$(mktemp)
$CTX config view --minify --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | openssl base64 -d -A > "$CA"
# then: curl --cacert "$CA" …
```

An empty file means the context names a CA file (`certificate-authority`) or
skips verification. Node clients such as Claude Code read a CA file from
`NODE_EXTRA_CA_CERTS`.

A tool that failed answers with `result.isError: true` and the reason in
`result.content[0].text`. The session's token is short-lived, so read it again
in each new shell call.
