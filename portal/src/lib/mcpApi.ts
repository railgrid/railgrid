// The MCP service: one Model Context Protocol endpoint per workspace, on the
// hub, serving the tools of every add-on bound in it. An MCP client reaches
// it with a bearer: the signed-in user's own, or a Token of the workspace,
// which is a tenancy resource:
//
//   - endpoint:  /services/mcp/clusters/<cluster>/mcp
//   - tokens:    /services/tenancy/clusters/<org>:<ws>/apis/tenants.railgrid.ai/v1alpha1/tokens
//
// This module is the one place that knows those paths, the shapes of the
// snippets a person pastes into a client, and enough of the protocol to ask
// the endpoint what it serves.

import { TENANCY_API } from './constants'

// MCP_API is where the endpoints are mounted, on kcp's API origin (apiOrigin()).
export const MCP_API = '/services/mcp'

const TENANCY_GROUP = 'tenants.railgrid.ai'
const TENANCY_VERSION = `${TENANCY_GROUP}/v1alpha1`

// TOKEN_PLACEHOLDER stands in a snippet for a bearer the page does not show.
export const TOKEN_PLACEHOLDER = '<token>'

// mcpEndpointPath is the workspace's endpoint, relative to the hub.
export function mcpEndpointPath(cluster: string): string {
  return `${MCP_API}/clusters/${encodeURIComponent(cluster)}/mcp`
}

// mcpEndpointURL is the workspace's endpoint as a client dials it.
export function mcpEndpointURL(origin: string, cluster: string): string {
  return origin.replace(/\/+$/, '') + mcpEndpointPath(cluster)
}

// ===== client snippets =====

export type Client = 'claude-code' | 'claude-desktop' | 'codex'

export const clients: { id: Client; label: string }[] = [
  { id: 'claude-code', label: 'Claude Code' },
  { id: 'claude-desktop', label: 'Claude Desktop' },
  { id: 'codex', label: 'Codex' },
]

const codexTokenEnvVar = 'RAILGRID_MCP_TOKEN'

