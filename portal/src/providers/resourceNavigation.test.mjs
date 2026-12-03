import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { createServer } from 'vite'
import { createMemoryHistory, createRouter } from 'vue-router'

const vite = await createServer({
  appType: 'custom', cacheDir: join(tmpdir(), 'railgrid-vite-resource-navigation'),
  configFile: false, optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false },
})
const { expectedObjectForPage, expectedObjectNotice, providerNavigatePath } = await vite.ssrLoadModule('/src/providers/resourceNavigation.ts')
const { isResourcePathTemplate, resolveResourceDestination, resourceRouteName, scopedPath, withAgentThreadOrigin, withExpectedUID } = await vite.ssrLoadModule('/src/portalkit/navigation.ts')
const { checkObjectIdentity, createKubeClient } = await vite.ssrLoadModule('/src/portalkit/kube.ts')
test.after(() => vite.close())
const fixtures = JSON.parse(await readFile(new URL('../../../test/fixtures/resource-route-path-templates.json', import.meta.url)))

test('PortalKit accepts the same resource path templates as the hub', () => {
  for (const path of fixtures.valid) assert.equal(isResourcePathTemplate(path), true, path)
  for (const path of fixtures.invalid) assert.equal(isResourcePathTemplate(path), false, path)
})

const route = { apiVersion: 'example.test/v1', kind: 'Thing', resource: 'things', pathTemplate: 'details/{name}.{name}1' }
const provider = { name: 'bound', ready: true, serving: { ui: { resourceRoutes: [route] } } }
const providers = {
  isEnabled: name => name !== 'disabled',
  workspaceProvider: name => ({ ...provider, name, ready: name !== 'offline' }),
}

test('cross-provider events use the enabled provider’s route and keep the agent thread origin', () => {
  const detail = resolveResourceDestination({ provider: 'bound', kind: 'Thing', name: 'my thing' }, [provider])
  assert.ok(detail)
  detail.path = withAgentThreadOrigin(detail.path, 'scout', 'thread-1')
  assert.equal(providerNavigatePath(detail, providers), '/providers/bound/details/my%20thing.my%20thing1?fromAgentThread=scout%2Fthread-1')
  for (const name of ['disabled', 'offline']) {
    assert.equal(providerNavigatePath({ ...detail, provider: name }, providers), null)
  }
  for (const path of ['create/thing', '/details/x.x1', 'details/a.b1', 'details/%2F.%2F1', 'details/../../a']) {
    assert.equal(providerNavigatePath({ ...detail, path }, providers), null, path)
  }
})

test('portal resource events route to MCP detail and accept only a valid return coordinate', () => {
  const detail = { target: 'portal', path: 'mcp/demo?fromAgentThread=scout%2Fthread-1' }
  assert.equal(providerNavigatePath(detail, providers), '/' + detail.path)
  for (const path of [
    'settings', 'https://example.test/mcp/demo', 'mcp/%2e%2e', 'mcp/demo/extra',
    'mcp/demo?next=/settings', 'mcp/demo#extra', 'mcp/demo?fromAgentThread=bad',
    'mcp/demo?fromAgentThread=scout%2Fthread-1&fromAgentThread=other%2Fthread-2',
  ]) {
    assert.equal(providerNavigatePath({ ...detail, path }, providers), null, path)
  }
})

test('self navigation still accepts the provider hash route', () => {
  assert.equal(providerNavigatePath({ path: '/#/agents/scout/chat?thread=thread-1' }, providers, 'agents'),
    '/providers/agents/#/agents/scout/chat?thread=thread-1')
})

test('advertised detail paths match the Agents, Code, Edges and Infrastructure parsers', async () => {
  const providerModule = path => vite.ssrLoadModule('/@fs' + new URL('../../../providers/' + path, import.meta.url).pathname)
  const [
    { detailRouteForSubPath },
    { parseCodeSubPath },
    { parseSubPath },
    { parseInfrastructureSubPath },
  ] = await Promise.all([
    providerModule('agents/portal/src/router.ts'),
    providerModule('code/portal/src/routes.ts'),
    providerModule('edges/portal/src/routes.ts'),
    providerModule('infrastructure/portal/src/routes.ts'),
  ])
  const paths = fixtures.providers
  assert.deepEqual(detailRouteForSubPath(paths.agents.agents), { kind: 'agent', name: 'sample', tab: 'chat' })
  for (const [resource, kind] of [['connections', 'connection'], ['toolsets', 'toolset'], ['webhooks', 'webhook']]) {
    assert.deepEqual(detailRouteForSubPath(paths.agents[resource]), { kind: 'edit', resource: kind, name: 'sample' })
  }
  assert.deepEqual(parseCodeSubPath(paths.code.connections), { page: 'connections', connection: 'sample' })
  assert.deepEqual(parseCodeSubPath(paths.code.repositories), { page: 'repositories', repo: 'sample' })
  for (const [resource, type] of [['kubernetesclusters', 'kubernetes'], ['linuxservers', 'server'], ['macosservers', 'macos']]) {
    assert.deepEqual(parseSubPath(paths.edges[resource]), { page: 'edges', edge: { type, name: 'sample' } })
  }
  assert.deepEqual(parseSubPath(paths.edges.services), { page: 'services', service: 'sample' })
  assert.deepEqual(parseInfrastructureSubPath(paths.infrastructure.instances), { page: 'instances', id: 'sample' })
  assert.deepEqual(parseInfrastructureSubPath(paths.infrastructure.templates), { page: 'templates', id: 'sample' })
})

