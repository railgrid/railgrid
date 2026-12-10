import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const templateStart = source.indexOf('<template>')
  const templateEnd = source.lastIndexOf('</template>')
  const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''
  const withoutImports = script.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
  const compiled = ts.transpileModule(withoutImports, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
  return { source, script, template, compiled }
}

const composerSFC = splitSFC('./DashboardAgentComposer.vue')
const overviewSFC = splitSFC('../pages/WorkspaceOverviewPage.vue')

function mountComposer({ displayName = '', email = '', boundAddons = ['apps', 'agents', 'edges', 'code'], overlayOpen = false, overlayAvailable = true, initialAgents = [{ name: 'general-assistant', displayName: 'General Assistant' }] } = {}) {
  const pushed = []
  const handoffs = []
  const selectedAgents = []
  let overlayOpened = 0
  let ensureCalls = 0
  const auth = reactive({
    isAuthenticated: true,
    self: displayName ? { displayName, email } : null,
    user: email ? { email, userId: 'u-1' } : null,
    fetchSelf: async () => {},
  })
  const addons = reactive({
    loaded: true,
    withPages: boundAddons.map(name => ({ name })),
  })
  const overlay = reactive({
    scope: 'org-1:ws-1',
    cluster: 'c-1',
    available: overlayAvailable,
    open: overlayOpen,
    agent: initialAgents[0]?.name ?? null,
    agents: initialAgents,
    agentsScope: 'org-1:ws-1',
    agentsLoading: false,
    agentsError: '',
    loadAgents: async () => {},
    select: name => { selectedAgents.push(name) },
    openOverlay: () => { overlayOpened += 1; overlay.open = true },
    close: () => { overlay.open = false },
  })
  const ensureWorkspaceAgent = async (_cluster, existing, preferred) => {
    ensureCalls++
    if (preferred && existing.some(a => a.name === preferred)) return preferred
    return existing[0]?.name || 'workspace-assistant'
  }
  const res = new Function(
    'computed', 'nextTick', 'ref', 'useId', 'watch', 'useRouter',
    'ArrowUpRight', 'Bot', 'Boxes', 'FileText', 'GitBranch', 'Hexagon', 'Network', 'PanelsTopLeft', 'Presentation', 'Table', 'Terminal',
    'AIPrimaryAction', 'chatHandoffKey', 'offerChatHandoff', 'ensureWorkspaceAgent',
    'useScopedNavigation', 'useAddonsStore', 'useAgentsOverlayStore', 'useAuthStore',
    `${composerSFC.compiled}
    return { greeting, userName, actions, collapsed, draft, input, canSend, send, onActionClick, closeOverlay }`,
  )(
    computed, nextTick, ref, () => 'test-id', watch, () => ({ push: async to => { pushed.push(to) } }),
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, (c, u, a) => `${c}:${u}:${a}`, (key, prompt) => { handoffs.push({ key, prompt }) },
    ensureWorkspaceAgent,
    () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    () => addons, () => overlay, () => auth,
  )
  return { auth, addons, overlay, pushed, handoffs, selectedAgents, getOverlayOpened: () => overlayOpened, getEnsureCalls: () => ensureCalls, ...res }
}

test('DashboardAgentComposer personalizes the greeting from displayName or email with a clean fallback', () => {
  assert.equal(
    mountComposer({ displayName: 'Craig Wilhite', email: 'craig@railgrid.ai' }).greeting.value,
    "Good to see you, Craig. What's next?",
  )
  assert.equal(
    mountComposer({ displayName: '', email: 'craig.wilhite@railgrid.ai' }).greeting.value,
    "Good to see you, Craig. What's next?",
  )
  assert.equal(
    mountComposer({ displayName: '', email: '' }).greeting.value,
    "Good to see you. What's next?",
  )
})

test('DashboardAgentComposer prioritizes Studio creation actions and fills up to 4 workspace actions', () => {
  const currentV2 = mountComposer({ boundAddons: ['apps', 'agents', 'edges', 'code', 'infrastructure'] })
  assert.deepEqual(
    currentV2.actions.value.map(a => a.key),
    ['apps', 'agents', 'edges', 'code'],
  )

  const minimal = mountComposer({ boundAddons: ['agents'] })
  assert.deepEqual(
    minimal.actions.value.map(a => a.key),
    ['apps', 'agents', 'mcp'],
  )
})

test('Option 2 DashboardAgentComposer submits every Home prompt straight into Agents chat', async () => {
  const mounted = mountComposer({ displayName: 'Craig Wilhite', email: 'craig@railgrid.ai', boundAddons: ['apps', 'agents', 'documents', 'edges'] })

  mounted.draft.value = 'Inspect the latest deployment'
  await mounted.send()
  assert.deepEqual(mounted.selectedAgents, ['general-assistant'])
  assert.deepEqual(mounted.handoffs, [{ key: 'c-1:u-1:general-assistant', prompt: 'Inspect the latest deployment' }])
  assert.equal(mounted.pushed[0], '/org-1/ws-1/addons/agents/threads/~agent/general-assistant')
  assert.equal(mounted.draft.value, '')

  mounted.draft.value = 'Build an internal expense tracker'
  await mounted.send()
  assert.equal(mounted.handoffs[1].prompt, 'Build an internal expense tracker')
  assert.equal(mounted.pushed[1], '/org-1/ws-1/addons/agents/threads/~agent/general-assistant')

  const appsAction = mounted.actions.value.find(a => a.key === 'apps')
  const docsAction = mounted.actions.value.find(a => a.key === 'documents')
  mounted.onActionClick(appsAction, { metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, button: 0 })
  assert.equal(mounted.getOverlayOpened(), 0)

  let focused = 0
  mounted.input.value = { focus: () => { focused += 1 } }
  mounted.onActionClick(docsAction, { metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, button: 0 })
  assert.equal(mounted.getOverlayOpened(), 1)
  assert.equal(mounted.collapsed.value, true)
  await mounted.closeOverlay()
  assert.equal(mounted.collapsed.value, false)
  assert.equal(focused, 1)

  assert.doesNotMatch(composerSFC.template, /<select/)
  assert.match(composerSFC.template, /Railgrid Studio · New Thread/)
  assert.match(composerSFC.template, /<h1 id="dashboard-agent-heading"/)
  assert.match(composerSFC.template, /id="dashboard-agent-composer"/)
  assert.match(overviewSFC.template, /<div v-else-if="workspace"[\s\S]*<DashboardAgentComposer \/>/)
})

test('Option 2 DashboardAgentComposer bootstraps a default Workspace Assistant when workspace has 0 agents', async () => {
  const mounted = mountComposer({ email: 'craig@railgrid.ai', initialAgents: [] })
  mounted.draft.value = 'Summarize PagerDuty incidents every morning at 8am'
  assert.equal(mounted.canSend.value, true)
  await mounted.send()
  assert.equal(mounted.getEnsureCalls(), 1)
  assert.deepEqual(mounted.selectedAgents, ['workspace-assistant'])
  assert.deepEqual(mounted.handoffs, [{ key: 'c-1:u-1:workspace-assistant', prompt: 'Summarize PagerDuty incidents every morning at 8am' }])
  assert.equal(mounted.pushed[0], '/org-1/ws-1/addons/agents/threads/~agent/workspace-assistant')
})