function shellQuote(v: string): string {
  return `'${v.replace(/'/g, `'\\''`)}'`
}

// snippet is what a person pastes to connect client to url as server name,
// with token as the bearer.
export function snippet(client: Client, url: string, token: string, name = 'railgrid'): string {
  if (client === 'claude-desktop') {
    return JSON.stringify({ mcpServers: { [name]: { url, headers: { Authorization: `Bearer ${token}` } } } }, null, 2)
  }
  if (client === 'codex') {
    return `export ${codexTokenEnvVar}=${shellQuote(token)}
codex mcp add ${name} \\
  --url ${shellQuote(url)} \\
  --bearer-token-env-var ${codexTokenEnvVar}`
  }
  return `claude mcp add --transport http ${name} ${shellQuote(url)} \\
  -H ${shellQuote(`Authorization: Bearer ${token}`)}`
}

// ===== asking the endpoint =====

export interface MCPTool {
  name: string
  title?: string
  description?: string
}

// jsonRPC is one request to the endpoint. The endpoint holds no session, so
// a request needs no initialize before it.
export function jsonRPC(method: string, params: unknown = {}): RequestInit {
  return {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params }),
  }
}

// parseJSONRPC reads the endpoint's answer, which is JSON or one
// server-sent event carrying it, and returns its result or throws its error.
export function parseJSONRPC<T>(body: string): T {
  let text = body.trim()
  if (!text.startsWith('{')) {
    const data = text.split('\n').filter((line) => line.startsWith('data:')).map((line) => line.slice(5).trim())
    text = data[data.length - 1] ?? ''
  }
  const message = JSON.parse(text) as { result?: T; error?: { message?: string } }
  if (message.error) throw new Error(message.error.message || 'the endpoint answered with an error')
  if (message.result === undefined) throw new Error('the endpoint answered without a result')
  return message.result
}

// WorkspaceAddon is one add-on as the endpoint's railgrid://workspace
// resource describes it.
export interface WorkspaceAddon {
  name: string
  export?: string
  endpoint?: string
  endpoints?: string[]
  error?: string
  tools: number
}

export const WORKSPACE_RESOURCE_URI = 'railgrid://workspace'

// parseWorkspaceAddons reads the add-on list out of a railgrid://workspace
// resources/read result.
export function parseWorkspaceAddons(resource: { contents?: { text?: string }[] }): WorkspaceAddon[] {
  const text = resource.contents?.[0]?.text
  if (!text) return []
  return (JSON.parse(text) as { addons?: WorkspaceAddon[] }).addons ?? []
}

// countUnreachableAddons counts add-ons reporting an endpoint error.
export function countUnreachableAddons(addons: readonly WorkspaceAddon[]): number {
  return addons.filter((addon) => Boolean(addon.error)).length
}

// readWorkspaceAddons queries the workspace MCP endpoint for its bound add-on
// inventory (railgrid://workspace).
export async function readWorkspaceAddons(
  cluster: string,
  fetchImpl: (input: string, init?: RequestInit) => Promise<Response>,
  options?: { signal?: AbortSignal; statusMessage?: (response: Response) => Promise<string> },
): Promise<WorkspaceAddon[]> {
  const init = jsonRPC('resources/read', { uri: WORKSPACE_RESOURCE_URI })
  const response = await fetchImpl(
    mcpEndpointPath(cluster),
    options?.signal ? { ...init, signal: options.signal } : init,
  )
  if (!response.ok) {
    const message = options?.statusMessage ? await options.statusMessage(response) : ''
    throw new Error(message || `HTTP ${response.status}`)
  }
  const resource = parseJSONRPC<{ contents?: { text?: string }[] }>(await response.text())
  return parseWorkspaceAddons(resource)
}

// AddonTools is the tools of one add-on, as the endpoint names them: the
// add-on's name, two underscores, the tool's own name.
export interface AddonTools {
  addon: string
  tools: MCPTool[]
}

export const TOOL_SEPARATOR = '__'

// groupTools sorts the endpoint's tools by add-on.
export function groupTools(tools: MCPTool[]): AddonTools[] {
  const groups = new Map<string, MCPTool[]>()
  for (const tool of tools) {
    const at = tool.name.indexOf(TOOL_SEPARATOR)
    const addon = at > 0 ? tool.name.slice(0, at) : ''
    const own = at > 0 ? tool.name.slice(at + TOOL_SEPARATOR.length) : tool.name
    const list = groups.get(addon) ?? []
    list.push({ ...tool, name: own })
    groups.set(addon, list)
  }
  return [...groups.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([addon, list]) => ({ addon, tools: list.sort((a, b) => a.name.localeCompare(b.name)) }))
}

// ===== tokens =====

export interface TokenObject {
  metadata?: { name?: string; creationTimestamp?: string }
  spec?: { description?: string }
  status?: { token?: string; identity?: string; createdBy?: string }
}

// TokenRow is one Token as the page shows it. token is set only on the
// object returned by creating it.
export interface TokenRow {
  name: string
  description: string
  identity: string
  createdBy: string
  createdAt: string
  token: string
}

export function tokenRow(obj: TokenObject): TokenRow {
  return {
    name: obj.metadata?.name ?? '',
    description: obj.spec?.description ?? '',
    identity: obj.status?.identity ?? '',
    createdBy: obj.status?.createdBy ?? '',
    createdAt: obj.metadata?.creationTimestamp ?? '',
    token: obj.status?.token ?? '',
  }
}

// tokensURL is a workspace's Token list, or one Token.
export function tokensURL(orgUUID: string, workspaceUUID: string, name?: string): string {
  const base = `${TENANCY_API}/clusters/${encodeURIComponent(orgUUID)}:${encodeURIComponent(workspaceUUID)}/apis/${TENANCY_VERSION}/tokens`
  return name ? `${base}/${encodeURIComponent(name)}` : base
}

// TOKEN_NAME_PATTERN is what names a Token: a DNS label, because it names the
// ServiceAccount behind it.
export const TOKEN_NAME_PATTERN = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/

// createTokenRequest is the request that creates a Token.
export function createTokenRequest(name: string, description: string): RequestInit {
  return {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      apiVersion: TENANCY_VERSION,
      kind: 'Token',
      metadata: { name },
      spec: description ? { description } : {},
    }),
  }
}