test('the built-in resource link resolves to the MCP detail route', async () => {
  const { routes } = await vite.ssrLoadModule('/src/router/routes.ts')
  const router = createRouter({ history: createMemoryHistory(), routes })
  const detail = resolveResourceDestination({ kind: 'MCPServer', name: 'sample' }, [])
  assert.ok(detail)
  const path = providerNavigatePath(detail, providers)
  const scope = { orgUUID: '11111111-1111-1111-1111-111111111111', workspaceUUID: '22222222-2222-2222-2222-222222222222' }
  const resolved = router.resolve(scopedPath(path, scope))
  assert.equal(resolved.name, 'mcp-detail')
  assert.equal(resolved.params.name, 'sample')
})

test('App Studio cross-provider navigation accepts the project route and rejects reserved pages', () => {
  const pathTemplate = fixtures.providers['app-studio'].projects.replace('/sample', '/{name}')
  const project = { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Project', resource: 'projects', pathTemplate }
  const app = { name: 'app-studio', serving: { ui: { resourceRoutes: [project] } } }
  const registry = { isEnabled: () => true, workspaceProvider: () => app }
  const destination = resolveResourceDestination({ kind: 'Project', apiVersion: 'ai.railgrid.ai/v1', name: 'sample' }, [app])
  assert.ok(destination)
  assert.equal(providerNavigatePath(destination, registry), '/providers/app-studio/' + fixtures.providers['app-studio'].projects)
  for (const path of ['~new', '~models', 'create/model', 'sample']) {
    assert.equal(providerNavigatePath({ ...destination, path }, registry), null)
  }
})

const uid = 'b4facd47-351a-4736-ae36-d19ed124540c'
const edges = {
  name: 'edges', ready: true,
  serving: { ui: { resourceRoutes: [{ apiVersion: 'edges.railgrid.ai/v1alpha1', kind: 'KubernetesCluster', resource: 'kubernetesclusters', pathTemplate: 'edges/kubernetes/{name}' }] } },
}
const edgesRegistry = { isEnabled: () => true, workspaceProvider: name => name === 'edges' ? edges : undefined }

test('a cited destination may carry the expected UID beside the thread origin, and nothing else', () => {
  const cited = withAgentThreadOrigin(withExpectedUID('edges/kubernetes/prod-east', uid), 'scout', 'thread-1', 'm1')
  assert.equal(providerNavigatePath({ target: 'provider', provider: 'edges', path: cited }, edgesRegistry), `/providers/edges/${cited}`)
  for (const query of [`expectedUID=${uid}&expectedUID=${uid}`, 'expectedUID=not%20a%20uid', `expectedUID=${uid}&other=1`, 'expectedUID=']) {
    assert.equal(providerNavigatePath({ target: 'provider', provider: 'edges', path: `edges/kubernetes/prod-east?${query}` }, edgesRegistry), null, query)
  }
})

test('the expected object is located from the page route, not from the link', () => {
  assert.equal(resourceRouteName(edges.serving.ui.resourceRoutes[0], 'edges/kubernetes/prod%20east'), 'prod east')
  assert.equal(resourceRouteName(edges.serving.ui.resourceRoutes[0], 'edges/server/prod-east'), null)
  const object = expectedObjectForPage('/providers/edges/edges/kubernetes/prod-east', uid, edgesRegistry)
  assert.deepEqual({ ...object, key: undefined }, {
    key: undefined, group: 'edges.railgrid.ai', version: 'v1alpha1', resource: 'kubernetesclusters', name: 'prod-east', uid, label: 'KubernetesCluster',
  })
  assert.equal(expectedObjectForPage('/providers/edges/edges/kubernetes/prod-east', 'bogus', edgesRegistry), null)
  assert.equal(expectedObjectForPage('/providers/edges/edges', uid, edgesRegistry), null)
  assert.equal(expectedObjectForPage('/providers/other/edges/kubernetes/prod-east', uid, edgesRegistry), null)
  assert.equal(expectedObjectForPage('/mcp/sample', uid, edgesRegistry)?.resource, 'mcpservers')
})

test('one read as the viewer decides the notice; an unproven failure shows none', async () => {
  const object = expectedObjectForPage('/providers/edges/edges/kubernetes/prod-east', uid, edgesRegistry)
  const calls = []
  const check = (response) => checkObjectIdentity(createKubeClient({
    cluster: 'cluster-a',
    fetch: async (input) => { calls.push(String(input)); return typeof response === 'function' ? response() : response },
  }), { group: object.group, version: object.version, resource: object.resource }, object.name, object.uid)
  const ok = body => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
  assert.equal(await check(ok({ metadata: { name: 'prod-east', uid } })), 'current')
  assert.equal(calls.length, 1)
  assert.match(calls[0], /^\/clusters\/cluster-a\/apis\/edges\.railgrid\.ai\/v1alpha1\/kubernetesclusters\/prod-east$/)
  assert.equal(await check(ok({ metadata: { name: 'prod-east', uid: '0c6608f7-5ced-46f3-8482-5785f6b9a643' } })), 'replaced')
  assert.equal(await check(new Response('{}', { status: 404 })), 'missing')
  assert.equal(await check(new Response('{}', { status: 403 })), 'forbidden')
  assert.equal(await check(new Response('{}', { status: 500 })), 'unknown')
  assert.equal(await check(() => { throw new TypeError('offline') }), 'unknown')
  assert.equal(expectedObjectNotice(object, 'current'), null)
  assert.equal(expectedObjectNotice(object, 'unknown'), null)
  assert.equal(expectedObjectNotice(object, 'replaced').tone, 'warning')
  assert.match(expectedObjectNotice(object, 'replaced').message, /different KubernetesCluster that now has the same name/)
  assert.equal(expectedObjectNotice(object, 'missing').title, 'prod-east no longer exists')
  assert.equal(expectedObjectNotice(object, 'forbidden').tone, 'error')
})
