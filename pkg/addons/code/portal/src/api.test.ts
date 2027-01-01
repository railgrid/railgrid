import { afterEach, describe, expect, it, vi } from 'vitest'

import { api, setAPIContext } from './api'

// hostFetch stands for the console's fetch (railgridContext.fetch): the tests
// stub the global fetch, and this hands each call to the current stub.
const hostFetch = (input: RequestInfo | URL, init?: RequestInit) => globalThis.fetch(input, init)

const GROUP = 'code.railgrid.ai'
const API_ROOT = `/apis/${GROUP}/v1alpha1`

interface FetchCall {
  method: string
  path: string
  query: Record<string, string>
  body: unknown
}

function response(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

// kubeStatus fabricates a metav1.Status failure body the way kcp returns it.
function kubeStatus(code: number, reason: string, message: string, details?: Record<string, unknown>): Response {
  return response({
    kind: 'Status',
    apiVersion: 'v1',
    status: 'Failure',
    reason,
    code,
    message,
    ...(details ? { details } : {}),
  }, code)
}

// notFound is the exact object miss: a 404 Status naming the object in details.
function notFound(resource: string, name: string): Response {
  return kubeStatus(404, 'NotFound', `${resource}.${GROUP} "${name}" not found`, { name, group: GROUP, kind: resource })
}

// kubeList wraps items in a Kubernetes List envelope.
function kubeList(items: unknown[], metadata: Record<string, unknown> = {}): Response {
  return response({ kind: 'List', apiVersion: 'v1', metadata, items })
}

function request(input: RequestInfo | URL, init?: RequestInit): FetchCall {
  const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://portal.test')
  const raw = init?.body
  return {
    method: init?.method ?? 'GET',
    path: url.pathname,
    query: Object.fromEntries(url.searchParams.entries()),
    body: typeof raw === 'string' && raw ? JSON.parse(raw) : undefined,
  }
}

function stubFetch(handler: (call: FetchCall) => Response | Promise<Response>): FetchCall[] {
  const calls: FetchCall[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const call = request(input, init)
    calls.push(call)
    return handler(call)
  }))
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('deleteConnection', () => {
  it('is idempotent for an exact Kubernetes Connection NotFound', async () => {
    setAPIContext({ tenant: 'delete-missing', fetch: hostFetch })
    const calls = stubFetch(() => notFound('connections', 'demo'))

    await expect(api.deleteConnection('demo')).resolves.toBeUndefined()
    expect(calls).toHaveLength(1)
    expect(calls[0].method).toBe('DELETE')
    expect(calls[0].path).toBe(`/clusters/delete-missing${API_ROOT}/connections/demo`)
    expect(calls[0].path).not.toContain('secrets')
  })

  it('does not treat a NotFound for a different object as resource absence', async () => {
    setAPIContext({ tenant: 'delete-lookalike', fetch: hostFetch })
    const calls = stubFetch(() => notFound('connections', 'other'))

    await expect(api.deleteConnection('demo')).rejects.toMatchObject({ reason: 'HTTPError' })
    expect(calls).toHaveLength(1)
  })

  it('does not treat a type-level 404 (no details.name) as resource absence', async () => {
    setAPIContext({ tenant: 'delete-unbound', fetch: hostFetch })
    const calls = stubFetch(() => kubeStatus(404, 'NotFound', 'the server could not find the requested resource'))

    await expect(api.deleteConnection('demo')).rejects.toMatchObject({ reason: 'HTTPError' })
    expect(calls).toHaveLength(1)
  })

  it('leaves the owned Secret untouched when the Connection delete fails', async () => {
    setAPIContext({ tenant: 'delete-retry', fetch: hostFetch })
    let connectionDeleteAttempts = 0
    const calls = stubFetch(() => {
      connectionDeleteAttempts += 1
      return connectionDeleteAttempts === 1
        ? new Response('temporary upstream failure', { status: 502, statusText: 'Bad Gateway' })
        : response({ kind: 'Status', apiVersion: 'v1', status: 'Success' })
    })

    await expect(api.deleteConnection('demo')).rejects.toMatchObject({
      reason: 'HTTPError',
      message: '502: temporary upstream failure',
    })
    await expect(api.deleteConnection('demo')).resolves.toBeUndefined()
    expect(calls).toHaveLength(2)
    expect(calls.every(call => call.method === 'DELETE' && call.path.endsWith(`${API_ROOT}/connections/demo`))).toBe(true)
    expect(calls.every(call => !call.path.includes('secrets'))).toBe(true)
  })
})

describe.each([
  ['Repository', 'repositories', (name: string) => api.deleteRepository({ name, uid: 'repo-uid', resourceVersion: '7' })],
  ['DeployKey', 'deploykeys', api.deleteDeployKey],
  ['Collaborator', 'collaborators', api.deleteCollaborator],
] as const)('delete%s', (kind, resource, remove) => {
  it('is idempotent for the exact Kubernetes resource NotFound', async () => {
    setAPIContext({ tenant: `delete-${kind.toLowerCase()}-missing`, fetch: hostFetch })
    const calls = stubFetch(() => notFound(resource, 'demo'))

    await expect(remove('demo')).resolves.toBeUndefined()
    expect(calls).toHaveLength(1)
    expect(calls[0].method).toBe('DELETE')
    expect(calls[0].path).toBe(`/clusters/delete-${kind.toLowerCase()}-missing${API_ROOT}/${resource}/demo`)
  })

  it('does not hide a NotFound for a different object', async () => {
    setAPIContext({ tenant: `delete-${kind.toLowerCase()}-lookalike`, fetch: hostFetch })
    const calls = stubFetch(() => notFound(resource, 'other'))

    await expect(remove('demo')).rejects.toMatchObject({ reason: 'HTTPError' })
    expect(calls).toHaveLength(1)
  })

  it('surfaces server failures', async () => {
    setAPIContext({ tenant: `delete-${kind.toLowerCase()}-failure`, fetch: hostFetch })
    const calls = stubFetch(() => kubeStatus(500, 'InternalError', 'etcd unavailable'))

    await expect(remove('demo')).rejects.toMatchObject({ reason: 'HTTPError', message: '500: etcd unavailable' })
    expect(calls).toHaveLength(1)
  })
})

