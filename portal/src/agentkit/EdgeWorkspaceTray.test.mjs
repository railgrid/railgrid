import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const withoutImports = script.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
  const compiled = ts.transpileModule(withoutImports, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText.replace(/^export \{\};?\s*$/gm, '')
  return { source, script, compiled }
}

const traySFC = splitSFC('./EdgeWorkspaceTray.vue')

function makeCatalog(edgeKind = 'LinuxServer', edgeName = 'deathstar') {
  const appFolder = {
    id: 'app',
    displayName: 'App',
    path: '/srv/app',
    ready: true,
    isGitRepo: true,
    allowDirect: true,
    defaultMode: 'worktree',
  }
  const otherFolder = {
    id: 'other',
    displayName: 'Other',
    path: '/srv/other',
    ready: true,
    isGitRepo: true,
    allowDirect: true,
    defaultMode: 'worktree',
  }
  return {
    edgeKind,
    edgeName,
    folders: [appFolder, otherFolder],
    folderSets: [
      {
        id: 'set-1',
        displayName: 'App + Other',
        primaryFolderId: 'other',
        additionalFolderIds: ['app'],
      },
    ],
    projects: [
      {
        id: 'app',
        kind: 'folder',
        displayName: 'App',
        primaryFolderId: 'app',
        additionalFolderIds: [],
        folders: [appFolder],
        isGitProject: true,
        allowDirectAll: true,
        defaultMode: 'worktree',
      },
      {
        id: 'other',
        kind: 'folder',
        displayName: 'Other',
        primaryFolderId: 'other',
        additionalFolderIds: [],
        folders: [otherFolder],
        isGitProject: true,
        allowDirectAll: true,
        defaultMode: 'worktree',
      },
      {
        id: 'set-1',
        kind: 'set',
        displayName: 'App + Other',
        primaryFolderId: 'other',
        additionalFolderIds: ['app'],
        folders: [otherFolder, appFolder],
        isGitProject: true,
        allowDirectAll: true,
        defaultMode: 'worktree',
      },
    ],
    allSpecFolders: [],
    allSpecFolderSets: [],
  }
}

function mountTrayScript(initialProps = {}) {
  const emitted = []
  const props = reactive({
    client: {
      listWorktrees: async () => ({ worktrees: [] }),
      listBranches: async () => ({ currentBranch: 'main', branches: ['main'] }),
    },
    agentName: 'agent-1',
    catalog: makeCatalog(),
    hostedProjects: [],
    selectedHostedProject: '',
    allowHostedProjectSwitch: true,
    canCreateHostedProject: true,
    connectEdgeHref: '/org-1/ws-1/addons/edges/connect',
    hasConnectedEdge: true,
    allLocalProjects: [],
    canSwitchAgent: false,
    modelValue: { primaryFolderId: 'app', mode: 'worktree' },
    disabled: false,
    ...initialProps,
  })
  const emit = (event, ...args) => {
    emitted.push({ event, args })
  }
  const ensureAgentUIStyles = () => {}
  const onMounted = () => {}
  const onBeforeUnmount = () => {}

  const body = traySFC.compiled
    .replace(/\bconst props = withDefaults\(defineProps\(\), \{[\s\S]*?\}\);/, '')
    .replace(/\bconst emit = defineEmits\(\);/, '')

  const state = new Function(
    'computed', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'props', 'emit', 'ensureAgentUIStyles',
    `${body}
    return {
      openMenu,
      modalOpen,
      editingProject,
      branchesModalOpen,
      branchesByFolder,
      worktrees,
      openCreateProject,
      openEditProject,
      openBranchesModal,
    }`,
  )(
    computed, onBeforeUnmount, onMounted, ref, watch,
    props, emit, ensureAgentUIStyles,
  )

  return { ...state, emitted, props }
}

test('EdgeWorkspaceTray preserves modal, menu, and cached lists when catalog object is replaced with same edge identity', async () => {
  const t = mountTrayScript()
  const project = t.props.catalog.projects[0]

  t.openEditProject(project)
  t.openMenu.value = 'project'
  t.branchesModalOpen.value = true
  t.worktrees.value = [{ name: 'wt-1', path: '/tmp/wt-1' }]
  t.branchesByFolder.value = { app: { currentBranch: 'main', branches: ['main'] } }

  // Simulate a store edges refresh returning a new catalog object with identical identity.
  t.props.catalog = makeCatalog('LinuxServer', 'deathstar')
  await nextTick()

  assert.equal(t.modalOpen.value, true)
  assert.equal(t.editingProject.value, project)
  assert.equal(t.openMenu.value, 'project')
  assert.equal(t.branchesModalOpen.value, true)
  assert.equal(t.worktrees.value.length, 1)
  assert.ok(t.branchesByFolder.value.app)
})

