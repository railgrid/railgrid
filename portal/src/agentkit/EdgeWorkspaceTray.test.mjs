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
const branchesModalSFC = splitSFC('./ConfigureBranchesModal.vue')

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
      pickBranch,
      onCreatedHosted,
      customBranchCount,
      defaultBaseRefFor,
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

function mountBranchesModalScript(initialProps = {}) {
  const emitted = []
  const props = reactive({
    open: true,
    folders: [
      {
        id: 'app',
        path: '/srv/app',
        ready: true,
        isGitRepo: true,
        currentBranch: 'main',
      },
    ],
    baseRefs: undefined,
    baseRef: undefined,
    branchesByFolder: {},
    branchesLoading: {},
    error: '',
    ...initialProps,
  })
  const emit = (event, ...args) => {
    emitted.push({ event, args })
  }

  const body = branchesModalSFC.compiled
    .replace(/\bconst props = defineProps\(\);/, '')
    .replace(/\bconst emit = defineEmits\(\);/, '')

  const state = new Function(
    'nextTick', 'ref', 'watch', 'props', 'emit',
    `${body}
    return {
      branchQuery,
      currentBranchFor,
      defaultBaseRefFor,
      selectedBranchFor,
      filteredBranches,
      chooseBranch,
    }`,
  )(nextTick, ref, watch, props, emit)

  return { ...state, emitted, props }
}

test('EdgeWorkspaceTray pickBranch and customBranchCount treat defaultBaseRef (origin/main) as default while keeping local main selectable', () => {
  const catalog = makeCatalog()
  catalog.folders[0].currentBranch = 'main'
  const t = mountTrayScript({
    catalog,
    modelValue: { primaryFolderId: 'app', mode: 'worktree' },
  })

  // Loaded runner metadata with remote defaultBaseRef distinct from local currentBranch.
  t.branchesByFolder.value = {
    app: {
      folderId: 'app',
      currentBranch: 'main',
      defaultBranch: 'main',
      defaultBaseRef: 'origin/main',
      branches: [
        { name: 'main', current: true, remote: false },
        { name: 'origin/main', remote: true },
        { name: 'feat/x', remote: false },
      ],
    },
  }

  assert.equal(t.defaultBaseRefFor('app'), 'origin/main')
  assert.equal(t.customBranchCount.value, 0)

  // Explicitly choosing local main records baseRefs: { app: 'main' } and increments customBranchCount.
  t.pickBranch('app', 'main')
  const pickedLocal = t.emitted.at(-1)
  assert.equal(pickedLocal.event, 'update:modelValue')
  assert.deepEqual(pickedLocal.args[0].baseRefs, { app: 'main' })

  t.props.modelValue = pickedLocal.args[0]
  assert.equal(t.customBranchCount.value, 1)

  // Before branchesByFolder is loaded (e.g., before modal opens), any truthy baseRefs still counts as custom.
  t.branchesByFolder.value = {}
  assert.equal(t.customBranchCount.value, 1)

  // Re-populate branchesByFolder and select default origin/main -> clears baseRefs and resets count to 0.
  t.branchesByFolder.value = {
    app: {
      folderId: 'app',
      currentBranch: 'main',
      defaultBranch: 'main',
      defaultBaseRef: 'origin/main',
      branches: [
        { name: 'main', current: true, remote: false },
        { name: 'origin/main', remote: true },
      ],
    },
  }
  t.pickBranch('app', 'origin/main')
  const pickedDefault = t.emitted.at(-1)
  assert.equal(pickedDefault.event, 'update:modelValue')
  assert.equal('baseRefs' in pickedDefault.args[0], false)

  t.props.modelValue = pickedDefault.args[0]
  assert.equal(t.customBranchCount.value, 0)
})

test('EdgeWorkspaceTray falls back to currentBranch when defaultBaseRef is omitted (older runner) or equals currentBranch (local-only repo)', () => {
  const catalog = makeCatalog()
  catalog.folders[0].currentBranch = 'main'
  const t = mountTrayScript({
    catalog,
    modelValue: { primaryFolderId: 'app', mode: 'worktree' },
  })

  // Older runner: no defaultBaseRef field.
  t.branchesByFolder.value = {
    app: {
      folderId: 'app',
      currentBranch: 'main',
      branches: [
        { name: 'main', current: true, remote: false },
        { name: 'origin/main', remote: true },
      ],
    },
  }
  assert.equal(t.defaultBaseRefFor('app'), 'main')

  t.pickBranch('app', 'origin/main')
  t.props.modelValue = t.emitted.at(-1).args[0]
  assert.deepEqual(t.props.modelValue.baseRefs, { app: 'origin/main' })
  assert.equal(t.customBranchCount.value, 1)

  t.pickBranch('app', 'main')
  t.props.modelValue = t.emitted.at(-1).args[0]
  assert.equal('baseRefs' in t.props.modelValue, false)
  assert.equal(t.customBranchCount.value, 0)

  // Local-only repo: defaultBaseRef === currentBranch.
  t.branchesByFolder.value = {
    app: {
      folderId: 'app',
      currentBranch: 'main',
      defaultBaseRef: 'main',
      branches: [
        { name: 'main', current: true, remote: false },
        { name: 'dev', remote: false },
      ],
    },
  }
  t.pickBranch('app', 'dev')
  t.props.modelValue = t.emitted.at(-1).args[0]
  assert.deepEqual(t.props.modelValue.baseRefs, { app: 'dev' })
  assert.equal(t.customBranchCount.value, 1)

  t.pickBranch('app', 'main')
  t.props.modelValue = t.emitted.at(-1).args[0]
  assert.equal('baseRefs' in t.props.modelValue, false)
  assert.equal(t.customBranchCount.value, 0)
})

