import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, reactive, ref, shallowRef, watch } from 'vue'

const dir = path.dirname(new URL(import.meta.url).pathname)
const source = readFileSync(path.join(dir, 'agentsOverlay.ts'), 'utf8')
const js = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText

function setup(fetchImpl = async () => new Response('{"items":[]}')) {
  const storage = new Map()
  globalThis.localStorage = {
    getItem: k => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: k => storage.delete(k),
  }
  const tenant = reactive({ orgUUID: 'org-1', activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1' } })
  const addons = reactive({ loaded: true, scope: 'org-1:ws-1', withPages: [{ name: 'agents' }] })
  const auth = reactive({ user: { userId: 'u-1', email: 'u1@example.com' } })
  let factory
  const defineStore = (_id, fn) => { factory = fn; return fn }
  const mod = { exports: {} }
  new Function(
    'exports', 'defineStore', 'computed', 'ref', 'shallowRef', 'watch', 'authFetch', 'useAddonsStore', 'useAuthStore', 'useTenantStore',
    js,
  )(
    mod.exports, defineStore, computed, ref, shallowRef, watch, fetchImpl, () => addons, () => auth, () => tenant,
  )
  return { store: factory(), storage, tenant, addons, auth }
}

test('agentsOverlay coordinates sidePanel width persistence, drafts, and dashboard sends', () => {
  const { store, storage } = setup()
  assert.equal(store.available.value, true)
  assert.equal(store.panelWidthPref.value, 440)

  store.setPanelWidthPref(512.4)
  assert.equal(store.panelWidthPref.value, 512)
  assert.equal(storage.get('railgrid:agents-overlay:width'), '512')

  store.setSidePanel(512, false)
  assert.equal(store.sidePanelWidth.value, 512)
  assert.equal(store.sidePanelFullscreen.value, false)

  store.openWithDraft('Inspect this instance')
  assert.equal(store.open.value, true)
  const draftId = store.pendingDraft.value?.id
  assert.equal(store.pendingDraft.value?.text, 'Inspect this instance')
  store.consumeDraft(draftId + 99)
  assert.ok(store.pendingDraft.value)
  store.consumeDraft(draftId)
  assert.equal(store.pendingDraft.value, null)

  store.close()
  assert.equal(store.open.value, false)

  const origin = { id: 'composer' }
  assert.equal(store.sendFromDashboard('helper', 'Build a dashboard', origin), true)
  assert.equal(store.open.value, true)
  assert.equal(store.agent.value, 'helper')
  assert.equal(store.dashboardOrigin.value, origin)
  const sendId = store.pendingSend.value?.id
  assert.equal(store.pendingSend.value?.text, 'Build a dashboard')
  store.consumeSend(sendId)
  assert.equal(store.pendingSend.value, null)

  store.overlayFailed.value = true
  assert.equal(store.sendFromDashboard('helper', 'Retry', origin), false)
})

test('agentsOverlay clears pending drafts, sends, and dashboard origin when workspace scope changes', async () => {
  const { store, tenant, addons } = setup()
  const origin = { id: 'composer' }
  store.openWithDraft('Inspect app')
  assert.equal(store.sendFromDashboard('helper', 'Deploy now', origin), true)
  assert.ok(store.pendingDraft.value)
  assert.ok(store.pendingSend.value)
  assert.equal(store.dashboardOrigin.value, origin)

  addons.scope = 'org-1:ws-2'
  tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-2' }
  await Promise.resolve()

  assert.equal(store.scope.value, 'org-1:ws-2')
  assert.equal(store.pendingDraft.value, null)
  assert.equal(store.pendingSend.value, null)
  assert.equal(store.dashboardOrigin.value, null)
})

test('agentsOverlay scopes stored agent preference by user + org + workspace and clears pending prompts on user switch', async () => {
  const { store, storage, auth } = setup()
  store.select('helper')
  assert.equal(storage.get('railgrid:agents-overlay:agent:u-1:org-1:ws-1'), 'helper')
  assert.equal(store.agent.value, 'helper')

  const origin = { id: 'composer' }
  assert.equal(store.sendFromDashboard('helper', 'Check status', origin), true)
  assert.ok(store.pendingSend.value)

  auth.user = { userId: 'u-2', email: 'u2@example.com' }
  await Promise.resolve()

  assert.equal(store.pendingSend.value, null)
  assert.equal(store.agent.value, null)
  store.select('builder')
  assert.equal(storage.get('railgrid:agents-overlay:agent:u-2:org-1:ws-1'), 'builder')

  auth.user = { userId: 'u-1', email: 'u1@example.com' }
  await Promise.resolve()
  assert.equal(store.agent.value, 'helper')
})

test('agentsOverlay clears agents/agentsScope and invalidates in-flight loadAgents on user or scope switch', async () => {
  let resolveFetch
  const { store, auth } = setup(() => new Promise(resolve => { resolveFetch = resolve }))
  const inflight = store.loadAgents()
  assert.equal(store.agentsScope.value, 'org-1:ws-1')
  assert.equal(store.agentsLoading.value, true)

  auth.user = { userId: 'u-2', email: 'u2@example.com' }
  await Promise.resolve()
  assert.equal(store.agentsScope.value, '')
  assert.deepEqual(store.agents.value, [])
  assert.equal(store.agentsLoading.value, false)

  resolveFetch(new Response(JSON.stringify({ items: [{ metadata: { name: 'stale-agent' } }] })))
  await inflight
  assert.deepEqual(store.agents.value, [])
  assert.equal(store.agentsScope.value, '')
})

test('agentsOverlay extracts allowed Model runtime names for Home picker scoping', async () => {
  const { store } = setup(async () => new Response(JSON.stringify({
    items: [
      {
        metadata: { name: 'model-agent' },
        spec: {
          displayName: 'Model Agent',
          runtime: {
            type: 'Model',
            model: {
              modelRef: { name: 'gpt-primary' },
              background: { name: 'gpt-mini' },
              fallbacks: [{ name: 'claude-sonnet' }, { name: 'gpt-primary' }],
            },
          },
        },
      },
      {
        metadata: { name: 'harness-agent' },
        spec: {
          displayName: 'Harness Agent',
          runtime: { type: 'Harness' },
        },
      },
      {
        metadata: { name: 'codex-agent' },
        spec: {
          displayName: 'Codex Agent',
          runtime: {
            type: 'Harness',
            harness: {
              edgeRef: { kind: 'LinuxServer', name: 'dev-server' },
              modelRef: { name: 'codex-primary' },
              background: { name: 'codex-fast' },
              models: [{ name: 'codex-astra' }, { name: 'codex-primary' }],
            },
          },
        },
      },
    ],
  })))
  await store.loadAgents()
  assert.deepEqual(store.agents.value, [
    {
      name: 'codex-agent',
      displayName: 'Codex Agent',
      runtimeType: 'Harness',
      defaultModel: 'codex-primary',
      models: ['codex-primary', 'codex-fast', 'codex-astra'],
      harnessEdgeRef: { kind: 'LinuxServer', name: 'dev-server' },
    },
    {
      name: 'harness-agent',
      displayName: 'Harness Agent',
      runtimeType: 'Harness',
    },
    {
      name: 'model-agent',
      displayName: 'Model Agent',
      runtimeType: 'Model',
      defaultModel: 'gpt-primary',
      models: ['gpt-primary', 'gpt-mini', 'claude-sonnet'],
    },
  ])
})

test('agentsOverlay tracks activeSession normalization and clears it on scope or user change', async () => {
  const { store, tenant, addons, auth } = setup()
  assert.equal(store.activeSession.value, null)

  store.setActiveSession({ agent: ' helper ', threadID: ' t-1 ', title: ' Deploy check ' })
  assert.deepEqual(store.activeSession.value, {
    agent: 'helper',
    threadID: 't-1',
    title: 'Deploy check',
  })

  store.setActiveSession({ agent: 'helper', threadID: '', title: '   ' })
  assert.deepEqual(store.activeSession.value, { agent: 'helper' })

  addons.scope = 'org-1:ws-2'
  tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-2' }
  await Promise.resolve()
  assert.equal(store.activeSession.value, null)

  store.setActiveSession({ agent: 'helper', threadID: 't-2', title: 'Next' })
  auth.user = { userId: 'u-2', email: 'u2@example.com' }
  await Promise.resolve()
  assert.equal(store.activeSession.value, null)

  store.setActiveSession({ agent: '   ' })
  assert.equal(store.activeSession.value, null)
})
