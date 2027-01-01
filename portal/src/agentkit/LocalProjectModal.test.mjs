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
  const dragCarriesFiles = () => false
  const chunkProjectUploadFiles = files => (files.length ? [files] : [])
  const deriveDisplayNameFromSource = s => s
  const encodeProjectUploadFile = async entry => ({ name: entry.path, content: 'ok' })
  const extractDroppedProjectFiles = async () => ({ files: [], hasDirectories: false })
  const formatOversizedUploadError = (items) => `Oversized: ${items.map(i => i.path).join(', ')}`
  const formatUploadByteSize = b => `${b} B`
  const parseGitHubRepoInput = (raw) => {
    const clean = (raw || '').trim().replace(/^https?:\/\/(?:www\.)?github\.com\//i, '').replace(/\.git$/i, '').replace(/\/+$/, '')
    const parts = clean.split('/')
    if (parts.length === 2 && parts[0] && parts[1]) return { owner: parts[0], repo: parts[1], fullName: `${parts[0]}/${parts[1]}` }
    if (parts.length >= 4 && parts[2] === 'tree') {
      return { owner: parts[0], repo: parts[1], fullName: `${parts[0]}/${parts[1]}`, branch: parts[3], ...(parts.length > 4 ? { path: parts.slice(4).join('/') } : {}) }
    }
    return null
  }
  const prepareProjectUploadFiles = (candidates) => ({
    files: candidates.map(c => ({ path: c.relativePath || c.file.name, file: c.file, size: c.file.size })),
    skippedIgnored: 0,
    skippedIgnoredGroups: [],
    oversized: [],
    totalBytes: candidates.reduce((acc, c) => acc + c.file.size, 0),
    batchCount: candidates.length ? 1 : 0,
    rootFolderName: '',
  })
  const validatePreparedProjectUpload = async (prepared) => prepared

  const body = modalSFC.compiled
    .replace(/\bconst props = defineProps\(\);/, '')
    .replace(/\bconst emit = defineEmits\(\);/, '')

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'props', 'emit', 'defineProps', 'defineEmits',
    'deriveFolderSlug', 'deriveProjectSlug',
    'EDGE_CONFLICT_RETRY_MESSAGE', 'formatEdgeMutationError', 'removeLocalProjectFromSpec',
    'dragCarriesFiles',
    'chunkProjectUploadFiles', 'deriveDisplayNameFromSource', 'encodeProjectUploadFile',
    'extractDroppedProjectFiles', 'formatOversizedUploadError', 'formatUploadByteSize', 'parseGitHubRepoInput',
    'prepareProjectUploadFiles', 'validatePreparedProjectUpload',
    `${body}
    return {
      createMode, cloudStep, attachedSource, cloudDisplayName, showTargetSwitch, effectiveMode,
      canImportHosted, isCloudSubView, showCloudNameInput, showStartBlank, cloudSubmitLabel,
      templateMode, devTemplates, templatesLoading, loadDevTemplates, showTemplateSelector, templateOptions, selectedTemplateHint,
      importRepos, codeConnections, gitSearch, inlineGitCandidate, showGitEmptyState,
      gitImportMode, gitBranch, gitPath, gitIncludePathsText, gitPublishMode, gitBaseBranch, gitWorkflowFile, gitPackagePrefix,
      discoveryLoading, discoveryError, discoveryResult, discoveredCandidates, selectedCandidatePaths,
      activeSelectedCandidates, isMultiCandidateSelection, canSubmitCloud,
      saving, removing, busy, formError,
      emptyCopyLead, emptyLinkPrefix, emptyLinkLabel, emptyLinkSuffix, emptyFallbackText,
      onConnectEdgeClick, onConnectCodeClick, requestClose, removeProject,
      openAddSource, startBlankCloud, selectWorkspaceRepo, selectInlineGitRepo,
      runMonorepoDiscovery, toggleCandidatePath, setGitImportMode, repoUsageBadge, repoMatchesParsedGit,
      acceptUploadSelection, removeAttachedSource, saveHosted,
    }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, watch,
    props, emit, defineProps, defineEmits,
    deriveFolderSlug, deriveProjectSlug,
    EDGE_CONFLICT_RETRY_MESSAGE, formatEdgeMutationError, removeLocalProjectFromSpec,
    dragCarriesFiles,
    chunkProjectUploadFiles, deriveDisplayNameFromSource, encodeProjectUploadFile,
    extractDroppedProjectFiles, formatOversizedUploadError, formatUploadByteSize, parseGitHubRepoInput,
    prepareProjectUploadFiles, validatePreparedProjectUpload,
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

test('LocalProjectModal uses Variant B source-first flow with Start blank, Git import, and upload', async () => {
  const createdCalls = []
  const registeredCalls = []
  const uploadedCalls = []
  const templateCalls = []
  const eventOrder = []
  const client = {
    listDevelopmentTemplates: async () => [
      { name: 'simple-webapp', displayName: 'Simple Web App', description: 'Single-container web app' },
      { name: 'application', displayName: 'Application', description: 'Full-stack web + api + Postgres' },
    ],
    setHostedProjectTemplate: async (projectName, input) => {
      eventOrder.push(`template:${projectName}:${input.auto ? 'auto' : input.template}`)
      templateCalls.push({ projectName, input })
      return { template: input.auto ? 'application' : input.template, source: input.auto ? 'inferred' : undefined }
    },
    listImportRepositories: async () => [{ ref: 'billing-ui', name: 'acme/billing-ui', connectionRef: 'github-acme' }],
    listCodeConnections: async () => [{ name: 'github-acme', owner: 'acme', ready: true }],
    registerExistingRepository: async (input) => {
      registeredCalls.push(input)
      return { ref: 'ops-portal', name: 'ops-portal' }
    },
    createHostedProject: async (input) => {
      eventOrder.push('create')
      createdCalls.push(input)
      return { name: 'proj-1', displayName: typeof input === 'string' ? input : input.displayName }
    },
    uploadHostedProjectFiles: async (projectName, files) => {
      eventOrder.push(`upload:${projectName}`)
      uploadedCalls.push({ projectName, files })
      return { files: [] }
    },
    refreshProjects: async () => {},
  }

  const m = mountModalScript({ canCreateHosted: true, client })
  assert.equal(m.canImportHosted.value, true)
  assert.equal(m.cloudStep.value, 'main')
  assert.equal(m.showCloudNameInput.value, false)
  assert.equal(m.showStartBlank.value, true)

  // Start blank reveals name input inline and defaults template to none
  m.startBlankCloud()
  assert.equal(m.cloudStep.value, 'blank')
  assert.equal(m.showCloudNameInput.value, true)
  assert.equal(m.showStartBlank.value, false)
  assert.equal(m.templateMode.value, '')

  // Selecting an unclaimed workspace repo attaches it, defaults to auto-detect, and runs post-import assessment
  m.selectWorkspaceRepo({ ref: 'billing-ui', name: 'acme/billing-ui', connectionRef: 'github-acme' })
  assert.equal(m.attachedSource.value.kind, 'git')
  assert.equal(m.templateMode.value, 'auto')
  assert.equal(m.cloudSubmitLabel.value, 'Import Project')
  eventOrder.length = 0
  await m.saveHosted()
  assert.equal(createdCalls[0].existingRepositoryRef, 'billing-ui')
  assert.equal(createdCalls[0].templateName, undefined)
  assert.deepEqual(eventOrder, ['create', 'template:proj-1:auto'])
  assert.deepEqual(templateCalls[0], { projectName: 'proj-1', input: { auto: true } })
  assert.deepEqual(m.emitted.find(e => e.event === 'created-hosted')?.args, ['proj-1', { imported: true }])

  // Inline GitHub repo registration with explicit template passes templateName directly
  const m2 = mountModalScript({ canCreateHosted: true, client })
  m2.codeConnections.value = [{ name: 'github-acme', owner: 'acme', ready: true }]
  m2.gitSearch.value = 'https://github.com/acme/ops-portal'
  assert.deepEqual(m2.inlineGitCandidate.value, { owner: 'acme', repo: 'ops-portal', fullName: 'acme/ops-portal' })
  m2.selectInlineGitRepo()
  m2.templateMode.value = 'application'
  eventOrder.length = 0
  await m2.saveHosted()
  assert.deepEqual(registeredCalls[0], { connectionRef: 'github-acme', owner: 'acme', repo: 'ops-portal', connectionOwner: 'acme' })
  assert.equal(createdCalls[1].templateName, 'application')
  assert.deepEqual(eventOrder, ['create'])

  // Upload folder creates project WITHOUT templateName, uploads files, then auto-assesses template
  const m3 = mountModalScript({ canCreateHosted: true, client })
  await m3.acceptUploadSelection([{ file: new File(['hello'], 'index.ts'), relativePath: 'my-app/index.ts' }], true)
  assert.equal(m3.attachedSource.value.kind, 'upload')
  assert.equal(m3.templateMode.value, 'auto')
  assert.equal(m3.cloudSubmitLabel.value, 'Create & Upload')
  m3.cloudDisplayName.value = 'My App'
  eventOrder.length = 0
  await m3.saveHosted()
  assert.equal(createdCalls[2].templateName, undefined)
  assert.equal(uploadedCalls.length, 1)
  assert.equal(uploadedCalls[0].projectName, 'proj-1')
  assert.deepEqual(eventOrder, ['create', 'upload:proj-1', 'template:proj-1:auto'])
  assert.deepEqual(m3.emitted.find(e => e.event === 'created-hosted')?.args, ['proj-1', { imported: true }])

  // Skip template leaves project without calling setHostedProjectTemplate
  const m4 = mountModalScript({ canCreateHosted: true, client })
  m4.selectWorkspaceRepo({ ref: 'billing-ui', name: 'acme/billing-ui', connectionRef: 'github-acme' })
  m4.templateMode.value = ''
  eventOrder.length = 0
  await m4.saveHosted()
  assert.equal(createdCalls[3].templateName, undefined)
  assert.deepEqual(eventOrder, ['create'])

  // Switching Cloud (blank with explicit template) -> Local -> Cloud preserves the explicit template
  assert.match(modalSFC.template, /if \(!attachedSource && cloudStep === 'blank' && templateMode === 'auto'\) templateMode = ''/)
})

test('LocalProjectModal supports monorepo discovery, multi-project import, usage badges, and subpath scaffolding', async () => {
  const createdCalls = []
  const discoveryCalls = []
  const client = {
    listImportRepositories: async () => [{
      ref: 'my-monorepo',
      name: 'acme/my-monorepo',
      connectionRef: 'github-acme',
      defaultBranch: 'main',
      projectCount: 1,
      projects: [{ name: 'docs-site', path: 'apps/docs', branch: 'main' }],
    }],
    discoverMonorepo: async (input) => {
      discoveryCalls.push(input)
      return {
        repositoryRef: 'my-monorepo',
        branch: 'main',
        workspaceFiles: ['pnpm-workspace.yaml', 'package.json', 'pnpm-lock.yaml'],
        candidates: [
          { path: 'apps/docs', suggestedName: 'docs', displayName: 'Docs', existingProject: 'docs-site' },
          { path: 'apps/web', suggestedName: 'web', displayName: 'Web App', suggestedTemplate: 'simple-webapp', includePaths: ['pnpm-workspace.yaml', 'packages/ui/**'] },
          { path: 'services/api', suggestedName: 'api', displayName: 'API Service', suggestedTemplate: 'application', includePaths: ['pnpm-workspace.yaml', 'packages/shared/**'] },
        ],
      }
    },
    createHostedProject: async (input) => {
      createdCalls.push(input)
      return { name: input.path.replace(/\//g, '-'), displayName: input.displayName }
    },
    refreshProjects: async () => {},
  }

  const m = mountModalScript({ canCreateHosted: true, client })
  assert.deepEqual(m.repoUsageBadge({ ref: 'my-monorepo', projectCount: 1, projects: [{ name: 'docs-site', path: 'apps/docs' }] }), {
    label: '1 project',
    title: 'Used by: docs-site (apps/docs)',
    used: true,
  })
  assert.equal(m.repoUsageBadge({ ref: 'fresh-repo', projectCount: 0 }).label, 'Available')
  assert.equal(
    m.repoMatchesParsedGit(
      { ref: 'short-ref', name: 'my-monorepo', htmlURL: 'https://github.com/acme/my-monorepo' },
      { fullName: 'acme/my-monorepo' },
    ),
    true,
  )
  assert.equal(
    m.repoMatchesParsedGit(
      { ref: 'other-ref', name: 'other', htmlURL: 'https://github.com/acme/other' },
      { fullName: 'acme/my-monorepo' },
    ),
    false,
  )

  m.selectWorkspaceRepo({ ref: 'my-monorepo', name: 'acme/my-monorepo', connectionRef: 'github-acme', defaultBranch: 'main' })
  await new Promise(r => setTimeout(r, 0))
  assert.deepEqual(discoveryCalls, [{ existingRepositoryRef: 'my-monorepo', branch: 'main' }])
  assert.equal(m.discoveredCandidates.value.length, 3)

  // Already-imported candidate cannot be toggled.
  m.toggleCandidatePath(m.discoveredCandidates.value[0])
  assert.equal(m.selectedCandidatePaths.value.includes('apps/docs'), false)

  // Multi-select both remaining apps and batch import.
  m.toggleCandidatePath(m.discoveredCandidates.value[2])
  assert.equal(m.isMultiCandidateSelection.value, true)
  assert.equal(m.cloudSubmitLabel.value, 'Import 2 Projects')
  await m.saveHosted()
  assert.equal(createdCalls.length, 2)
  assert.equal(createdCalls[0].existingRepositoryRef, 'my-monorepo')
  assert.equal(createdCalls[0].path, 'apps/web')
  assert.deepEqual(createdCalls[0].includePaths, ['pnpm-workspace.yaml', 'packages/ui/**'])
  assert.equal(createdCalls[1].path, 'services/api')
  assert.equal(createdCalls[1].templateName, 'application')

  // Subpath scaffold mode creates a new app into apps/<slug> of existing repo with an explicit template (never 'auto').
  const m2 = mountModalScript({ canCreateHosted: true, client })
  m2.devTemplates.value = [
    { name: 'simple-webapp', displayName: 'Simple Web App', browserPreview: true },
    { name: 'application', displayName: 'Application', browserPreview: true },
  ]
  m2.selectWorkspaceRepo({ ref: 'my-monorepo', name: 'acme/my-monorepo', connectionRef: 'github-acme', defaultBranch: 'main' })
  await new Promise(r => setTimeout(r, 0))
  m2.setGitImportMode('scaffold')
  assert.equal(m2.templateMode.value, 'simple-webapp')
  assert.equal(m2.templateOptions.value.some(o => o.value === 'auto'), false)
  m2.cloudDisplayName.value = 'Billing Admin'
  m2.gitPath.value = 'apps/billing-admin'
  m2.gitIncludePathsText.value = 'pnpm-workspace.yaml, packages/ui/**'
  await m2.saveHosted()
  assert.equal(createdCalls.length, 3)
  assert.equal(createdCalls[2].existingRepositoryRef, 'my-monorepo')
  assert.equal(createdCalls[2].path, 'apps/billing-admin')
  assert.equal(createdCalls[2].templateName, 'simple-webapp')
  assert.deepEqual(createdCalls[2].includePaths, ['pnpm-workspace.yaml', 'packages/ui/**'])
})

test('LocalProjectModal keeps modal open on partial batch failure, marks created candidates, and avoids stale discovery/registration races', async () => {
  let attempt = 0
  const createdPayloads = []
  let registerCalls = 0
  let resolveDiscovery = null
  const client = {
    listDevelopmentTemplates: async () => [{ name: 'simple-webapp', displayName: 'Simple Web App', browserPreview: true }],
    registerExistingRepository: async (input) => {
      registerCalls += 1
      assert.equal(input.connectionOwner, 'acme')
      return { ref: 'reg-mono', name: input.repo }
    },
    discoverMonorepo: async () => new Promise(resolve => { resolveDiscovery = resolve }),
    createHostedProject: async (input) => {
      createdPayloads.push(input)
      attempt += 1
      if (attempt === 2) throw new Error('temporary 500 on api')
      return { name: `created-${attempt}`, displayName: input.displayName }
    },
    refreshProjects: async () => {},
  }

  const m = mountModalScript({ canCreateHosted: true, client })
  m.codeConnections.value = [{ name: 'gh', owner: 'acme', ready: true }]
  m.gitSearch.value = 'acme/mono'
  m.selectInlineGitRepo()
  m.gitWorkflowFile.value = '.github/workflows/hidden.yaml'
  m.gitPackagePrefix.value = 'hidden/pkg'
  m.templateMode.value = 'application'

  // Inline registration is persisted on attachedSource after first saveHosted failure so retry does not re-register.
  const failingClient = {
    registerExistingRepository: async (input) => {
      registerCalls += 1
      return { ref: 'reg-mono', name: input.repo }
    },
    createHostedProject: async () => { throw new Error('create failed once') },
    refreshProjects: async () => {},
  }
  const mReg = mountModalScript({ canCreateHosted: true, client: failingClient })
  mReg.codeConnections.value = [{ name: 'gh', owner: 'acme', ready: true }]
  mReg.gitSearch.value = 'acme/mono'
  mReg.selectInlineGitRepo()
  await mReg.saveHosted()
  assert.equal(registerCalls, 1)
  assert.equal(mReg.attachedSource.value.existingRef, 'reg-mono')
  assert.equal(mReg.attachedSource.value.inlineRegister, false)
  await mReg.saveHosted()
  assert.equal(registerCalls, 1)

  // Discovery clears stale candidates immediately, gates canSubmitCloud while loading, and drops stale gitPath on re-scan.
  m.discoveryResult.value = {
    repositoryRef: 'old',
    candidates: [{ path: 'apps/stale', suggestedName: 'stale', displayName: 'Stale' }],
  }
  m.selectedCandidatePaths.value = ['apps/stale']
  m.gitPath.value = 'apps/stale'
  const scanPromise = m.runMonorepoDiscovery({ ensureRegistered: true })
  assert.equal(m.discoveryLoading.value, true)
  assert.equal(m.canSubmitCloud.value, false)
  assert.equal(m.discoveryResult.value, null)
  assert.deepEqual(m.selectedCandidatePaths.value, [])
  await new Promise(r => setTimeout(r, 0))
  resolveDiscovery({
    repositoryRef: 'reg-mono',
    branch: 'release-2',
    candidates: [
      { path: 'apps/web', suggestedName: 'web', displayName: 'Web', suggestedTemplate: 'simple-webapp' },
      { path: 'apps/api', suggestedName: 'api', displayName: 'API', suggestedTemplate: 'application' },
    ],
  })
  await scanPromise
  assert.equal(m.discoveryLoading.value, false)
  assert.deepEqual(m.selectedCandidatePaths.value, ['apps/web'])

  // Multi-select both and trigger partial failure (apps/web succeeds, apps/api fails).
  // Re-run with distinct includePaths to verify remaining single candidate syncs both name and includePaths.
  m.discoveryResult.value = {
    repositoryRef: 'reg-mono',
    branch: 'release-2',
    candidates: [
      { path: 'apps/web', suggestedName: 'web', displayName: 'Web', suggestedTemplate: 'simple-webapp', includePaths: ['packages/ui/**'] },
      { path: 'apps/api', suggestedName: 'api', displayName: 'API', suggestedTemplate: 'application', includePaths: ['packages/shared/**'] },
    ],
  }
  m.selectedCandidatePaths.value = ['apps/web', 'apps/api']
  assert.equal(m.isMultiCandidateSelection.value, true)
  // Stale hidden manual fields must not leak into batch or single-candidate discover submits.
  m.gitPublishMode.value = 'pullRequest'
  m.gitBaseBranch.value = 'develop'
  m.gitIncludePathsText.value = 'packages/stale/**'
  await m.saveHosted()
  assert.equal(createdPayloads.length, 2)
  // Hidden manual fields and hidden explicitTemplate must not leak into batch discover submits.
  assert.equal(createdPayloads[0].templateName, 'simple-webapp')
  assert.equal(createdPayloads[0].workflowFile, undefined)
  assert.equal(createdPayloads[0].packagePrefix, undefined)
  assert.equal(createdPayloads[0].publishMode, undefined)
  assert.equal(createdPayloads[0].baseBranch, undefined)
  // Modal stays open (no 'close' emitted), succeeded candidate is marked existingProject and unchecked.
  assert.equal(m.emitted.some(e => e.event === 'close'), false)
  assert.deepEqual(m.emitted.find(e => e.event === 'created-hosted')?.args, ['created-1', { imported: true, batchCount: 1, partialFailure: true }])
  assert.match(m.formError.value, /Imported 1\/2 projects/)
  assert.equal(m.discoveredCandidates.value[0].existingProject, 'created-1')
  assert.deepEqual(m.selectedCandidatePaths.value, ['apps/api'])
  // P1 #25: remaining single candidate auto-syncs cloudDisplayName and gitIncludePathsText without manual edit.
  assert.equal(m.cloudDisplayName.value, 'API')
  assert.equal(m.gitIncludePathsText.value, 'packages/shared/**')

  // Retrying only creates the remaining failed candidate with its own name/includePaths and no hidden publishMode/baseBranch leak.
  m.gitIncludePathsText.value = 'packages/wrong-manual/**'
  await m.saveHosted()
  assert.equal(createdPayloads.length, 3)
  assert.equal(createdPayloads[2].path, 'apps/api')
  assert.equal(createdPayloads[2].displayName, 'API')
  assert.deepEqual(createdPayloads[2].includePaths, ['packages/shared/**'])
  assert.equal(createdPayloads[2].publishMode, undefined)
  assert.equal(createdPayloads[2].baseBranch, undefined)
  assert.equal(m.emitted.some(e => e.event === 'close'), true)

  // repoMatchesParsedGit handles trailing slashes/.git and short spec.name with connectionOwner.
  assert.equal(
    m.repoMatchesParsedGit(
      { ref: 'mono', name: 'mono', htmlURL: 'https://github.com/acme/mono.git/' },
      { fullName: 'acme/mono', owner: 'acme', repo: 'mono' },
    ),
    true,
  )
  assert.equal(
    m.repoMatchesParsedGit(
      { ref: 'mono', name: 'mono' },
      { fullName: 'acme/mono', owner: 'acme', repo: 'mono' },
      'acme',
    ),
    true,
  )
  assert.equal(
    m.repoMatchesParsedGit(
      { ref: 'mono', name: 'mono' },
      { fullName: 'acme/mono', owner: 'acme', repo: 'mono' },
      'other-org',
    ),
    false,
  )
})

test('LocalProjectModal cancels in-flight git discovery on Upload/Blank switch, guards saveHosted on canSubmitCloud, clears stale rescan values, and handles late/missing scaffold templates', async () => {
  // P1 #27: startBlankCloud cancels in-flight discovery so stale scan cannot clobber Blank.
  let resolveScanBlank = null
  const created = []
  const clientBlank = {
    discoverMonorepo: async () => new Promise(resolve => { resolveScanBlank = resolve }),
    createHostedProject: async (input) => {
      created.push(input)
      return { name: 'blank-proj', displayName: typeof input === 'string' ? input : input.displayName }
    },
    refreshProjects: async () => {},
  }
  const mBlank = mountModalScript({ canCreateHosted: true, client: clientBlank })
  mBlank.selectWorkspaceRepo({ ref: 'repo-1', name: 'acme/repo-1', connectionRef: 'gh', defaultBranch: 'main' })
  assert.equal(mBlank.discoveryLoading.value, true)
  // P2 #24: Enter / saveHosted during discoveryLoading must not submit.
  await mBlank.saveHosted()
  assert.equal(created.length, 0)

  mBlank.startBlankCloud()
  assert.equal(mBlank.discoveryLoading.value, false)
  assert.equal(mBlank.attachedSource.value, null)
  assert.equal(mBlank.cloudStep.value, 'blank')
  mBlank.cloudDisplayName.value = 'My Blank'
  assert.equal(mBlank.canSubmitCloud.value, true)
  resolveScanBlank({
    repositoryRef: 'repo-1',
    branch: 'main',
    candidates: [{ path: 'apps/web', suggestedName: 'web', displayName: 'Stale Web' }],
  })
  await new Promise(r => setTimeout(r, 0))
  assert.equal(mBlank.attachedSource.value, null)
  assert.equal(mBlank.cloudDisplayName.value, 'My Blank')
  assert.equal(mBlank.discoveryResult.value, null)

  // P1 #27: acceptUploadSelection cancels in-flight discovery so stale scan cannot clobber Upload.
  let resolveScanUpload = null
  const clientUpload = {
    discoverMonorepo: async () => new Promise(resolve => { resolveScanUpload = resolve }),
    createHostedProject: async (input) => {
      created.push(input)
      return { name: 'upload-proj', displayName: input.displayName }
    },
    refreshProjects: async () => {},
  }
  const mUp = mountModalScript({ canCreateHosted: true, client: clientUpload })
  mUp.selectWorkspaceRepo({ ref: 'repo-1', name: 'acme/repo-1', connectionRef: 'gh', defaultBranch: 'main' })
  assert.equal(mUp.discoveryLoading.value, true)
  await mUp.acceptUploadSelection([{ file: new File(['hi'], 'index.ts'), relativePath: 'index.ts' }], false)
  assert.equal(mUp.discoveryLoading.value, false)
  assert.equal(mUp.attachedSource.value.kind, 'upload')
  assert.equal(mUp.canSubmitCloud.value, true)
  resolveScanUpload({
    repositoryRef: 'repo-1',
    branch: 'main',
    candidates: [{ path: 'apps/web', suggestedName: 'web', displayName: 'Stale Web' }],
  })
  await new Promise(r => setTimeout(r, 0))
  assert.equal(mUp.attachedSource.value.kind, 'upload')
  assert.equal(mUp.discoveryResult.value, null)

  // P2 #25: branch re-scan clears stale cloudDisplayName and gitIncludePathsText.
  let scanCall = 0
  const clientRescan = {
    discoverMonorepo: async () => {
      scanCall += 1
      if (scanCall === 1) {
        return {
          repositoryRef: 'repo-1',
          branch: 'main',
          candidates: [{ path: 'apps/old', suggestedName: 'old', displayName: 'Old App', includePaths: ['packages/old/**'] }],
        }
      }
      return {
        repositoryRef: 'repo-1',
        branch: 'feat',
        candidates: [{ path: 'apps/new', suggestedName: 'new', displayName: 'New App' }],
      }
    },
  }
  const mRescan = mountModalScript({ canCreateHosted: true, client: clientRescan })
  mRescan.selectWorkspaceRepo({ ref: 'repo-1', name: 'acme/repo-1', connectionRef: 'gh', defaultBranch: 'main' })
  await new Promise(r => setTimeout(r, 0))
  assert.equal(mRescan.cloudDisplayName.value, 'Old App')
  assert.equal(mRescan.gitIncludePathsText.value, 'packages/old/**')
  mRescan.gitBranch.value = 'feat'
  await mRescan.runMonorepoDiscovery({ ensureRegistered: true })
  assert.equal(mRescan.cloudDisplayName.value, 'New App')
  assert.equal(mRescan.gitIncludePathsText.value, '')

  // P2 #25: late devTemplates load and missing simple-webapp in scaffold mode.
  let resolveTemplates = null
  const clientScaffold = {
    listDevelopmentTemplates: () => new Promise(resolve => { resolveTemplates = resolve }),
    createHostedProject: async (input) => {
      created.push(input)
      return { name: 'scaf', displayName: input.displayName }
    },
    refreshProjects: async () => {},
  }
  const mScaf = mountModalScript({ canCreateHosted: true, client: clientScaffold })
  const tmplPromise = mScaf.loadDevTemplates()
  mScaf.selectWorkspaceRepo({ ref: 'repo-1', name: 'acme/repo-1', connectionRef: 'gh', defaultBranch: 'main' })
  mScaf.setGitImportMode('scaffold')
  mScaf.cloudDisplayName.value = 'Docs'
  mScaf.gitPath.value = 'apps/docs'
  assert.equal(mScaf.templatesLoading.value, true)
  assert.equal(mScaf.canSubmitCloud.value, false)
  resolveTemplates([{ name: 'custom-web', displayName: 'Custom Web', browserPreview: true }])
  await tmplPromise
  assert.equal(mScaf.templateMode.value, 'custom-web')
  assert.equal(mScaf.canSubmitCloud.value, true)
  await mScaf.saveHosted()
  assert.equal(created.at(-1).templateName, 'custom-web')

  // P2 #24: saveHosted blocks when discover mode has 0 candidates selected.
  const countBefore = created.length
  const mEmpty = mountModalScript({
    canCreateHosted: true,
    client: { discoverMonorepo: async () => ({ repositoryRef: 'r', candidates: [] }) },
  })
  mEmpty.attachedSource.value = { kind: 'git', existingRef: 'r', fullName: 'acme/r', displayName: 'r', meta: '' }
  mEmpty.gitImportMode.value = 'discover'
  mEmpty.discoveryResult.value = { repositoryRef: 'r', candidates: [{ path: 'apps/a', suggestedName: 'a', displayName: 'A' }] }
  mEmpty.selectedCandidatePaths.value = []
  mEmpty.cloudDisplayName.value = 'A'
  assert.equal(mEmpty.canSubmitCloud.value, false)
  await mEmpty.saveHosted()
  assert.equal(created.length, countBefore)

  // Nit: Publish mode FormSelect is wrapped in <div class="lp-field">, not <label class="lp-field">.
  assert.match(modalSFC.template, /<div class="lp-field">\s*<span class="lp-label">Publish mode<\/span>\s*<FormSelect/)
})

test('LocalProjectModal retries target_exists conflicts during Create & Upload with expectedVersions', async () => {
  const calls = []
  let versionLookups = []
  const client = {
    createHostedProject: async (input) => ({ name: 'website', displayName: input.displayName }),
    readHostedProjectFileVersion: async (project, filePath) => {
      versionLookups.push([project, filePath])
      return `ver-${filePath}`
    },
    uploadHostedProjectFiles: async (project, files, opts) => {
      calls.push({ project, names: files.map(f => f.name), opts })
      if (calls.length === 1) {
        const err = new Error('file already exists; read its version before replacing it')
        err.status = 409
        err.conflict = { code: 'target_exists', path: 'README.md', changedFiles: ['README.md', '.gitignore'] }
        throw err
      }
      return { files: files.map(f => ({ path: f.name, size: f.content.length, version: 'v2' })) }
    },
    refreshProjects: async () => {},
  }
  const m = mountModalScript({
    canCreateHosted: true,
    client,
  })
  m.cloudDisplayName.value = 'Website'
  await m.acceptUploadSelection([
    { relativePath: 'website/README.md', file: new File(['hello'], 'README.md') },
    { relativePath: 'website/.gitignore', file: new File(['dist/\n'], '.gitignore') },
    { relativePath: 'website/index.html', file: new File(['<h1>hi</h1>'], 'index.html') },
  ], true)
  await m.saveHosted()
  assert.equal(m.formError.value, '')
  assert.ok(m.emitted.some(e => e.event === 'close'))
  assert.deepEqual(versionLookups, [
    ['website', 'README.md'],
    ['website', '.gitignore'],
  ])
  assert.equal(calls.length, 2)
  assert.equal(calls[0].opts, undefined)
  assert.deepEqual(calls[1].opts, {
    overwrite: true,
    expectedVersions: { 'README.md': 'ver-README.md', '.gitignore': 'ver-.gitignore' },
  })
})
