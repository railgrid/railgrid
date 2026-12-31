import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'mcpApi.ts'), 'utf8')
const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', 'TENANCY_API', outputText)(mod, mod.exports, '/services/tenancy')
const {
  mcpEndpointURL, snippet, tokensURL, tokenRow, createTokenRequest, TOKEN_NAME_PATTERN, parseJSONRPC,
  groupTools, jsonRPC, WORKSPACE_RESOURCE_URI, parseWorkspaceAddons, countUnreachableAddons, readWorkspaceAddons,
} = mod.exports

test('the endpoint is the workspace cluster on the hub', () => {
  assert.equal(mcpEndpointURL('https://kcp.example/', '2r4g6075o2pp5mr3'), 'https://kcp.example/services/mcp/clusters/2r4g6075o2pp5mr3/mcp')
})

test('snippets carry the endpoint and the bearer, per client', () => {
  const url = 'https://kcp.example/services/mcp/clusters/c/mcp'
  assert.equal(snippet('claude-code', url, 'tok'), `claude mcp add --transport http railgrid '${url}' \\\n  -H 'Authorization: Bearer tok'`)
  assert.deepEqual(JSON.parse(snippet('claude-desktop', url, 'tok', 'team')), { mcpServers: { team: { url, headers: { Authorization: 'Bearer tok' } } } })
  assert.match(snippet('codex', url, "to'k"), /export RAILGRID_MCP_TOKEN='to'\\''k'\ncodex mcp add railgrid/)
})

test('a request is one JSON-RPC call, and the answer may arrive as an event', () => {
  const body = JSON.parse(jsonRPC('tools/list').body)
  assert.deepEqual(body, { jsonrpc: '2.0', id: 1, method: 'tools/list', params: {} })
  assert.deepEqual(parseJSONRPC('{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}'), { tools: [] })
  assert.deepEqual(parseJSONRPC('event: message\ndata: {"jsonrpc":"2.0","id":1,"result":{"ok":true}}\n\n'), { ok: true })
  assert.throws(() => parseJSONRPC('{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"nope"}}'), /nope/)
})

test('tools group by the add-on in their name', () => {
  const groups = groupTools([
    { name: 'edges__pods_list' }, { name: 'acme__ticket' }, { name: 'edges__list_edges', title: 'List edges' }, { name: 'bare' },
  ])
  assert.deepEqual(groups.map((g) => [g.addon, g.tools.map((t) => t.name)]), [['', ['bare']], ['acme', ['ticket']], ['edges', ['list_edges', 'pods_list']]])
  assert.equal(groups[2].tools[0].title, 'List edges')
})

test('tokens are a workspace resource of the tenancy API', () => {
  assert.equal(tokensURL('org', 'ws'), '/services/tenancy/clusters/org:ws/apis/tenants.railgrid.ai/v1alpha1/tokens')
  assert.equal(tokensURL('org', 'ws', 'ci bot'), '/services/tenancy/clusters/org:ws/apis/tenants.railgrid.ai/v1alpha1/tokens/ci%20bot')
  const body = JSON.parse(createTokenRequest('ci', 'nightly').body)
  assert.deepEqual(body, { apiVersion: 'tenants.railgrid.ai/v1alpha1', kind: 'Token', metadata: { name: 'ci' }, spec: { description: 'nightly' } })
  assert.deepEqual(JSON.parse(createTokenRequest('ci', '').body).spec, {})
})

test('a row reads the object, and the bearer only when it is there', () => {
  assert.deepEqual(tokenRow({ metadata: { name: 'ci', creationTimestamp: 't' }, spec: { description: 'd' }, status: { identity: 'system:serviceaccount:default:ci', createdBy: 'u', token: 'secret' } }),
    { name: 'ci', description: 'd', identity: 'system:serviceaccount:default:ci', createdBy: 'u', createdAt: 't', token: 'secret' })
  assert.equal(tokenRow({}).token, '')
})

test('a token name is a DNS label', () => {
  assert.ok(TOKEN_NAME_PATTERN.test('claude-laptop'))
  assert.ok(!TOKEN_NAME_PATTERN.test('Claude'))
  assert.ok(!TOKEN_NAME_PATTERN.test('-x'))
})

test('parseWorkspaceAddons and countUnreachableAddons read railgrid://workspace results', () => {
  assert.deepEqual(parseWorkspaceAddons({}), [])
  assert.deepEqual(parseWorkspaceAddons({ contents: [{ text: '{}' }] }), [])
  const addons = parseWorkspaceAddons({
    contents: [{ text: JSON.stringify({ addons: [{ name: 'a', tools: 1 }, { name: 'b', tools: 0, error: 'down' }] }) }],
  })
  assert.equal(addons.length, 2)
  assert.equal(countUnreachableAddons(addons), 1)
  assert.equal(countUnreachableAddons([{ name: 'a', tools: 1 }]), 0)
})

test('readWorkspaceAddons supports JSON, SSE, signals, and HTTP error formatting', async () => {
  const calls = []
  const controller = new AbortController()
  const addons = await readWorkspaceAddons(
    'cluster-1',
    async (url, init) => {
      calls.push({ url, init })
      return new Response(
        `event: message\ndata: ${JSON.stringify({
          jsonrpc: '2.0',
          id: 1,
          result: { contents: [{ text: JSON.stringify({ addons: [{ name: 'edges', tools: 2 }] }) }] },
        })}\n\n`,
        { status: 200 },
      )
    },
    { signal: controller.signal },
  )
  assert.deepEqual(addons, [{ name: 'edges', tools: 2 }])
  assert.equal(calls[0].url, '/services/mcp/clusters/cluster-1/mcp')
  assert.deepEqual(JSON.parse(calls[0].init.body), {
    jsonrpc: '2.0',
    id: 1,
    method: 'resources/read',
    params: { uri: WORKSPACE_RESOURCE_URI },
  })
  assert.equal(calls[0].init.signal, controller.signal)

  await assert.rejects(
    () => readWorkspaceAddons('c1', async () => new Response('boom', { status: 503 })),
    /HTTP 503/,
  )
  await assert.rejects(
    () => readWorkspaceAddons(
      'c1',
      async () => new Response('boom', { status: 503 }),
      { statusMessage: async () => 'service unavailable' },
    ),
    /service unavailable/,
  )
})
