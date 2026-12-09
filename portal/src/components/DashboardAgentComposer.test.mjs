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

function mountComposer({ displayName = '', email = '', boundAddons = ['apps', 'edges', 'code'], overlayOpen = false, overlayAvailable = true } = {}) {
  const pushed = []
  const handoffs = []
  const selectedAgents = []
  let overlayOpened = 0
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
    agent: 'general-assistant',
    agents: [{ name: 'general-assistant', displayName: 'General Assistant' }],
    agentsScope: 'org-1:ws-1',
    agentsLoading: false,
    agentsError: '',
    loadAgents: async () => {},
    select: name => { selectedAgents.push(name) },
    openOverlay: () => { overlayOpened += 1; overlay.open = true },
    close: () => { overlay.open = false },
  })
  const res = new Function(
    'computed', 'nextTick', 'ref', 'useId', 'watch', 'useRouter',
    'ArrowUpRight', 'Boxes', 'FileText', 'GitBranch', 'Hexagon', 'Network', 'PanelsTopLeft', 'Presentation', 'Table', 'Terminal',
    'AIPrimaryAction', 'chatHandoffKey', 'offerChatHandoff',
    'useScopedNavigation', 'useAddonsStore', 'AGENTS_ADDON', 'useAgentsOverlayStore', 'useAuthStore',
    `${composerSFC.compiled}
    return { greeting, userName, actions, collapsed, draft, input, send, onActionClick, closeOverlay }`,
  )(
    computed, nextTick, ref, () => 'test-id', watch, () => ({ push: async to => { pushed.push(to) } }),
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, (c, u, a) => `${c}:${u}:${a}`, (key, prompt) => { handoffs.push({ key, prompt }) },
    () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    () => addons, 'agents', () => overlay, () => auth,
  )
  return { auth, addons, overlay, pushed, handoffs, selectedAgents, getOverlayOpened: () => overlayOpened, ...res }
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

test('DashboardAgentComposer prioritizes core creation experiences and fills up to 4 workspace actions', () => {
  const currentV2 = mountComposer({ boundAddons: ['apps', 'edges', 'code', 'infrastructure'] })
  assert.deepEqual(
    currentV2.actions.value.map(a => a.key),
    ['apps', 'edges', 'code', 'infrastructure'],
  )

  const withOfficeSuite = mountComposer({ boundAddons: ['apps', 'documents', 'slides', 'sheets', 'edges', 'code'] })
  assert.deepEqual(
    withOfficeSuite.actions.value.map(a => a.key),
    ['apps', 'documents', 'slides', 'sheets'],
  )

  const minimal = mountComposer({ boundAddons: ['apps'] })
  assert.deepEqual(
    minimal.actions.value.map(a => a.key),
    ['apps', 'mcp'],
  )
})

test('DashboardAgentComposer sends directly into full agent chat and expands overlay when branching into supporting add-ons', async () => {
  const mounted = mountComposer({ displayName: 'Craig Wilhite', email: 'craig@railgrid.ai', boundAddons: ['apps', 'edges'] })

  // Submitting from Home navigates directly into full Agent chat with handoff.
  mounted.draft.value = 'Inspect the latest deployment'
  await mounted.send()
  assert.deepEqual(mounted.selectedAgents, ['general-assistant'])
  assert.deepEqual(mounted.handoffs, [{ key: 'c-1:u-1:general-assistant', prompt: 'Inspect the latest deployment' }])
  assert.deepEqual(mounted.pushed, ['/org-1/ws-1/addons/agents/agents/general-assistant/chat'])
  assert.equal(mounted.draft.value, '')
  assert.equal(mounted.getOverlayOpened(), 0)

  // Clicking a supporting add-on action expands the Agents side panel.
  const appsAction = mounted.actions.value.find(a => a.key === 'apps')
  const mcpAction = mounted.actions.value.find(a => a.key === 'mcp')
  mounted.onActionClick(mcpAction, { metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, button: 0 })
  assert.equal(mounted.getOverlayOpened(), 0)

  // Modifier click (new tab) does not expand the overlay.
  mounted.onActionClick(appsAction, { metaKey: true, ctrlKey: false, shiftKey: false, altKey: false, button: 0 })
  assert.equal(mounted.getOverlayOpened(), 0)

  // Plain click on supporting add-on expands the overlay; closing restores focus to composer.
  let focused = 0
  mounted.input.value = { focus: () => { focused += 1 } }
  mounted.onActionClick(appsAction, { metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, button: 0 })
  assert.equal(mounted.getOverlayOpened(), 1)
  assert.equal(mounted.collapsed.value, true)
  await mounted.closeOverlay()
  assert.equal(mounted.collapsed.value, false)
  assert.equal(focused, 1)

  // Contract checks: hollow Hexagon mark, h1 greeting, preserved composer ID, inert collapse,
  // standard 4px composer with AIPrimaryAction, and clean WorkspaceOverviewPage.
  assert.match(composerSFC.template, /fill="none"[\s\S]*stroke-width="2\.5"/)
  assert.match(composerSFC.template, /<h1 id="dashboard-agent-heading"/)
  assert.match(composerSFC.template, /id="dashboard-agent-composer"/)
  assert.match(composerSFC.template, /:inert="collapsed"/)
  assert.match(composerSFC.template, /<AIPrimaryAction type="submit"/)
  assert.match(composerSFC.source, /border-radius:\s*4px;/)
  assert.match(overviewSFC.template, /<div v-if="workspace && isAddon"[\s\S]*<WorkspaceControlHeader/)
  assert.match(overviewSFC.template, /<div v-else-if="workspace"[\s\S]*<DashboardAgentComposer \/>/)
})