describe.each([
  ['Connection', 'connections', api.getConnection],
  ['Repository', 'repositories', api.getRepository],
] as const)('get%s', (kind, resource, get) => {
  it('normalizes the exact Kubernetes resource NotFound', async () => {
    setAPIContext({ tenant: `get-${kind.toLowerCase()}-missing`, fetch: hostFetch })
    const calls = stubFetch(() => notFound(resource, 'demo'))

    await expect(get('demo')).rejects.toMatchObject({
      reason: 'NotFound',
      message: `${kind} "demo" not found`,
    })
    expect(calls[0].method).toBe('GET')
    expect(calls[0].path).toBe(`/clusters/get-${kind.toLowerCase()}-missing${API_ROOT}/${resource}/demo`)
  })

  it('preserves a NotFound for a different object as a server failure', async () => {
    setAPIContext({ tenant: `get-${kind.toLowerCase()}-lookalike`, fetch: hostFetch })
    stubFetch(() => notFound(resource, 'other'))

    await expect(get('demo')).rejects.toMatchObject({ reason: 'HTTPError' })
  })

  it('preserves a type-level 404 as a server failure', async () => {
    setAPIContext({ tenant: `get-${kind.toLowerCase()}-unbound`, fetch: hostFetch })
    stubFetch(() => kubeStatus(404, 'NotFound', 'the server could not find the requested resource'))

    await expect(get('demo')).rejects.toMatchObject({ reason: 'HTTPError' })
  })

  it('preserves a 500 as a server failure', async () => {
    setAPIContext({ tenant: `get-${kind.toLowerCase()}-failure`, fetch: hostFetch })
    stubFetch(() => kubeStatus(500, 'InternalError', 'etcd unavailable'))

    await expect(get('demo')).rejects.toMatchObject({ reason: 'HTTPError', message: '500: etcd unavailable' })
  })
})

