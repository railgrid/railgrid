import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const templateStart = source.indexOf('<template>')
  const templateEnd = source.lastIndexOf('</template>')
  const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''
  const withoutImports = script.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
  const compiled = ts.transpileModule(withoutImports, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText.replace(/^export \{\};?\s*$/gm, '')
  return { source, script, template, compiled }
}

const modalSFC = splitSFC('./LocalProjectModal.vue')

function mountModalScript(initialProps = {}) {
  const emitted = []
  const props = {
    open: true,
    client: {},
    agentName: 'agent-1',
    catalog: null,
    canCreateHosted: false,
    connectEdgeHref: '/org-1/ws-1/addons/edges/connect',
    hasConnectedEdge: false,
    editingProject: null,
    ...initialProps,
  }
  const emit = (event, ...args) => {
    emitted.push({ event, args })
  }
  const defineProps = () => props
  const defineEmits = () => emit
  const onMounted = () => {}
  const onBeforeUnmount = () => {}
  const deriveFolderSlug = s => s
  const deriveProjectSlug = s => s
  const EDGE_CONFLICT_RETRY_MESSAGE = 'This edge was modified elsewhere. Close and reopen to reload, then try again.'
  const formatEdgeMutationError = (err, fallback) =>
    err?.status === 409 ? EDGE_CONFLICT_RETRY_MESSAGE : (err instanceof Error && err.message ? err.message : fallback)
  const removeLocalProjectFromSpec = (spec, target) => {
    let folders = [...(spec.folders ?? [])]
    let folderSets = [...(spec.folderSets ?? [])]
    const cascadeRemovedSetIds = []
    if (target.kind === 'set') {
      folderSets = folderSets.filter(s => s.id !== target.id)
    } else {
      folders = folders.filter(f => f.id !== target.id)
      const kept = []
      for (const s of folderSets) {
        if (s.primaryFolderId === target.id || (s.additionalFolderIds ?? []).includes(target.id)) cascadeRemovedSetIds.push(s.id)
        else kept.push(s)
      }
      folderSets = kept
    }
    return { folders, folderSets, cascadeRemovedSetIds }
  }

  const body = modalSFC.compiled
    .replace(/\bconst props = defineProps\(\);/, '')
    .replace(/\bconst emit = defineEmits\(\);/, '')

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'props', 'emit', 'defineProps', 'defineEmits',
    'deriveFolderSlug', 'deriveProjectSlug',
    'EDGE_CONFLICT_RETRY_MESSAGE', 'formatEdgeMutationError', 'removeLocalProjectFromSpec',
    `${body}
    return { createMode, showTargetSwitch, effectiveMode, saving, removing, busy, formError, emptyCopyLead, emptyLinkPrefix, emptyLinkLabel, emptyLinkSuffix, emptyFallbackText, onConnectEdgeClick, requestClose, removeProject }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
    props, emit, defineProps, defineEmits,
    deriveFolderSlug, deriveProjectSlug,
    EDGE_CONFLICT_RETRY_MESSAGE, formatEdgeMutationError, removeLocalProjectFromSpec,
  )

  return { ...state, emitted, props }
}

function makeClickEvent(defaultPrevented = false) {
  let prevented = defaultPrevented
  return {
    preventDefault() { prevented = true },
    get defaultPrevented() { return prevented },
  }
}

test('LocalProjectModal shows target switch when creating hosted-capable project without an Edge catalog', () => {
  const m = mountModalScript({ canCreateHosted: true, catalog: null, editingProject: null })
  assert.equal(m.showTargetSwitch.value, true)
  assert.equal(m.createMode.value, 'cloud')
  assert.equal(m.effectiveMode.value, 'cloud')

  m.createMode.value = 'local'
  assert.equal(m.effectiveMode.value, 'local')
})

test('LocalProjectModal toggles between cloud and local when both hosted and Edge catalog are available', () => {
  const catalog = {
    edgeKind: 'LinuxServer',
    edgeName: 'dev-box',
    folders: [],
    folderSets: [],
    projects: [],
    allSpecFolders: [],
    allSpecFolderSets: [],
  }
  const m = mountModalScript({ canCreateHosted: true, catalog, editingProject: null })
  assert.equal(m.showTargetSwitch.value, true)
  assert.equal(m.effectiveMode.value, 'cloud')

  m.createMode.value = 'local'
  assert.equal(m.effectiveMode.value, 'local')

  m.createMode.value = 'cloud'
  assert.equal(m.effectiveMode.value, 'cloud')
})

test('LocalProjectModal hides target switch when hosted creation is unavailable or editing', () => {
  const catalog = {
    edgeKind: 'LinuxServer',
    edgeName: 'dev-box',
    folders: [],
    folderSets: [],
    projects: [],
    allSpecFolders: [],
    allSpecFolderSets: [],
  }
  const localOnly = mountModalScript({ canCreateHosted: false, catalog, editingProject: null })
  assert.equal(localOnly.showTargetSwitch.value, false)
  assert.equal(localOnly.effectiveMode.value, 'local')

  const editing = mountModalScript({
    canCreateHosted: true,
    catalog,
    editingProject: { kind: 'folder', id: 'app', displayName: 'App', folders: [] },
  })
  assert.equal(editing.showTargetSwitch.value, false)
  assert.equal(editing.effectiveMode.value, 'local')
})

test('onConnectEdgeClick emits connect-edge, closes only when defaultPrevented, and blocks while busy', () => {
  // Plain click intercepted by parent -> emits connect-edge AND close.
  const intercepting = mountModalScript({ canCreateHosted: true, catalog: null })
  const interceptedClick = makeClickEvent(true)
  intercepting.onConnectEdgeClick(interceptedClick)
  assert.deepEqual(intercepting.emitted.map(e => e.event), ['connect-edge', 'close'])

  // Modified / middle click NOT intercepted by parent -> emits connect-edge, stays open.
  const passive = mountModalScript({ canCreateHosted: true, catalog: null })
  const uninterceptedClick = makeClickEvent(false)
  passive.onConnectEdgeClick(uninterceptedClick)
  assert.deepEqual(passive.emitted.map(e => e.event), ['connect-edge'])

  // Busy (saving) -> prevents default and does not emit connect-edge or close.
  const busyModal = mountModalScript({ canCreateHosted: true, catalog: null })
  busyModal.saving.value = true
  const busyClick = makeClickEvent(false)
  busyModal.onConnectEdgeClick(busyClick)
  assert.equal(busyClick.defaultPrevented, true)
  assert.equal(busyModal.emitted.length, 0)
})

test('LocalProjectModal composes empty-state copy cleanly and renders a single link only when href is present', () => {
  const noEdge = mountModalScript({ canCreateHosted: true, catalog: null, hasConnectedEdge: false })
  assert.equal(
    `${noEdge.emptyCopyLead.value}${noEdge.emptyLinkPrefix.value}${noEdge.emptyLinkLabel.value}${noEdge.emptyLinkSuffix.value}`,
    'Local projects run on folders from your own machine. Connect an Edge to get started.',
  )
  assert.equal(noEdge.emptyFallbackText.value, 'Connect an Edge from your workspace to get started.')

  const withEdge = mountModalScript({ canCreateHosted: true, catalog: null, hasConnectedEdge: true })
  assert.equal(
    `${withEdge.emptyCopyLead.value}${withEdge.emptyLinkPrefix.value}${withEdge.emptyLinkLabel.value}${withEdge.emptyLinkSuffix.value}`,
    'Local projects run through a Harness agent on a connected Edge. Use a Harness agent, or connect a new Edge.',
  )
  assert.equal(withEdge.emptyFallbackText.value, 'Use a Harness agent to get started.')

  assert.match(modalSFC.template, /v-if="showTargetSwitch"/)
  assert.doesNotMatch(modalSFC.template, /v-if="showTargetSwitch && catalog"/)
  assert.equal((modalSFC.template.match(/data-connect-edge-link/g) ?? []).length, 1)
  assert.match(modalSFC.template, /<template v-if="connectEdgeHref">[\s\S]*?<a[\s\S]*?data-connect-edge-link[\s\S]*?<\/a>\{\{ emptyLinkSuffix \}\}<\/template><template v-else>\{\{ emptyFallbackText \}\}<\/template>/)
  assert.doesNotMatch(modalSFC.template, /lp-empty__link--btn/)
  assert.match(modalSFC.template, /:aria-disabled="busy \? 'true' : undefined"/)
  assert.match(modalSFC.template, /:tabindex="busy \? -1 : undefined"/)
})

test('LocalProjectModal.removeProject delegates cascade removal to removeLocalProjectFromSpec and formats 409 conflicts', async () => {
  const spec = {
    folders: [
      { id: 'main', path: '/repos/main' },
      { id: 'docs', path: '/repos/docs' },
    ],
    folderSets: [
      { id: 'combo', primaryFolderId: 'main', additionalFolderIds: ['docs'] },
    ],
  }
  const catalog = {
    edgeKind: 'LinuxServer',
    edgeName: 'dev-box',
    folders: [],
    folderSets: [],
    projects: [],
    allSpecFolders: spec.folders,
    allSpecFolderSets: spec.folderSets,
  }
  let refreshed = 0
  const m = mountModalScript({
    catalog,
    editingProject: { kind: 'folder', id: 'main', displayName: 'Main', folders: [] },
    client: {
      updateLocalProjects: async (_kind, _name, mutate) => {
        const next = mutate(spec)
        spec.folders = next.folders
        spec.folderSets = next.folderSets
      },
      refreshEdges: async () => { refreshed += 1 },
    },
  })
  await m.removeProject()
  assert.equal(refreshed, 1)
  assert.deepEqual(spec.folders.map(f => f.id), ['docs'])
  assert.deepEqual(spec.folderSets, [])
  assert.deepEqual(m.emitted, [
    { event: 'removed', args: [{ kind: 'folder', id: 'main', cascadeRemovedSetIds: ['combo'] }] },
    { event: 'close', args: [] },
  ])

  const conflictModal = mountModalScript({
    catalog,
    editingProject: { kind: 'folder', id: 'docs', displayName: 'Docs', folders: [] },
    client: {
      updateLocalProjects: async () => {
        const err = new Error('conflict')
        err.status = 409
        throw err
      },
      refreshEdges: async () => {},
    },
  })
  await conflictModal.removeProject()
  assert.equal(conflictModal.formError.value, 'This edge was modified elsewhere. Close and reopen to reload, then try again.')
  assert.equal(conflictModal.emitted.length, 0)
})
