import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, reactive, ref, shallowRef, watch } from 'vue'

const dir = path.dirname(new URL(import.meta.url).pathname)
const selectionSource = readFileSync(path.join(dir, '../agentkit/agentSelection.ts'), 'utf8')
const selectionJs = ts.transpileModule(selectionSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText
const selectionMod = { exports: {} }
new Function('exports', selectionJs)(selectionMod.exports)
const { isAgentConditionsReady, pickPreferredAgentName } = selectionMod.exports
const composerSource = readFileSync(path.join(dir, '../agentkit/composer.ts'), 'utf8')
const composerJs = ts.transpileModule(composerSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText
const composerMod = { exports: {} }
new Function('exports', composerJs)(composerMod.exports)
const { isSameAgentKitQuote, MAX_AGENTKIT_QUOTE_CHIPS, sanitizeAgentKitQuotePart } = composerMod.exports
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
  let sessionRevision = 0
  let factory
  const defineStore = (_id, fn) => { factory = fn; return fn }
  const mod = { exports: {} }
  new Function(
    'exports', 'defineStore', 'computed', 'ref', 'shallowRef', 'watch', 'authFetch', 'authSessionRevision', 'useAddonsStore', 'useAuthStore', 'useTenantStore', 'isAgentConditionsReady', 'pickPreferredAgentName', 'isSameAgentKitQuote', 'MAX_AGENTKIT_QUOTE_CHIPS', 'sanitizeAgentKitQuotePart',
    js,
  )(
    mod.exports, defineStore, computed, ref, shallowRef, watch, fetchImpl, () => sessionRevision, () => addons, () => auth, () => tenant, isAgentConditionsReady, pickPreferredAgentName, isSameAgentKitQuote, MAX_AGENTKIT_QUOTE_CHIPS, sanitizeAgentKitQuotePart,
  )
  return { store: factory(), exports: mod.exports, storage, tenant, addons, auth, bumpSession: () => ++sessionRevision }
}

test('preferredOverlayAgentName prioritizes ready preferred agents, then preferred, then first agent', async () => {
  const { exports: mod } = setup()
  const pick = mod.preferredOverlayAgentName
  assert.equal(pick([]), '')
  assert.equal(pick([{ name: 'alpha' }, { name: 'workspace-assistant' }, { name: 'assistant' }]), 'assistant')
  assert.equal(pick([{ name: 'alpha' }, { name: 'workspace-assistant' }]), 'workspace-assistant')
  assert.equal(pick([{ name: 'alpha' }, { name: 'beta' }]), 'alpha')

  // Ready agents take precedence over unhealthy preferred agents.
  assert.equal(
    pick([
      { name: 'alpha', ready: true },
      { name: 'assistant', ready: false },
      { name: 'workspace-assistant', ready: true },
    ]),
    'workspace-assistant',
  )
  assert.equal(
    pick([
      { name: 'alpha', ready: false },
      { name: 'assistant', ready: false },
    ]),
    'assistant',
  )

  // loadAgents derives ready from current Ready + PermissionsReady conditions (ignoring stale observedGeneration).
  const { store } = setup(async () => new Response(JSON.stringify({
    items: [
      {
        metadata: { name: 'assistant', generation: 2 },
        spec: { displayName: 'Assistant' },
        status: {
          conditions: [
            { type: 'Ready', status: 'True', observedGeneration: 1 },
            { type: 'PermissionsReady', status: 'True', observedGeneration: 2 },
          ],
        },
      },
      {
        metadata: { name: 'workspace-assistant', generation: 2 },
        spec: { displayName: 'Workspace Assistant' },
        status: {
          conditions: [
            { type: 'Ready', status: 'True', observedGeneration: 2 },
            { type: 'PermissionsReady', status: 'True', observedGeneration: 2 },
          ],
        },
      },
    ],
  })))
  await store.loadAgents()
  assert.equal(store.agents.value.find(a => a.name === 'assistant')?.ready, false)
  assert.equal(store.agents.value.find(a => a.name === 'workspace-assistant')?.ready, true)
  assert.equal(pick(store.agents.value), 'workspace-assistant')
})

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

test('agentsOverlay accepts structured quote drafts, merges rapid cold-start quotes, and ignores blank quote objects', () => {
  const { store } = setup()
  store.openWithDraft({ quotes: [{ text: '   ' }] })
  assert.equal(store.open.value, false)
  assert.equal(store.pendingDraft.value, null)

  store.openWithDraft({
    quotes: [
      { text: '  First passage  ', source: 'Doc A' },
      { text: 'First passage', source: 'Doc A' },
      { text: 'A1\tB1\n10\t20', label: 'Revenue!A1:B2', source: 'Model · 2×2 cells' },
      { text: '   ' },
    ],
  })
  assert.equal(store.open.value, true)
  assert.equal(store.pendingDraft.value?.text, '')
  assert.deepEqual(store.pendingDraft.value?.quotes, [
    { text: 'First passage', source: 'Doc A' },
    { text: 'A1\tB1\n10\t20', label: 'Revenue!A1:B2', source: 'Model · 2×2 cells' },
  ])

  // A second Ask Agent click before consumeDraft merges and deduplicates instead of overwriting.
  store.openWithDraft({
    text: 'Compare these',
    quotes: [
      { text: 'First passage', source: 'Doc A' },
      { text: 'Third snippet', source: 'Deck B' },
    ],
  })
  assert.equal(store.pendingDraft.value?.text, 'Compare these')
  assert.deepEqual(store.pendingDraft.value?.quotes, [
    { text: 'First passage', source: 'Doc A' },
    { text: 'A1\tB1\n10\t20', label: 'Revenue!A1:B2', source: 'Model · 2×2 cells' },
    { text: 'Third snippet', source: 'Deck B' },
  ])

  // Pending text-only draft followed by a quote draft retains the earlier text and bounds merged length.
  store.consumeDraft(store.pendingDraft.value.id)
  store.openWithDraft('Draft note before quote')
  store.openWithDraft({ quotes: [{ text: 'Attached passage', source: 'Doc C' }] })
  assert.equal(store.pendingDraft.value?.text, 'Draft note before quote')
  assert.deepEqual(store.pendingDraft.value?.quotes, [
    { text: 'Attached passage', source: 'Doc C' },
  ])

  const maxLen = store.MAX_ASSISTANT_DRAFT ?? 8000
  store.openWithDraft({ text: 'x'.repeat(maxLen), quotes: [{ text: 'Second passage', source: 'Doc D' }] })
  assert.equal(store.pendingDraft.value?.text.length, maxLen)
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
              harness: 'codex',
              providerRef: { name: 'codex-cred' },
              defaultModel: 'gpt-5-codex',
              backgroundModel: 'gpt-5-codex-mini',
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
      harness: 'codex',
      harnessProviderRef: 'codex-cred',
      defaultModel: 'gpt-5-codex',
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

test('agentsOverlay pre-loads homeModels and fences responses across session revision changes', async () => {
  let resolveModels
  const { store, bumpSession } = setup(async (url) => {
    if (String(url).endsWith('/models')) {
      return new Promise(resolve => { resolveModels = resolve })
    }
    if (String(url).endsWith('/modelproviders')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'google' }, spec: { type: 'gemini' } }] }), { status: 200 })
    }
    return new Response(JSON.stringify({ items: [] }), { status: 200 })
  })

  const inflight = store.loadHomeModels()
  assert.equal(store.homeModelsLoading.value, true)
  assert.equal(store.homeModelsSettled.value, false)

  bumpSession()
  resolveModels(new Response(JSON.stringify({ items: [{ metadata: { name: 'stale-model' } }] }), { status: 200 }))
  await inflight
  assert.equal(store.homeModelsSettled.value, false)
  assert.deepEqual(store.homeModels.value, [])

  const { store: store2 } = setup(async (url) => {
    if (String(url).endsWith('/models')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'gemini-4-hydrogen' }, spec: { providerRef: { name: 'google' } } }] }), { status: 200 })
    }
    if (String(url).endsWith('/modelproviders')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'google' }, spec: { type: 'gemini' } }] }), { status: 200 })
    }
    return new Response(JSON.stringify({ items: [{ metadata: { name: 'dev-linux' } }] }), { status: 200 })
  })
  await store2.loadHomeModels()
  assert.equal(store2.homeModelsSettled.value, true)
  assert.equal(store2.homeModelsAttempted.value, true)
  assert.equal(store2.homeModels.value.length, 1)
  assert.equal(store2.homeModelProviders.value.length, 1)
  assert.equal(store2.homeEdges.value.length, 3)
  assert.deepEqual(store2.homeEdges.value.map(e => e.kind), ['LinuxServer', 'MacOSServer', 'WindowsServer'])
})