describe('getRepository health snapshot', () => {
  it('retains conditions and provider health facts from one successful read', async () => {
    setAPIContext({ tenant: 'repository-snapshot', fetch: hostFetch })
    const calls = stubFetch(() => response({
      apiVersion: 'code.railgrid.ai/v1alpha1',
      kind: 'Repository',
      metadata: {
        name: 'orders',
        uid: 'orders-uid',
        generation: 3,
        labels: { 'app.kubernetes.io/name': 'orders' },
        annotations: { 'example.com/note': 'ignored by the portal' },
      },
      spec: {
        connectionRef: 'github',
        name: 'orders',
        owner: 'railgrid',
        visibility: 'private',
        defaultBranch: 'main',
        autoInit: true,
      },
      status: {
        repoID: 'repo-42',
        htmlURL: 'https://github.example/orders',
        cloneURL: 'https://github.example/orders.git',
        sshURL: 'git@github.example:railgrid/orders.git',
        observedGeneration: 3,
        conditions: [{ type: 'Ready', status: 'True', reason: 'Synced', message: 'Repository is ready', lastTransitionTime: '2026-08-24T00:01:00Z' }],
      },
    }))

    const repository = await api.getRepository('orders')

    expect(repository).toMatchObject({
      defaultBranch: 'main',
      repoID: 'repo-42',
      htmlURL: 'https://github.example/orders',
      cloneURL: 'https://github.example/orders.git',
      sshURL: 'git@github.example:railgrid/orders.git',
      conditions: [{ type: 'Ready', status: 'True', reason: 'Synced' }],
    })
    expect(repository).not.toHaveProperty('rawObject')
    expect(repository).not.toHaveProperty('labels')
    expect(repository).not.toHaveProperty('annotations')
    expect(repository).not.toHaveProperty('autoInit')
    expect(calls).toHaveLength(1)
    expect(calls[0].method).toBe('GET')
    expect(calls[0].path).toBe(`/clusters/repository-snapshot${API_ROOT}/repositories/orders`)
  })

  it.each([
    { generation: 4, observedGeneration: 4, status: 'False', message: undefined, failed: true },
    { generation: 4, observedGeneration: 3, status: 'False', message: 'old failure', failed: false },
    { generation: 4, observedGeneration: 4, status: 'Unknown', message: 'still checking', failed: false },
  ])('classifies only a current-generation Ready=False condition as failed: %#', async scenario => {
    setAPIContext({ tenant: `repository-failure-${scenario.status}-${scenario.observedGeneration}`, fetch: hostFetch })
    stubFetch(() => response({
      metadata: { name: 'orders', uid: 'orders-uid', generation: scenario.generation },
      spec: { connectionRef: 'github', name: 'orders' },
      status: {
        observedGeneration: scenario.observedGeneration,
        conditions: [{ type: 'Ready', status: scenario.status, message: scenario.message }],
      },
    }))

    await expect(api.getRepository('orders')).resolves.toMatchObject({ failed: scenario.failed })
  })

  it.each(['cloneURL', 'sshURL'] as const)('rejects a malformed repository %s status field', async field => {
    setAPIContext({ tenant: `repository-malformed-${field}`, fetch: hostFetch })
    stubFetch(() => response({
      metadata: { name: 'orders', uid: 'orders-uid' },
      spec: { connectionRef: 'github', name: 'orders' },
      status: { [field]: 42 },
    }))

    await expect(api.getRepository('orders')).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('maps clone and SSH URLs for repository list reads', async () => {
    setAPIContext({ tenant: 'repository-list-urls', fetch: hostFetch })
    const calls = stubFetch(() => kubeList([{
      metadata: { name: 'orders', uid: 'orders-uid' },
      spec: { connectionRef: 'github', name: 'orders' },
      status: {
        htmlURL: 'https://github.example/orders',
        cloneURL: 'https://github.example/orders.git',
        sshURL: 'git@github.example:railgrid/orders.git',
      },
    }]))

    await expect(api.listRepositories()).resolves.toMatchObject([{
      htmlURL: 'https://github.example/orders',
      cloneURL: 'https://github.example/orders.git',
      sshURL: 'git@github.example:railgrid/orders.git',
    }])
    expect(calls[0].method).toBe('GET')
    expect(calls[0].path).toBe(`/clusters/repository-list-urls${API_ROOT}/repositories`)
  })
})

describe('repository deletion policy projection', () => {
  const reads = [
    ['list', async () => (await api.listRepositoriesPage()).items[0]],
    ['detail', () => api.getRepository('orders')],
  ] as const

  it.each(reads)('%s reads default deletionPolicy to Retain and retain the remote', async (readKind, readRepository) => {
    setAPIContext({ tenant: `repository-default-retain-${readKind}`, fetch: hostFetch })
    const item = {
      metadata: { name: 'orders', uid: 'orders-uid', resourceVersion: '7' },
      spec: { connectionRef: 'github', name: 'orders', owner: 'railgrid' },
    }
    stubFetch(() => readKind === 'list' ? kubeList([item]) : response(item))

    await expect(readRepository()).resolves.toMatchObject({
      existingOnly: false,
      deletionPolicy: 'Retain',
      retainsRemote: true,
      resourceVersion: '7',
    })
  })

  it.each(reads)('%s reads map explicit deletionPolicy Retain and Delete', async (readKind, readRepository) => {
    setAPIContext({ tenant: `repository-deletion-policy-${readKind}`, fetch: hostFetch })
    const spec: Record<string, unknown> = { connectionRef: 'github', name: 'orders', deletionPolicy: 'Retain' }
    const item = {
      metadata: { name: 'orders', uid: 'orders-uid', resourceVersion: '7' },
      spec,
    }
    stubFetch(() => readKind === 'list' ? kubeList([item]) : response(item))
    await expect(readRepository()).resolves.toMatchObject({ deletionPolicy: 'Retain', retainsRemote: true })

    spec.deletionPolicy = 'Delete'
    await expect(readRepository()).resolves.toMatchObject({ deletionPolicy: 'Delete', retainsRemote: false })
  })

  it.each(reads)('%s reads keep existing-only true forcing retention even when deletionPolicy is Delete', async (readKind, readRepository) => {
    setAPIContext({ tenant: `repository-existing-only-${readKind}`, fetch: hostFetch })
    const metadata: Record<string, unknown> = {
      name: 'orders',
      uid: 'orders-uid',
      annotations: { 'code.railgrid.ai/existing-only': 'true' },
    }
    const spec = { connectionRef: 'github', name: 'orders', owner: 'railgrid', deletionPolicy: 'Delete' }
    stubFetch(() => readKind === 'list'
      ? kubeList([{ metadata, spec }])
      : response({ metadata, spec }))

    await expect(readRepository()).resolves.toMatchObject({
      existingOnly: true,
      deletionPolicy: 'Delete',
      retainsRemote: true,
    })
  })

  it.each(reads)('%s reads preserve false for a missing existing-only marker', async (readKind, readRepository) => {
    setAPIContext({ tenant: `repository-existing-only-absent-${readKind}`, fetch: hostFetch })
    stubFetch(() => {
      const item = {
        metadata: { name: 'orders', uid: 'orders-uid' },
        spec: { connectionRef: 'github', name: 'orders', owner: 'railgrid' },
      }
      return readKind === 'list' ? kubeList([item]) : response(item)
    })

    await expect(readRepository()).resolves.toMatchObject({ existingOnly: false, retainsRemote: true })
  })

  it.each(reads)('%s reads do not treat a false annotation value as existing-only', async (readKind, readRepository) => {
    setAPIContext({ tenant: `repository-existing-only-false-${readKind}`, fetch: hostFetch })
    stubFetch(() => {
      const item = {
        metadata: {
          name: 'orders',
          uid: 'orders-uid',
          annotations: { 'code.railgrid.ai/existing-only': 'false' },
        },
        spec: { connectionRef: 'github', name: 'orders', owner: 'railgrid', deletionPolicy: 'Delete' },
      }
      return readKind === 'list' ? kubeList([item]) : response(item)
    })

    await expect(readRepository()).resolves.toMatchObject({ existingOnly: false, retainsRemote: false })
  })

  it.each(reads)('%s reads reject a non-string deletionPolicy', async (readKind, readRepository) => {
    setAPIContext({ tenant: `repository-invalid-policy-${readKind}`, fetch: hostFetch })
    const item = {
      metadata: { name: 'orders', uid: 'orders-uid' },
      spec: { connectionRef: 'github', name: 'orders', deletionPolicy: true },
    }
    stubFetch(() => readKind === 'list' ? kubeList([item]) : response(item))
    await expect(readRepository()).rejects.toMatchObject({ reason: 'ProtocolError' })
  })
})

describe('Kubernetes deletion state', () => {
  const deletionTimestamp = '2026-08-17T12:34:56Z'
  const resources = [
    {
      resource: 'connections',
      load: () => api.listConnections(),
      item: {
        metadata: { name: 'connection', uid: 'connection-uid', deletionTimestamp },
        spec: { provider: 'github', type: 'pat', owner: 'railgrid', secretRef: { name: 'token' } },
      },
    },
    {
      resource: 'repositories',
      load: () => api.listRepositories(),
      item: {
        metadata: { name: 'repository', uid: 'repository-uid', deletionTimestamp },
        spec: { connectionRef: 'connection', name: 'repository' },
      },
    },
    {
      resource: 'deploykeys',
      load: () => api.listDeployKeys('repository'),
      item: {
        metadata: { name: 'deploy-key', uid: 'deploy-key-uid', deletionTimestamp },
        spec: { repositoryRef: 'repository' },
      },
    },
    {
      resource: 'collaborators',
      load: () => api.listCollaborators('repository'),
      item: {
        metadata: { name: 'collaborator', uid: 'collaborator-uid', deletionTimestamp },
        spec: { repositoryRef: 'repository', username: 'octocat' },
      },
    },
    {
      resource: 'packages',
      load: () => api.listAllPackages(),
      item: {
        metadata: { name: 'package-cr', uid: 'package-uid', deletionTimestamp },
        spec: { repositoryRef: 'repository' },
        status: { packageName: 'package', type: 'container' },
      },
    },
  ] satisfies Array<{
    resource: string
    load: () => Promise<Array<{ deletionTimestamp?: string }>>
    item: Record<string, unknown>
  }>

  it.each(resources)('maps deletionTimestamp for $resource', async ({ resource, load, item }) => {
    setAPIContext({ tenant: `terminating-${resource}`, fetch: hostFetch })
    const calls = stubFetch(() => kubeList([item]))

    await expect(load()).resolves.toMatchObject([{ deletionTimestamp }])
    expect(calls[0].path).toBe(`/clusters/terminating-${resource}${API_ROOT}/${resource}`)
  })

  it('rejects a malformed deletionTimestamp', async () => {
    setAPIContext({ tenant: 'malformed-deletion-time', fetch: hostFetch })
    stubFetch(() => kubeList([{
      metadata: { name: 'connection', uid: 'connection-uid', deletionTimestamp: 42 },
      spec: { provider: 'github', type: 'pat', owner: 'railgrid', secretRef: { name: 'token' } },
    }]))

    await expect(api.listConnections()).rejects.toMatchObject({ reason: 'ProtocolError' })
  })
})

describe('Kubernetes cursor list pages', () => {
  const connection = {
    metadata: { name: 'connection', uid: 'connection-uid' },
    spec: { provider: 'github', type: 'pat', owner: 'railgrid', secretRef: { name: 'token' } },
  }
  const repository = {
    metadata: { name: 'repository', uid: 'repository-uid' },
    spec: { connectionRef: 'connection', name: 'repository' },
  }
  const packageResource = {
    metadata: { name: 'package-cr', uid: 'package-uid' },
    spec: { repositoryRef: 'repository' },
    status: { packageName: 'package', type: 'container' },
  }

  it('sends limit on the first page and the opaque continue token on the next page', async () => {
    setAPIContext({ tenant: 'page-variables', fetch: hostFetch })
    const calls = stubFetch(() => calls.length === 1
      ? kubeList([connection], { resourceVersion: 'rv-1', continue: 'opaque-next', remainingItemCount: 1 })
      : kubeList([], { resourceVersion: 'rv-2' }))

    const first = await api.listConnectionsPage({ limit: 1 })
    const second = await api.listConnectionsPage({ limit: 1, continue: first.continue || undefined })

    expect(first.items).toHaveLength(1)
    expect(first.continue).toBe('opaque-next')
    expect(first.remainingItemCount).toBe(1)
    expect(first.resourceVersion).toBe('rv-1')
    expect(second.items).toEqual([])
    expect(second.continue).toBeUndefined()
    expect(calls[0].path).toBe(`/clusters/page-variables${API_ROOT}/connections`)
    expect(calls[0].query).toEqual({ limit: '1' })
    expect(calls[1].query).toEqual({ limit: '1', continue: 'opaque-next' })
  })

  it('normalizes an empty terminal continue token', async () => {
    setAPIContext({ tenant: 'page-terminal-empty', fetch: hostFetch })
    stubFetch(() => kubeList([connection], { continue: '', remainingItemCount: 0 }))

    await expect(api.listConnectionsPage({ limit: 1 })).resolves.toMatchObject({
      items: [{ name: 'connection' }],
      continue: undefined,
      remainingItemCount: 0,
    })
  })

  it('rejects a non-terminal remaining item count without a continue token', async () => {
    setAPIContext({ tenant: 'page-inconsistent-count', fetch: hostFetch })
    stubFetch(() => kubeList([connection], { remainingItemCount: 1 }))

    await expect(api.listConnectionsPage({ limit: 1 })).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('rejects a continue token alongside a zero remaining item count', async () => {
    setAPIContext({ tenant: 'page-inconsistent-zero', fetch: hostFetch })
    stubFetch(() => kubeList([connection], { continue: 'opaque-next', remainingItemCount: 0 }))

    await expect(api.listConnectionsPage({ limit: 1 })).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('composes a repository package label selector with limit and continue', async () => {
    setAPIContext({ tenant: 'page-label', fetch: hostFetch })
    const calls = stubFetch(() => kubeList([packageResource]))

    await expect(api.listPackagesPage('repository', { limit: 2, continue: 'opaque-package' })).resolves.toMatchObject({
      items: [{ name: 'package' }],
      continue: undefined,
    })
    expect(calls[0].path).toBe(`/clusters/page-label${API_ROOT}/packages`)
    expect(calls[0].query).toEqual({
      labelSelector: 'code.railgrid.ai/repository=repository',
      limit: '2',
      continue: 'opaque-package',
    })
  })

  it('walks all cursor pages for legacy repository lists', async () => {
    setAPIContext({ tenant: 'page-walk', fetch: hostFetch })
    const calls = stubFetch(call => call.query.continue === undefined
      ? kubeList([repository], { continue: 'opaque-repositories' })
      : kubeList([{ ...repository, metadata: { ...repository.metadata, name: 'repository-2', uid: 'repository-2-uid' } }]))

    await expect(api.listRepositories()).resolves.toMatchObject([
      { name: 'repository' },
      { name: 'repository-2' },
    ])
    expect(calls).toHaveLength(2)
    expect(calls[0].query).toEqual({ limit: '100' })
    expect(calls[1].query).toEqual({ limit: '100', continue: 'opaque-repositories' })
  })

  it('fails closed when a list repeats a continue token', async () => {
    setAPIContext({ tenant: 'page-repeat', fetch: hostFetch })
    const calls = stubFetch(() => kubeList([connection], { continue: 'same-token' }))

    await expect(api.listConnections()).rejects.toMatchObject({ reason: 'ProtocolError' })
    expect(calls).toHaveLength(2)
  })

  it('rejects a cursor walk when the workspace context changes in flight', async () => {
    setAPIContext({ tenant: 'page-stale-context', fetch: hostFetch })
    const calls = stubFetch(() => {
      setAPIContext({ tenant: 'page-new-context', fetch: hostFetch })
      return kubeList([connection], { continue: 'opaque-next' })
    })

    await expect(api.listConnections()).rejects.toMatchObject({ reason: 'ContextChanged' })
    expect(calls).toHaveLength(1)
  })

  it('fails closed at the maximum cursor page count', async () => {
    setAPIContext({ tenant: 'page-cap', fetch: hostFetch })
    const calls = stubFetch(() => kubeList([connection], { continue: `token-${calls.length}` }))

    await expect(api.listConnections()).rejects.toMatchObject({ reason: 'ProtocolError' })
    expect(calls).toHaveLength(100)
  })

  it('rejects a negative remaining item count', async () => {
    setAPIContext({ tenant: 'page-malformed-remaining', fetch: hostFetch })
    stubFetch(() => kubeList([], { remainingItemCount: -1 }))

    await expect(api.listConnectionsPage({ limit: 1 })).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('rejects a list response without an items array', async () => {
    setAPIContext({ tenant: 'page-no-items', fetch: hostFetch })
    stubFetch(() => response({ kind: 'List', apiVersion: 'v1', metadata: {} }))

    await expect(api.listConnectionsPage({ limit: 1 })).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('rejects a non-JSON list response', async () => {
    setAPIContext({ tenant: 'page-not-json', fetch: hostFetch })
    stubFetch(() => new Response('<html>proxy error</html>', { status: 200 }))

    await expect(api.listConnectionsPage({ limit: 1 })).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('keeps DeployKeys and Collaborators on their unpaged legacy list path', async () => {
    setAPIContext({ tenant: 'page-legacy', fetch: hostFetch })
    const calls = stubFetch(call => kubeList([call.path.endsWith('/deploykeys')
      ? { metadata: { name: 'key', uid: 'key-uid' }, spec: { repositoryRef: 'repository' } }
      : { metadata: { name: 'collab', uid: 'collab-uid' }, spec: { repositoryRef: 'repository', username: 'octocat' } }]))

    await expect(api.listDeployKeys('repository')).resolves.toHaveLength(1)
    await expect(api.listCollaborators('repository')).resolves.toHaveLength(1)
    expect(calls).toHaveLength(2)
    expect(calls[0].path).toBe(`/clusters/page-legacy${API_ROOT}/deploykeys`)
    expect(calls[1].path).toBe(`/clusters/page-legacy${API_ROOT}/collaborators`)
    expect(calls.every(call => Object.keys(call.query).length === 0)).toBe(true)
  })
})

describe('updateRepositoryConnection', () => {
  it('merge-patches only spec.connectionRef', async () => {
    setAPIContext({ tenant: 'repoint', fetch: hostFetch })
    const calls = stubFetch(() => response({
      metadata: { name: 'orders', uid: 'orders-uid' },
      spec: { connectionRef: 'github-new', name: 'orders' },
    }))

    await expect(api.updateRepositoryConnection('orders', 'github-new')).resolves.toMatchObject({
      name: 'orders',
      connectionRef: 'github-new',
    })
    expect(calls).toHaveLength(1)
    expect(calls[0].method).toBe('PATCH')
    expect(calls[0].path).toBe(`/clusters/repoint${API_ROOT}/repositories/orders`)
    expect(calls[0].body).toEqual({ spec: { connectionRef: 'github-new' } })
  })
})

// oauthResponse is oauth-config as the add-on answers it.
function oauthResponse(body: unknown, status = 200): Response {
  return response(body, status)
}

describe('oauthConfig', () => {
  it('preserves a legitimate disabled response', async () => {
    setAPIContext({ tenant: 'oauth-config-disabled', fetch: hostFetch })
    vi.stubGlobal('fetch', vi.fn(async () => oauthResponse({ enabled: false })))

    await expect(api.oauthConfig()).resolves.toEqual({ enabled: false })
  })

  it('propagates transport failures so the view can offer a retry', async () => {
    setAPIContext({ tenant: 'oauth-config-network', fetch: hostFetch })
    vi.stubGlobal('fetch', vi.fn(async () => {
      throw new Error('oauth backend unavailable')
    }))

    await expect(api.oauthConfig()).rejects.toThrow('oauth backend unavailable')
  })

  it('rejects non-success responses instead of treating them as disabled', async () => {
    setAPIContext({ tenant: 'oauth-config-status', fetch: hostFetch })
    vi.stubGlobal('fetch', vi.fn(async () => new Response('upstream unavailable', {
      status: 503,
      statusText: 'Service Unavailable',
    })))

    await expect(api.oauthConfig()).rejects.toMatchObject({
      reason: 'HTTPError',
      message: '503: upstream unavailable',
    })
  })

  it('rejects malformed JSON and response shapes', async () => {
    setAPIContext({ tenant: 'oauth-config-malformed', fetch: hostFetch })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response('{', { status: 200 }))
      .mockResolvedValueOnce(oauthResponse({ enabled: 'yes' }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(api.oauthConfig()).rejects.toMatchObject({ reason: 'ProtocolError' })
    await expect(api.oauthConfig()).rejects.toMatchObject({ reason: 'ProtocolError' })
  })

  it('starts an enabled flow at the add-on\'s oauth-start on the console', async () => {
    setAPIContext({ tenant: 'oauth-config-enabled', fetch: hostFetch })
    const fetchMock = vi.fn(async () => oauthResponse({ enabled: true, scopes: 'repo' }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(api.oauthConfig()).resolves.toEqual({
      enabled: true,
      startURL: '/addons/code/oauth-start',
      scopes: 'repo',
    })
    expect(String((fetchMock.mock.calls[0] as unknown[])[0])).toContain('/addons/code/oauth-config')
  })

  it('rejects a response that resolves after the authentication context changes', async () => {
    setAPIContext({ tenant: 'oauth-config-old', fetch: hostFetch })
    let resolveResponse!: (value: Response) => void
    const pending = new Promise<Response>(resolve => { resolveResponse = resolve })
    vi.stubGlobal('fetch', vi.fn(() => pending))

    const request = api.oauthConfig()
    setAPIContext({ tenant: 'oauth-config-new', fetch: hostFetch })
    resolveResponse(oauthResponse({ enabled: false }))

    await expect(request).rejects.toMatchObject({ reason: 'ContextChanged' })
  })
})

describe('connect', () => {
  it('keeps explicit reconnect semantics: adopts the Connection and replaces its owned Secret', async () => {
    setAPIContext({ tenant: 'connect-reconnect', fetch: hostFetch })
    const connection = {
      apiVersion: 'code.railgrid.ai/v1alpha1',
      kind: 'Connection',
      metadata: { name: 'github-prod', uid: 'existing-connection-uid' },
      spec: {
        provider: 'github',
        type: 'oauth',
        owner: 'octocat',
        secretRef: { name: 'github-prod-token', namespace: 'default', key: 'token' },
      },
      status: {},
    }
    const secret = {
      apiVersion: 'v1',
      kind: 'Secret',
      metadata: { name: 'github-prod-token', namespace: 'default', uid: 'replacement-secret-uid' },
      type: 'Opaque',
      stringData: { token: 'replacement-token' },
    }
    const calls = stubFetch(call => response(call.path.includes('/secrets/') ? secret : connection))

    await expect(api.connect({
      name: ' GitHub-Prod ',
      owner: 'octocat',
      token: 'replacement-token',
      refreshToken: 'replacement-refresh',
      expiry: '2026-09-17T15:00:00Z',
      type: 'oauth',
      baseURL: 'https://github.example.com/api/v3',
    })).resolves.toMatchObject({ name: 'github-prod', uid: 'existing-connection-uid' })

    expect(calls).toHaveLength(2)
    // Both writes are server-side apply (PATCH apply-patch) under the portal's
    // field manager, so a leftover object is adopted rather than conflicting.
    expect(calls[0].method).toBe('PATCH')
    expect(calls[0].path).toBe(`/clusters/connect-reconnect${API_ROOT}/connections/github-prod`)
    expect(calls[0].query).toEqual({ fieldManager: 'addon-code', force: 'true' })
    expect(calls[0].body).toMatchObject({
      apiVersion: 'code.railgrid.ai/v1alpha1',
      kind: 'Connection',
      metadata: { name: 'github-prod' },
      spec: {
        provider: 'github',
        type: 'oauth',
        owner: 'octocat',
        baseURL: 'https://github.example.com/api/v3',
        secretRef: { name: 'github-prod-token', namespace: 'default', key: 'token' },
      },
    })
    expect(calls[1].method).toBe('PATCH')
    expect(calls[1].path).toBe('/clusters/connect-reconnect/api/v1/namespaces/default/secrets/github-prod-token')
    expect(calls[1].query).toEqual({ fieldManager: 'addon-code', force: 'true' })
    expect(calls[1].body).toMatchObject({
      apiVersion: 'v1',
      kind: 'Secret',
      metadata: {
        name: 'github-prod-token',
        namespace: 'default',
        ownerReferences: [{
          apiVersion: 'code.railgrid.ai/v1alpha1',
          kind: 'Connection',
          name: 'github-prod',
          uid: 'existing-connection-uid',
          controller: true,
        }],
      },
      stringData: { token: 'replacement-token', refreshToken: 'replacement-refresh', expiry: '2026-09-17T15:00:00Z' },
    })
  })

  it('rejects an apply response for a different object than requested', async () => {
    setAPIContext({ tenant: 'connect-mismatch', fetch: hostFetch })
    stubFetch(() => response({
      apiVersion: 'code.railgrid.ai/v1alpha1',
      kind: 'Connection',
      metadata: { name: 'someone-else', uid: 'other-uid' },
      spec: { provider: 'github', type: 'pat', owner: 'octocat', secretRef: { name: 'x' } },
    }))

    await expect(api.connect({ name: 'github-prod', owner: 'octocat', token: 't' })).rejects.toMatchObject({
      reason: 'ProtocolError',
      message: 'apply returned a different resource than requested',
    })
  })
})

describe('listAvailableRepositories', () => {
  const connection = { name: 'git', uid: 'conn-uid' }
  const page = (names: string[], after?: string) => response({ result: { metadata: after ? { continue: after } : {}, items: names.map(name => ({ owner: 'acme', name, private: true })) } })

  it('walks the verb’s pages with the connection pinned', async () => {
    setAPIContext({ tenant: 'available', fetch: hostFetch })
    const calls = stubFetch(call => (call.body as { input: { continue?: string } }).input.continue ? page(['b', 'a', '..']) : page(['a'], '2'))
    const listing = await api.listAvailableRepositories(connection)
    expect(listing.complete).toBe(true)
    // A repeated repository is offered once, and one that cannot be imported not at all.
    expect(listing.repositories.map(item => item.fullName)).toEqual(['acme/a', 'acme/b'])
    expect(calls.map(call => [call.method, call.path])).toEqual(Array(2).fill(['POST', `/clusters/available${API_ROOT}/connections/git/repository-list`]))
    expect(calls.map(call => call.body)).toEqual([{ input: { connectionUID: 'conn-uid' } }, { input: { connectionUID: 'conn-uid', continue: '2' } }])
  })

  it('says when it stopped before the end', async () => {
    setAPIContext({ tenant: 'available-long', fetch: hostFetch })
    let n = 1
    stubFetch(() => page([`r${n}`], String(++n)))
    await expect(api.listAvailableRepositories(connection, 2)).resolves.toMatchObject({ complete: false, repositories: [{ name: 'r1' }, { name: 'r2' }] })
  })

  it('explains a failure', async () => {
    setAPIContext({ tenant: 'available-failed', fetch: hostFetch })
    stubFetch(() => response({ error: { code: 'repositories_unavailable', message: 'x', retryable: true } }, 502))
    await expect(api.listAvailableRepositories(connection)).rejects.toMatchObject({ reason: 'RateLimited' })
    stubFetch(() => response({ error: { code: 'credential_unavailable', message: 'x' } }, 502))
    await expect(api.listAvailableRepositories(connection)).rejects.toMatchObject({ reason: 'CredentialUnavailable' })
    stubFetch(() => new Response('nope', { status: 404 }))
    await expect(api.listAvailableRepositories(connection)).rejects.toMatchObject({ reason: 'HTTPError' })
  })
})

describe('connectApp', () => {
  it('stores the App under the keys the add-on reads, owned by its Connection', async () => {
    setAPIContext({ tenant: 'connect-app', fetch: hostFetch })
    const calls = stubFetch(call => {
      const body = call.body as { metadata: object }
      return response({ ...body, metadata: { ...body.metadata, uid: 'app-uid' }, status: {} })
    })

    await expect(api.connectApp({ name: ' GitHub-Acme ', owner: 'acme', appID: '4242', installationID: '987', privateKey: 'PEM' }))
      .resolves.toMatchObject({ name: 'github-acme', uid: 'app-uid' })

    expect(calls).toHaveLength(2)
    expect(calls[0].body).toMatchObject({
      kind: 'Connection',
      metadata: { name: 'github-acme' },
      spec: { provider: 'github', type: 'github-app', owner: 'acme', secretRef: { name: 'github-acme-app', namespace: 'default' } },
    })
    expect(calls[1].body).toMatchObject({
      kind: 'Secret',
      metadata: {
        name: 'github-acme-app',
        labels: { 'railgrid.ai/owner': 'code' },
        ownerReferences: [{ kind: 'Connection', name: 'github-acme', uid: 'app-uid', controller: true }],
      },
      stringData: { appID: '4242', installationID: '987', privateKey: 'PEM' },
    })
  })
})

describe('repository registration', () => {
  it('imports an organization repository with an explicit owner and retention annotation', async () => {
    setAPIContext({ tenant: 'import-repo', fetch: hostFetch })
    const calls = stubFetch(call => { const body = call.body as { metadata: object }; return response({ ...body, metadata: { ...body.metadata, uid: 'repo-uid' } }) })
    await api.createRepository({ name: 'providers', connectionRef: 'railgrid-providers', repo: ' railgrid/providers ', mode: 'import', visibility: 'private', autoInit: true })
    expect(calls).toHaveLength(1)
    expect(calls[0].body).toMatchObject({
      metadata: { name: 'providers', annotations: { 'code.railgrid.ai/existing-only': 'true' } },
      spec: { connectionRef: 'railgrid-providers', owner: 'railgrid', name: 'providers' },
    })
    expect((calls[0].body as { spec: unknown }).spec).not.toHaveProperty('autoInit')
    expect((calls[0].body as { spec: unknown }).spec).not.toHaveProperty('visibility')
  })

  it('rejects ambiguous paths before making a request', async () => {
    const calls = stubFetch(() => response({}))
    for (const repo of ['providers', 'acme/.', 'acme/..', 'cwilhit/railgrid/providers', 'https://github.com/railgrid/providers']) {
      await expect(api.createRepository({ name: 'providers', connectionRef: 'pat', repo, mode: 'import' })).rejects.toThrow('owner/repository')
    }
    await expect(api.createRepository({ name: 'providers', connectionRef: 'pat', repo: 'railgrid/providers' })).rejects.toThrow('Import existing')
    expect(calls).toHaveLength(0)
  })

  it('uses the reviewed Railgrid slug as the default GitHub name', async () => {
    setAPIContext({ tenant: 'create-repo', fetch: hostFetch })
    const calls = stubFetch(call => { const body = call.body as { metadata: object }; return response({ ...body, metadata: { ...body.metadata, uid: 'repo-uid' } }) })
    await api.createRepository({ name: 'E2E Invalid Name!', connectionRef: 'pat' })
    expect(calls[0].body).toMatchObject({ metadata: { name: 'e2e-invalid-name' }, spec: { name: 'e2e-invalid-name' } })
    for (const repo of ['Invalid Name!', '.', '..', 'a'.repeat(101)]) {
      await expect(api.createRepository({ name: 'valid', repo, connectionRef: 'pat' })).rejects.toThrow('GitHub name')
    }
    await api.createRepository({ name: 'a'.repeat(120), connectionRef: 'pat' })
    expect(calls[1].body).toMatchObject({ spec: { name: 'a'.repeat(100) } })
    expect(calls).toHaveLength(2)
  })

  it('marks new repositories create-only so a collision cannot adopt or delete an existing remote', async () => {
    setAPIContext({ tenant: 'create-repo', fetch: hostFetch })
    const calls = stubFetch(call => { const body = call.body as { metadata: object }; return response({ ...body, metadata: { ...body.metadata, uid: 'repo-uid' } }) })
    await api.createRepository({ name: 'new-repo', connectionRef: 'pat', autoInit: true })
    expect(calls[0].body).toMatchObject({
      metadata: { annotations: { 'code.railgrid.ai/create-only': 'true' } },
      spec: { name: 'new-repo', autoInit: true },
    })
  })
})

describe('conditional repository deletion', () => {
  it('sends the reviewed object identity and never retries a conflict by name', async () => {
    setAPIContext({ tenant: 'changed-repository', fetch: hostFetch })
    const calls = stubFetch(() => kubeStatus(409, 'Conflict', 'precondition failed'))

    await expect(api.deleteRepository({ name: 'orders', uid: 'reviewed-uid', resourceVersion: '7' }))
      .rejects.toMatchObject({ reason: 'Conflict', message: 'The repository changed. Refresh it and review the removal again.' })
    expect(calls).toHaveLength(1)
    expect(calls[0]).toMatchObject({
      method: 'DELETE',
      body: { preconditions: { uid: 'reviewed-uid', resourceVersion: '7' } },
    })
  })

  it('does not send a delete when the snapshot is missing its resource version', async () => {
    setAPIContext({ tenant: 'missing-repository-version', fetch: hostFetch })
    const calls = stubFetch(() => response({}))
    await expect(api.deleteRepository({ name: 'orders', uid: 'orders-uid' }))
      .rejects.toMatchObject({ reason: 'ProtocolError' })
    expect(calls).toHaveLength(0)
  })
})

describe('delete request authority', () => {
  it('rejects a pending delete response after the workspace changes under it', async () => {
    setAPIContext({ tenant: 'delete-context', fetch: hostFetch })
    let resolveResponse!: (value: Response) => void
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(resolve => { resolveResponse = resolve })))
    const pending = api.deleteRepository({ name: 'orders', uid: 'orders-uid', resourceVersion: '7' })
    setAPIContext({ tenant: 'delete-context-next', fetch: hostFetch })
    resolveResponse(kubeStatus(500, 'InternalError', 'old failure'))
    await expect(pending).rejects.toMatchObject({ reason: 'ContextChanged' })
  })
})