test('EdgeWorkspaceTray closes modals and resets state when agentName or edge identity changes', async () => {
  const t = mountTrayScript()
  const project = t.props.catalog.projects[0]

  const seedOpenState = () => {
    t.openEditProject(project)
    t.openMenu.value = 'project'
    t.branchesModalOpen.value = true
    t.worktrees.value = [{ name: 'wt-1', path: '/tmp/wt-1' }]
    t.branchesByFolder.value = { app: { currentBranch: 'main', branches: ['main'] } }
  }

  // Changing agentName resets everything.
  seedOpenState()
  t.props.agentName = 'agent-2'
  await nextTick()
  assert.equal(t.modalOpen.value, false)
  assert.equal(t.editingProject.value, null)
  assert.equal(t.openMenu.value, null)
  assert.equal(t.branchesModalOpen.value, false)
  assert.equal(t.worktrees.value.length, 0)
  assert.deepEqual(t.branchesByFolder.value, {})

  // Changing catalog.edgeName resets everything.
  seedOpenState()
  t.props.catalog = makeCatalog('LinuxServer', 'nostromo')
  await nextTick()
  assert.equal(t.modalOpen.value, false)
  assert.equal(t.editingProject.value, null)
  assert.equal(t.openMenu.value, null)
  assert.equal(t.branchesModalOpen.value, false)
  assert.equal(t.worktrees.value.length, 0)
  assert.deepEqual(t.branchesByFolder.value, {})

  // Changing catalog.edgeKind resets everything.
  seedOpenState()
  t.props.catalog = makeCatalog('MacOSServer', 'nostromo')
  await nextTick()
  assert.equal(t.modalOpen.value, false)
  assert.equal(t.editingProject.value, null)
  assert.equal(t.openMenu.value, null)
  assert.equal(t.branchesModalOpen.value, false)
  assert.equal(t.worktrees.value.length, 0)
  assert.deepEqual(t.branchesByFolder.value, {})
})

test('EdgeWorkspaceTray does not close an open Create Project modal when catalog finishes initial load on the same agent', async () => {
  const t = mountTrayScript({ catalog: null })
  t.openCreateProject()
  assert.equal(t.modalOpen.value, true)

  t.props.catalog = makeCatalog('LinuxServer', 'deathstar')
  await nextTick()

  assert.equal(t.modalOpen.value, true)
})

test('EdgeWorkspaceTray preserves modal and menu when catalog transiently drops to null and recovers on the same agent', async () => {
  const t = mountTrayScript()
  const project = t.props.catalog.projects[0]

  // Create mode: transient null drop clears cached lists but keeps modal and menu open.
  t.openCreateProject()
  t.openMenu.value = 'project'
  t.worktrees.value = [{ name: 'wt-1', path: '/tmp/wt-1' }]
  t.branchesByFolder.value = { app: { currentBranch: 'main', branches: ['main'] } }

  t.props.catalog = null
  await nextTick()
  assert.equal(t.modalOpen.value, true)
  assert.equal(t.openMenu.value, 'project')
  assert.equal(t.worktrees.value.length, 0)
  assert.deepEqual(t.branchesByFolder.value, {})

  t.props.catalog = makeCatalog('LinuxServer', 'deathstar')
  await nextTick()
  assert.equal(t.modalOpen.value, true)
  assert.equal(t.openMenu.value, 'project')

  // Edit mode: transient null drop and recovery preserves modal and editingProject.
  t.openEditProject(project)
  t.props.catalog = null
  await nextTick()
  assert.equal(t.modalOpen.value, true)
  assert.equal(t.editingProject.value, project)

  t.props.catalog = makeCatalog('LinuxServer', 'deathstar')
  await nextTick()
  assert.equal(t.modalOpen.value, true)
  assert.equal(t.editingProject.value, project)
})

test('EdgeWorkspaceTray preserves branches modal and cache when modelValue is replaced with same project selection', async () => {
  const t = mountTrayScript({
    modelValue: { primaryFolderId: 'app', additionalFolderIds: ['lib'], mode: 'worktree' },
  })
  t.branchesModalOpen.value = true
  t.branchesByFolder.value = { app: { currentBranch: 'main', branches: ['main', 'feat'] } }

  // Adding baseRefs produces a new modelValue object for the same project.
  t.props.modelValue = {
    primaryFolderId: 'app',
    additionalFolderIds: ['lib'],
    mode: 'worktree',
    baseRefs: { app: 'feat' },
  }
  await nextTick()

  assert.equal(t.branchesModalOpen.value, true)
  assert.ok(t.branchesByFolder.value.app)

  // Changing primaryFolderId resets branches modal and cache.
  t.props.modelValue = { primaryFolderId: 'other', mode: 'worktree' }
  await nextTick()

  assert.equal(t.branchesModalOpen.value, false)
  assert.deepEqual(t.branchesByFolder.value, {})

  // Changing folderSetId resets branches modal and cache.
  t.branchesModalOpen.value = true
  t.branchesByFolder.value = { other: { currentBranch: 'main', branches: ['main'] } }
  t.props.modelValue = { primaryFolderId: 'other', folderSetId: 'set-1', mode: 'worktree' }
  await nextTick()

  assert.equal(t.branchesModalOpen.value, false)
  assert.deepEqual(t.branchesByFolder.value, {})

  // Changing additionalFolderIds resets branches modal and cache.
  t.branchesModalOpen.value = true
  t.branchesByFolder.value = { app: { currentBranch: 'main', branches: ['main'] } }
  t.props.modelValue = { primaryFolderId: 'app', additionalFolderIds: ['lib', 'web'], mode: 'worktree' }
  await nextTick()

  assert.equal(t.branchesModalOpen.value, false)
  assert.deepEqual(t.branchesByFolder.value, {})
})