test('agentsOverlay marks homeModelsAttempted on failure and keeps stale models visible during background revisit refresh', async () => {
  const failed = setup(async () => new Response('Forbidden', { status: 403 }))
  await failed.store.loadHomeModels()
  assert.equal(failed.store.homeModelsSettled.value, false)
  assert.equal(failed.store.homeModelsAttempted.value, true)
  assert.equal(failed.store.homeModelsLoading.value, false)
  assert.deepEqual(failed.store.homeModels.value, [])

  let callCount = 0
  let releaseSecondModels
  const refresh = setup(async (url) => {
    if (String(url).endsWith('/models')) {
      callCount += 1
      if (callCount === 1) {
        return new Response(JSON.stringify({ items: [{ metadata: { name: 'model-1' }, spec: { providerRef: { name: 'google' } } }] }), { status: 200 })
      }
      return new Promise(resolve => { releaseSecondModels = resolve })
    }
    if (String(url).endsWith('/modelproviders')) {
      return new Response(JSON.stringify({ items: [{ metadata: { name: 'google' }, spec: { type: 'gemini' } }] }), { status: 200 })
    }
    return new Response(JSON.stringify({ items: [] }), { status: 200 })
  })

  await refresh.store.loadHomeModels()
  assert.equal(refresh.store.homeModelsSettled.value, true)
  assert.equal(refresh.store.homeModelsAttempted.value, true)
  assert.deepEqual(refresh.store.homeModels.value.map(m => m.metadata.name), ['model-1'])

  const revisit = refresh.store.loadHomeModels()
  assert.equal(refresh.store.homeModelsLoading.value, true)
  // Stale-while-revalidate: existing models remain visible with no flash while revisiting.
  assert.equal(refresh.store.homeModelsSettled.value, true)
  assert.equal(refresh.store.homeModelsAttempted.value, true)
  assert.deepEqual(refresh.store.homeModels.value.map(m => m.metadata.name), ['model-1'])

  releaseSecondModels(new Response(JSON.stringify({
    items: [
      { metadata: { name: 'model-1' }, spec: { providerRef: { name: 'google' } } },
      { metadata: { name: 'model-2' }, spec: { providerRef: { name: 'google' } } },
    ],
  }), { status: 200 }))
  await revisit
  assert.equal(refresh.store.homeModelsLoading.value, false)
  assert.equal(refresh.store.homeModelsSettled.value, true)
  assert.deepEqual(refresh.store.homeModels.value.map(m => m.metadata.name), ['model-1', 'model-2'])
})

test('agentsOverlay warm tracking is one-shot and clears synchronously on cluster or user change', async () => {
  const { store, tenant } = setup()
  store.markHomeWarmed()
  assert.equal(store.consumeHomeWarm(), true)
  assert.equal(store.consumeHomeWarm(), false)

  store.markHomeWarmed()
  tenant.activeWorkspace = { uuid: 'ws-1', clusterName: 'c-2' }
  assert.equal(store.consumeHomeWarm(), false)
  assert.equal(store.agentsLoaded.value, false)
  assert.equal(store.homeModelsAttempted.value, false)
})
