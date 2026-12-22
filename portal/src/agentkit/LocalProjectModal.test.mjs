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

  const body = modalSFC.compiled
    .replace(/\bconst props = defineProps\(\);/, '')
    .replace(/\bconst emit = defineEmits\(\);/, '')

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'props', 'emit', 'defineProps', 'defineEmits',
    'deriveFolderSlug', 'deriveProjectSlug',
    `${body}
    return { createMode, showTargetSwitch, effectiveMode, saving, removing, busy, onConnectEdgeClick, requestClose }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
    props, emit, defineProps, defineEmits,
    deriveFolderSlug, deriveProjectSlug,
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
  const m = mountModalScript({ canCreateHosted: true, catalog: null })

  // Plain click intercepted by parent -> emits connect-edge AND close.
  const plain = makeClickEvent(false)
  const intercepting = mountModalScript({ canCreateHosted: true, catalog: null })
  const evPlain = {
    preventDefault() { this.defaultPrevented = true },
    defaultPrevented: true,
  }
  intercepting.onConnectEdgeClick(evPlain)
  assert.deepEqual(intercepting.emitted.map(e => e.event), ['connect-edge', 'close'])

  // Modified / middle click NOT intercepted by parent -> emits connect-edge, stays open.
  m.onConnectEdgeClick(plain)
  assert.deepEqual(m.emitted.map(e => e.event), ['connect-edge'])

  // Busy (saving) -> prevents default and does not emit connect-edge or close.
  const busyModal = mountModalScript({ canCreateHosted: true, catalog: null })
  busyModal.saving.value = true
  const evBusy = makeClickEvent(false)
  busyModal.onConnectEdgeClick(evBusy)
  assert.equal(evBusy.defaultPrevented, true)
  assert.equal(busyModal.emitted.length, 0)
})

test('LocalProjectModal template keeps punctuation adjacent to connect-edge controls and sets busy a11y attrs', () => {
  assert.match(modalSFC.template, /v-if="showTargetSwitch"/)
  assert.doesNotMatch(modalSFC.template, /v-if="showTargetSwitch && catalog"/)
  assert.match(modalSFC.template, />connect a new Edge<\/a><button[\s\S]*?>connect a new Edge<\/button>\./)
  assert.match(modalSFC.template, /:aria-disabled="busy \? 'true' : undefined"/)
  assert.match(modalSFC.template, /:tabindex="busy \? -1 : undefined"/)
})
