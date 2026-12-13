import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadBootstrap(authFetchImpl) {
  const identitySource = await readFile(path.join(here, '../portalkit/agentIdentity.ts'), 'utf8')
  const { outputText: identityOut } = ts.transpileModule(identitySource, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const identityMod = { exports: {} }
  new Function('module', 'exports', identityOut)(identityMod, identityMod.exports)

  const source = await readFile(path.join(here, 'workspaceAgentBootstrap.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const req = id => {
    if (id === '@/auth/session') return { authFetch: authFetchImpl }
    if (id === '../portalkit/agentIdentity') return identityMod.exports
    throw new Error(`Unexpected require: ${id}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, req)
  return mod.exports
}

function jsonResponse(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  }
}

test('agentServiceAccountName and agentAppBuilderBindingName match Go and preserve suffixes', async () => {
  const { agentServiceAccountName, agentAppBuilderBindingName } = await loadBootstrap(async () => jsonResponse(404, {}))
  assert.equal(
    await agentServiceAccountName('workspace-assistant', '12345678-1234-1234-1234-1234567890ab'),
    'agent-workspace-assistant-f4a29bc681',
  )
  assert.equal(
    await agentServiceAccountName(`${'a'.repeat(250)}-.`, 'uid-long'),
    `agent-${'a'.repeat(236)}-ff7b13fb89`,
  )

  const longBinding = agentAppBuilderBindingName(`${'a'.repeat(250)}-.`)
  assert.equal(longBinding.length, 253)
  assert.ok(longBinding.endsWith('-app-builder'))

  // Pure-JS SHA-256 fallback matches WebCrypto output when crypto.subtle is unavailable.
  const originalCrypto = globalThis.crypto
  Object.defineProperty(globalThis, 'crypto', { value: {}, configurable: true })
  try {
    assert.equal(
      await agentServiceAccountName('workspace-assistant', '12345678-1234-1234-1234-1234567890ab'),
      'agent-workspace-assistant-f4a29bc681',
    )
  } finally {
    Object.defineProperty(globalThis, 'crypto', { value: originalCrypto, configurable: true })
  }
})

test('grantAppBuilderRole creates binding, handles 409 safely, and returns false on 403', async () => {
  const calls = []
  const mod = await loadBootstrap(async (url, init) => {
    calls.push({ url, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(init.body) : null })
    if (init?.method === 'POST') return jsonResponse(201, {})
    return jsonResponse(404, {})
  })

  const ok = await mod.grantAppBuilderRole('c-1', {
    name: 'workspace-assistant',
    uid: '12345678-1234-1234-1234-1234567890ab',
  })
  assert.equal(ok, true)
  assert.equal(calls.length, 1)
  assert.equal(calls[0].url, '/clusters/c-1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings')
  assert.equal(calls[0].body.metadata.name, 'agent-workspace-assistant-app-builder')
  assert.equal(calls[0].body.roleRef.name, 'railgrid:app-builder')
  assert.deepEqual(calls[0].body.subjects, [
    { kind: 'ServiceAccount', namespace: 'default', name: 'agent-workspace-assistant-f4a29bc681' },
  ])
  assert.deepEqual(calls[0].body.metadata.ownerReferences, [
    { apiVersion: 'agents.ai.railgrid.ai/v1alpha1', kind: 'Agent', name: 'workspace-assistant', uid: '12345678-1234-1234-1234-1234567890ab' },
  ])

  const conflictCalls = []
  const conflictMod = await loadBootstrap(async (url, init) => {
    conflictCalls.push({ url, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(init.body) : null })
    if (init?.method === 'POST') return jsonResponse(409, {})
    if (!init?.method || init.method === 'GET') {
      return jsonResponse(200, {
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        metadata: { name: 'agent-workspace-assistant-app-builder', resourceVersion: '7' },
        roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'railgrid:app-builder' },
        subjects: [{ kind: 'ServiceAccount', namespace: 'default', name: 'old-sa' }],
      })
    }
    return jsonResponse(200, {})
  })
  assert.equal(
    await conflictMod.grantAppBuilderRole('c-1', {
      name: 'workspace-assistant',
      uid: '12345678-1234-1234-1234-1234567890ab',
    }),
    true,
  )
  assert.equal(conflictCalls.map(c => c.method).join(','), 'POST,GET,PUT')
  assert.equal(conflictCalls[2].body.subjects.length, 2)

  // Stale predecessor Agent ownerReference & dead SA are replaced on 409 rather than kept.
  const staleCalls = []
  const staleMod = await loadBootstrap(async (url, init) => {
    staleCalls.push({ url, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(init.body) : null })
    if (init?.method === 'POST') return jsonResponse(409, {})
    if (!init?.method || init.method === 'GET') {
      return jsonResponse(200, {
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        metadata: {
          name: 'agent-workspace-assistant-app-builder',
          resourceVersion: '8',
          ownerReferences: [{ apiVersion: 'agents.ai.railgrid.ai/v1alpha1', kind: 'Agent', name: 'workspace-assistant', uid: 'old-predecessor-uid' }],
        },
        roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'railgrid:app-builder' },
        subjects: [{ kind: 'ServiceAccount', namespace: 'default', name: 'old-predecessor-sa' }],
      })
    }
    return jsonResponse(200, {})
  })
  assert.equal(
    await staleMod.grantAppBuilderRole('c-1', {
      name: 'workspace-assistant',
      uid: '12345678-1234-1234-1234-1234567890ab',
    }),
    true,
  )
  assert.deepEqual(staleCalls[2].body.metadata.ownerReferences, [
    { apiVersion: 'agents.ai.railgrid.ai/v1alpha1', kind: 'Agent', name: 'workspace-assistant', uid: '12345678-1234-1234-1234-1234567890ab' },
  ])
  assert.deepEqual(staleCalls[2].body.subjects, [
    { kind: 'ServiceAccount', namespace: 'default', name: 'agent-workspace-assistant-f4a29bc681' },
  ])

  // Existing binding with a mismatched roleRef must not be modified.
  const mismatchCalls = []
  const mismatchMod = await loadBootstrap(async (url, init) => {
    mismatchCalls.push({ url, method: init?.method ?? 'GET' })
    if (init?.method === 'POST') return jsonResponse(409, {})
    if (!init?.method || init.method === 'GET') {
      return jsonResponse(200, {
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        metadata: { name: 'agent-workspace-assistant-app-builder', resourceVersion: '9' },
        roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'cluster-admin' },
        subjects: [],
      })
    }
    return jsonResponse(200, {})
  })
  assert.equal(
    await mismatchMod.grantAppBuilderRole('c-1', {
      name: 'workspace-assistant',
      uid: '12345678-1234-1234-1234-1234567890ab',
    }),
    false,
  )
  assert.equal(mismatchCalls.map(c => c.method).join(','), 'POST,GET')

  const forbiddenMod = await loadBootstrap(async () => jsonResponse(403, {}))
  assert.equal(
    await forbiddenMod.grantAppBuilderRole('c-1', {
      name: 'workspace-assistant',
      uid: '12345678-1234-1234-1234-1234567890ab',
    }),
    false,
  )
})

test('ensureWorkspaceAgent binds railgrid:app-builder on fresh creation only', async () => {
  const createdCalls = []
  const createdMod = await loadBootstrap(async (url, init) => {
    createdCalls.push({ url, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(init.body) : null })
    if (url.endsWith('/agents') && !init?.method) return jsonResponse(200, { items: [] })
    if (url.endsWith('/models')) return jsonResponse(200, { items: [{ metadata: { name: 'gpt-6-luna' }, spec: { default: true } }] })
    if (url.endsWith('/agents') && init?.method === 'POST') {
      return jsonResponse(201, {
        metadata: { name: 'workspace-assistant', uid: '12345678-1234-1234-1234-1234567890ab' },
      })
    }
    if (url.endsWith('/clusterrolebindings') && init?.method === 'POST') return jsonResponse(201, {})
    return jsonResponse(404, {})
  })

  const agent = await createdMod.ensureWorkspaceAgent('c-1', [])
  assert.equal(agent, 'workspace-assistant')
  const createdPost = createdCalls.find(c => c.url.endsWith('/agents') && c.method === 'POST')
  assert.equal(createdPost?.body?.spec?.limits?.maxToolTurns, 150)
  assert.ok(createdCalls.some(c => c.url.endsWith('/clusterrolebindings') && c.method === 'POST'))

  const existingCalls = []
  const existingMod = await loadBootstrap(async (url, init) => {
    existingCalls.push({ url, method: init?.method ?? 'GET' })
    if (url.endsWith('/agents') && !init?.method) return jsonResponse(200, { items: [] })
    if (url.endsWith('/models')) return jsonResponse(200, { items: [{ metadata: { name: 'gpt-6-luna' } }] })
    if (url.endsWith('/agents') && init?.method === 'POST') return jsonResponse(409, {})
    if (url.endsWith('/agents/workspace-assistant')) {
      return jsonResponse(200, { spec: { runtime: { model: { modelRef: { name: 'gpt-6-luna' } } } } })
    }
    return jsonResponse(404, {})
  })
  await existingMod.ensureWorkspaceAgent('c-1', [])
  assert.equal(existingCalls.some(c => c.url.includes('clusterrolebindings')), false)
})