test('EdgeWorkspaceTray pickBranch keeps explicit ref when branchesByFolder failed to load', () => {
  const catalog = makeCatalog()
  catalog.folders[0].currentBranch = 'main'
  const t = mountTrayScript({
    catalog,
    modelValue: { primaryFolderId: 'app', mode: 'worktree' },
  })

  // branchesByFolder is empty (e.g., listBranches failed); picking local main must NOT strip baseRefs.
  assert.equal(t.defaultBaseRefFor('app'), '')
  t.pickBranch('app', 'main')
  const picked = t.emitted.at(-1)
  assert.equal(picked.event, 'update:modelValue')
  assert.deepEqual(picked.args[0].baseRefs, { app: 'main' })

  t.props.modelValue = picked.args[0]
  assert.equal(t.customBranchCount.value, 1)
})

test('ConfigureBranchesModal selects defaultBaseRef by default and pins Default and HEAD options without duplication', () => {
  const folder = {
    id: 'app',
    path: '/srv/app',
    ready: true,
    isGitRepo: true,
    currentBranch: 'main',
  }

  const m = mountBranchesModalScript({
    folders: [folder],
    branchesByFolder: {
      app: {
        folderId: 'app',
        currentBranch: 'main',
        defaultBranch: 'main',
        defaultBaseRef: 'origin/main',
        branches: [
          { name: 'main', current: true, remote: false },
          { name: 'origin/main', remote: true },
          { name: 'feat/alpha', remote: false },
        ],
      },
    },
  })

  assert.equal(m.defaultBaseRefFor(folder), 'origin/main')
  assert.equal(m.selectedBranchFor(folder), 'origin/main')
  assert.deepEqual(m.filteredBranches(folder), [
    { name: 'origin/main', isDefault: true, isHead: false },
    { name: 'main', isDefault: false, isHead: true },
    { name: 'feat/alpha', isDefault: false, isHead: false },
  ])

  // Explicit local override shows as selected.
  m.props.baseRefs = { app: 'main' }
  assert.equal(m.selectedBranchFor(folder), 'main')

  // Search filters across pinned and non-pinned options.
  m.branchQuery.value = 'main'
  assert.deepEqual(
    m.filteredBranches(folder).map(o => o.name),
    ['origin/main', 'main'],
  )
  m.branchQuery.value = ''

  // Local-only / older runner (defaultBaseRef omitted or equal to currentBranch): pins single HEAD option.
  m.props.baseRefs = undefined
  m.props.branchesByFolder = {
    app: {
      folderId: 'app',
      currentBranch: 'main',
      branches: [
        { name: 'main', current: true, remote: false },
        { name: 'feat/beta', remote: false },
      ],
    },
  }
  assert.equal(m.defaultBaseRefFor(folder), 'main')
  assert.equal(m.selectedBranchFor(folder), 'main')
  assert.deepEqual(m.filteredBranches(folder), [
    { name: 'main', isDefault: false, isHead: true },
    { name: 'feat/beta', isDefault: false, isHead: false },
  ])
})

test('EdgeWorkspaceTray onCreatedHosted ignores partialFailure so modal stays open without navigating away', () => {
  const t = mountTrayScript()
  t.openMenu.value = 'project'
  t.editingProject.value = t.props.catalog.projects[0]

  t.onCreatedHosted('created-1', { imported: true, batchCount: 1, partialFailure: true })
  assert.equal(t.emitted.length, 0)
  assert.equal(t.openMenu.value, 'project')
  assert.ok(t.editingProject.value)

  t.onCreatedHosted('created-1', { imported: true, batchCount: 2 })
  assert.deepEqual(t.emitted, [
    { event: 'update:modelValue', args: [null] },
    { event: 'imported-hosted-project', args: ['created-1'] },
  ])
  assert.equal(t.openMenu.value, null)
  assert.equal(t.editingProject.value, null)
})
