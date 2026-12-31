import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, shallowRef, watch } from 'vue'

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
const selectionSource = readFileSync(new URL('../agentkit/agentSelection.ts', import.meta.url), 'utf8')
const selectionJs = ts.transpileModule(selectionSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText
const selectionMod = { exports: {} }
new Function('exports', selectionJs)(selectionMod.exports)
const { isAgentConditionsReady, pickPreferredAgentName } = selectionMod.exports
const agentsOverlaySource = readFileSync(new URL('../stores/agentsOverlay.ts', import.meta.url), 'utf8')
const agentsOverlayJs = ts.transpileModule(agentsOverlaySource.replace(/^import .*$/gm, ''), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText
const composerSource = readFileSync(new URL('../agentkit/composer.ts', import.meta.url), 'utf8')
const composerMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(composerSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(composerMod, composerMod.exports)
const { normalizeAgentKitCommandID } = composerMod.exports
const modelReasoningSource = readFileSync(new URL('../agentkit/modelReasoning.ts', import.meta.url), 'utf8')
const modelReasoningMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(modelReasoningSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(modelReasoningMod, modelReasoningMod.exports)
const {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} = modelReasoningMod.exports
const modelBrandSource = readFileSync(new URL('../agentkit/modelBrand.ts', import.meta.url), 'utf8')
const modelBrandMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(modelBrandSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(modelBrandMod, modelBrandMod.exports)
const { detectAIModelBrand, harnessLabelForName, isHarnessProviderType, providerTypeForHarness } = modelBrandMod.exports
const modelPreferenceSource = readFileSync(new URL('../agentkit/modelPreference.ts', import.meta.url), 'utf8')
const modelPreferenceMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(modelPreferenceSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(modelPreferenceMod, modelPreferenceMod.exports, id => {
  if (id === './modelReasoning') return modelReasoningMod.exports
  throw new Error(`Unexpected require in modelPreference.ts: ${id}`)
})
const { loadAgentModelPreference, saveAgentModelPreference } = modelPreferenceMod.exports
const modelReadinessSource = readFileSync(new URL('../agentkit/modelReadiness.ts', import.meta.url), 'utf8')
const modelReadinessMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(modelReadinessSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(modelReadinessMod, modelReadinessMod.exports)
const { modelUnreadyMessage } = modelReadinessMod.exports
const noModelsSetupSource = readFileSync(new URL('../agentkit/noModelsSetup.ts', import.meta.url), 'utf8')
const noModelsSetupMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(noModelsSetupSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(noModelsSetupMod, noModelsSetupMod.exports, id => {
  if (id === './modelBrand') return modelBrandMod.exports
  throw new Error(`Unexpected require in noModelsSetup.ts: ${id}`)
})
const { isModelProviderReady, resolveNoModelsSetup, summarizeChatProviders } = noModelsSetupMod.exports
const attachmentTransportSource = readFileSync(new URL('../agentkit/attachmentTransport.ts', import.meta.url), 'utf8')
const attachmentTransportMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(attachmentTransportSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(attachmentTransportMod, attachmentTransportMod.exports)
const { AttachmentHTTPError, createAgentAttachmentTransport } = attachmentTransportMod.exports
const providerUsageSource = readFileSync(new URL('../agentkit/providerUsage.ts', import.meta.url), 'utf8')
const providerUsageMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(providerUsageSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(providerUsageMod, providerUsageMod.exports)
const { fetchClusterProviderUsage, mayReportProviderUsage } = providerUsageMod.exports
const workspaceActionsSource = readFileSync(new URL('../agentkit/workspaceActions.ts', import.meta.url), 'utf8')
const workspaceActionsMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(workspaceActionsSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(workspaceActionsMod, workspaceActionsMod.exports)
const { selectWorkspaceActions } = workspaceActionsMod.exports
const welcomeSource = readFileSync(new URL('../agentkit/welcome.ts', import.meta.url), 'utf8')
const welcomeMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(welcomeSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(welcomeMod, welcomeMod.exports)
const { welcomeFirstName, welcomeGreeting } = welcomeMod.exports
const sseStreamSource = readFileSync(new URL('../portalkit/sseStream.ts', import.meta.url), 'utf8')
const sseStreamMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(sseStreamSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(sseStreamMod, sseStreamMod.exports)
const sseSource = readFileSync(new URL('../agentkit/thread/sse.ts', import.meta.url), 'utf8')
const sseMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(sseSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(sseMod, sseMod.exports, name => {
  if (name === '../../portalkit/sseStream') return sseStreamMod.exports
  throw new Error(`unexpected import ${name}`)
})
const projectImportSource = readFileSync(new URL('../agentkit/projectImport.ts', import.meta.url), 'utf8')
const projectImportMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(projectImportSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(projectImportMod, projectImportMod.exports, name => {
  if (name === './thread/sse') return sseMod.exports
  throw new Error(`unexpected import ${name}`)
})
const edgeWorkspaceSource = readFileSync(new URL('../agentkit/edgeWorkspace.ts', import.meta.url), 'utf8')
const edgeWorkspaceMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(edgeWorkspaceSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(edgeWorkspaceMod, edgeWorkspaceMod.exports, name => {
  if (name === './projectImport') return projectImportMod.exports
  throw new Error(`unexpected import ${name}`)
})
const {
  createClusterEdgeWorkspaceClient,
  edgeFolderCatalogForEdge,
  loadEdgeWorkspaceDefault,
  localProjectCatalogForEdges,
  saveEdgeWorkspaceDefault,
  stripTransientWorkspaceFields,
} = edgeWorkspaceMod.exports
const addonLinksSource = readFileSync(new URL('../addons/addonLinks.ts', import.meta.url), 'utf8')
const addonLinksMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(addonLinksSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(addonLinksMod, addonLinksMod.exports)
const { isPlainClick } = addonLinksMod.exports

function mountComposer(options = {}) {
  const {
    displayName = '',
    email = '',
    boundAddons = ['apps', 'agents', 'edges', 'code'],
    overlayOpen = false,
    overlayAvailable = true,
    addonsLoaded = true,
    addonsError = '',
    preWarmed = false,
    initialAgents = [{
      name: 'general-assistant',
      displayName: 'General Assistant',
      runtimeType: 'Model',
      defaultModel: 'gpt-primary',
      models: ['gpt-primary', 'claude-sonnet'],
    }],
    modelsList = [
      { metadata: { name: 'gpt-primary' }, spec: { displayName: 'GPT-5.2', providerRef: { name: 'openai' }, model: 'gpt-5.2', reasoningEffort: 'medium' } },
      { metadata: { name: 'claude-sonnet' }, spec: { displayName: 'Claude Sonnet 4.6', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-6' } },
      { metadata: { name: 'unconfigured-model' }, spec: { displayName: 'Other Model', providerRef: { name: 'openai' }, model: 'gpt-5' } },
    ],
    providersList = [
      { metadata: { name: 'openai' }, spec: { type: 'openai' } },
      { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
    ],
    skillCatalog = {
      skills: [
        { id: 'system:build-app', name: 'build-app', description: 'Build web apps.', scope: 'system', enabled: true },
        { id: 'workspace:deploy', name: 'deploy', description: 'Deploy services.', scope: 'workspace', enabled: true },
        { id: 'workspace:off', name: 'off', description: 'Disabled.', scope: 'workspace', enabled: false },
      ],
      inputCapabilities: { attachments: true, skills: true, resources: false },
    },
  } = options
  const pushed = []
  const handoffs = []
  const selectedAgents = []
  const fetchedURLs = []
  let overlayOpened = 0
  let ensureCalls = 0
  let loadAgentsCalls = 0
  let retryCalls = 0
  const storage = options.storage ?? new Map()
  globalThis.localStorage = {
    getItem: k => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: k => storage.delete(k),
  }
  const auth = reactive({
    isAuthenticated: true,
    self: displayName ? { displayName, email } : null,
    user: email ? { email, userId: 'u-1' } : null,
    fetchSelf: async () => {},
  })
  const tenant = reactive({
    orgUUID: 'org-1',
    activeWorkspace: { uuid: 'ws-1', clusterName: 'c-1' },
  })
  const effectiveAddons = overlayAvailable ? boundAddons : boundAddons.filter(name => name !== 'agents')
  const addons = reactive({
    loaded: addonsLoaded,
    error: addonsError,
    scope: 'org-1:ws-1',
    withPages: effectiveAddons.map(name => ({ name })),
    retry: async () => {
      retryCalls += 1
      if (options.retryAddonsImpl) return options.retryAddonsImpl(addons)
    },
  })
  const authFetchMock = options.authFetchImpl || (async url => {
    fetchedURLs.push(url)
    if (url.endsWith('/models')) {
      return new Response(JSON.stringify({ items: modelsList }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }
    if (url.endsWith('/modelproviders')) {
      return new Response(JSON.stringify({ items: providersList }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }
    return new Response(JSON.stringify(skillCatalog), { status: 200, headers: { 'Content-Type': 'application/json' } })
  })
  let overlayFactory
  const defineStore = (_id, fn) => { overlayFactory = fn; return fn }
  const overlayMod = { exports: {} }
  new Function(
    'exports', 'defineStore', 'computed', 'ref', 'shallowRef', 'watch', 'authFetch', 'authSessionRevision', 'useAddonsStore', 'useAuthStore', 'useTenantStore', 'isAgentConditionsReady', 'pickPreferredAgentName', 'isSameAgentKitQuote', 'MAX_AGENTKIT_QUOTE_CHIPS', 'sanitizeAgentKitQuotePart',
    agentsOverlayJs,
  )(
    overlayMod.exports, defineStore, computed, ref, shallowRef, watch, authFetchMock, () => 0, () => addons, () => auth, () => tenant,
    isAgentConditionsReady, pickPreferredAgentName,
    () => false, 12, (q) => (q && typeof q === 'object' && typeof q.text === 'string' && q.text.trim() ? { type: 'quote', ...q } : null),
  )
  const rawOverlay = overlayFactory()
  rawOverlay.agents.value = [...initialAgents]
  rawOverlay.agentsScope.value = 'org-1:ws-1'
  rawOverlay.agentsLoaded.value = true
  rawOverlay.open.value = overlayOpen
  if (preWarmed) rawOverlay.markHomeWarmed()
  const reactiveOverlay = reactive(rawOverlay)
  const overlay = new Proxy(reactiveOverlay, {
    get(target, prop, receiver) {
      if (prop === 'loadAgents') {
        return async () => {
          loadAgentsCalls += 1
          if (options.loadAgentsImpl) return options.loadAgentsImpl(target)
        }
      }
      if (prop === 'select') {
        return (name) => {
          selectedAgents.push(name)
          return target.select(name)
        }
      }
      if (prop === 'openOverlay') {
        return () => {
          overlayOpened += 1
          return target.openOverlay()
        }
      }
      return Reflect.get(target, prop, receiver)
    },
    set(target, prop, value, receiver) {
      if (prop === 'cluster') {
        tenant.activeWorkspace = value
          ? { ...(tenant.activeWorkspace || { uuid: 'ws-1' }), clusterName: value }
          : null
        return true
      }
      return Reflect.set(target, prop, value, receiver)
    },
  })
  const ensureWorkspaceAgent = async (_cluster, existing, preferred) => {
    ensureCalls++
    if (preferred && existing.some(a => a.name === preferred)) return preferred
    return existing[0]?.name || 'workspace-assistant'
  }
  let sessionSeq = 0
  const draftReceipts = (parts) => (Array.isArray(parts) ? parts.filter(part => part && part.type === 'attachment' && part.attachment).map(part => part.attachment) : [])
  const draftCommandIDs = (parts) => {
    if (!Array.isArray(parts)) return []
    const seen = new Set()
    const out = []
    for (const part of parts) {
      if (!part || part.type !== 'command' || typeof part.commandID !== 'string') continue
      const id = part.commandID.trim()
      const key = id.toLowerCase()
      if (!id || seen.has(key)) continue
      seen.add(key)
      out.push(id)
    }
    return out
  }
  const newSessionID = () => `chat-test-${++sessionSeq}`
  const res = new Function(
    'computed', 'ref', 'shallowRef', 'watch', 'useRouter',
    'ArrowRight', 'ArrowUpRight', 'Bot', 'Boxes', 'FileText', 'GitBranch', 'Network', 'PanelsTopLeft', 'Presentation', 'Table', 'Terminal', 'X',
    'AIComposer', 'AIPrimaryAction', 'AIConversationComposer', 'AIAgentModelMenu', 'EdgeWorkspaceTray',
    'createClusterEdgeWorkspaceClient', 'edgeFolderCatalogForEdge', 'loadEdgeWorkspaceDefault', 'localProjectCatalogForEdges', 'saveEdgeWorkspaceDefault', 'stripTransientWorkspaceFields',
    'selectWorkspaceActions', 'AINoModelsSetupCard', 'resolveNoModelsSetup', 'summarizeChatProviders', 'AIWelcomeCanvas', 'DashboardHomeEmptyState',
    'welcomeFirstName', 'welcomeGreeting',
    'createAgentAttachmentTransport', 'draftCommandIDs', 'draftReceipts', 'newSessionID', 'normalizeAgentKitCommandID',
    'detectAIModelBrand', 'harnessLabelForName', 'isHarnessProviderType', 'providerTypeForHarness', 'loadAgentModelPreference', 'saveAgentModelPreference', 'modelUnreadyMessage',
    'fetchClusterProviderUsage', 'mayReportProviderUsage',
    'effectiveEffortForModel', 'isUnsupportedReasoningEffort', 'normalizeReasoningEffortMap', 'reasoningEffortLabel', 'reasoningOptionsForModel',
    'authFetch', 'isPlainClick', 'coreAddonScript', 'loadAddonScript', 'chatHandoffKey', 'offerChatHandoff', 'ensureWorkspaceAgent',
    'useScopedNavigation', 'AGENTS_ADDON', 'preferredOverlayAgentName', 'useAgentsOverlayStore', 'useAddonsStore', 'useAuthStore',
    `${composerSFC.compiled}
    return { greeting, userName, actions, hasPausedSideChat, pausedSessionLabel, draft, contentParts, selectedSkills, enabledSkills, composerCommands, skillsAvailable, attachmentsSupported, pendingSessionID, attachmentsPending, homeAttachmentOwnerKey, homeAttachmentsAvailable, homeAttachmentsUnavailableLabel, homeAttachmentsUnavailableReason, homeAttachmentTransport, draftAttachments, homeAgentChoices, homeMenuModels, pickerModels, showModelReasoningPicker, showHomeUnifiedMenu, selectedModelID, selectHomeAgent, selectHomeModel, selectHomeModelAndEffort, openConfigureAgent, homeActiveProviderName, homeUsageProviderNames, homeProviderUsage, loadHomeProviderUsage, activeEdgeCatalog, workspaceLocalProjects, hasConnectedEdge, connectEdgePath, openConnectEdge, homeHostedProjects, showHomeWorkspaceTray, homeEdgeWorkspaceClient, pendingHostedProject, pendingEdgeWorkspace, updateHomeEdgeWorkspace, selectHomeHostedProject, selectHomeLocalProjectOnEdge, modelsSettled, homeMenuPending, workspaceChatModels, chatProviderSummary, showModelsPending, availableHarnessAgent, showNoModelsSetup, noModelsSetupAction, createHarnessAgentPath, input, canSend, send, handleComposerInvokeCommand, openManageSkills, onActionClick, resumeSideChat, dismissSideChat }`,
  )(
    computed, ref, shallowRef, watch, () => ({ push: async to => { pushed.push(to) } }),
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, {}, {}, {}, {},
    createClusterEdgeWorkspaceClient, edgeFolderCatalogForEdge, loadEdgeWorkspaceDefault, localProjectCatalogForEdges, saveEdgeWorkspaceDefault, stripTransientWorkspaceFields,
    selectWorkspaceActions, {}, resolveNoModelsSetup, summarizeChatProviders, {}, {},
    welcomeFirstName, welcomeGreeting,
    createAgentAttachmentTransport, draftCommandIDs, draftReceipts, newSessionID, normalizeAgentKitCommandID,
    detectAIModelBrand, harnessLabelForName, isHarnessProviderType, providerTypeForHarness, loadAgentModelPreference, saveAgentModelPreference, modelUnreadyMessage,
    fetchClusterProviderUsage, mayReportProviderUsage,
    effectiveEffortForModel, isUnsupportedReasoningEffort, normalizeReasoningEffortMap, reasoningEffortLabel, reasoningOptionsForModel,
    authFetchMock, isPlainClick, name => ({ tag: `railgrid-addon-${name}` }), async () => {}, (c, u, a) => `${c}:${u}:${a}`, (key, prompt, _now, skills, contentParts, modelPrefs) => {
      handoffs.push({
        key,
        prompt,
        ...(skills?.length ? { skills } : {}),
        ...(contentParts?.length ? { contentParts } : {}),
        ...(modelPrefs?.model ? { model: modelPrefs.model } : {}),
        ...(modelPrefs?.reasoningEffortByModel ? { reasoningEffortByModel: modelPrefs.reasoningEffortByModel } : {}),
        ...(modelPrefs?.project ? { project: modelPrefs.project } : {}),
        ...(modelPrefs?.edgeWorkspace ? { edgeWorkspace: modelPrefs.edgeWorkspace } : {}),
        ...(modelPrefs?.sessionID ? { sessionID: modelPrefs.sessionID } : {}),
        ...(modelPrefs?.attachments?.length ? { attachments: modelPrefs.attachments } : {}),
      })
    },
    ensureWorkspaceAgent,
    () => ({ scopePath: p => `/org-1/ws-1${p}` }),
    'agents', overlayMod.exports.preferredOverlayAgentName, () => overlay, () => addons, () => auth,
  )
  return { auth, addons, tenant, overlay, pushed, handoffs, fetchedURLs, selectedAgents, getOverlayOpened: () => overlayOpened, getEnsureCalls: () => ensureCalls, getLoadAgentsCalls: () => loadAgentsCalls, getRetryCalls: () => retryCalls, ...res }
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

  mounted.onActionClick(docsAction, { metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, button: 0 })
  assert.equal(mounted.getOverlayOpened(), 1)
  assert.equal(mounted.hasPausedSideChat.value, true)
  assert.equal(mounted.pausedSessionLabel.value, 'Continue side chat with General Assistant')

  mounted.overlay.activeSession = { agent: 'general-assistant', threadID: 't-7', title: 'Release plan' }
  assert.equal(mounted.pausedSessionLabel.value, 'Resume “Release plan”')
  mounted.resumeSideChat()
  assert.equal(mounted.overlay.open, false)
  assert.equal(mounted.pushed.at(-1), '/org-1/ws-1/addons/agents/threads/general-assistant/t-7')

  mounted.overlay.open = true
  mounted.overlay.activeSession = { agent: 'general-assistant' }
  assert.equal(mounted.pausedSessionLabel.value, 'Continue side chat with General Assistant')
  mounted.resumeSideChat()
  assert.equal(mounted.overlay.open, false)
  assert.equal(mounted.pushed.at(-1), '/org-1/ws-1/addons/agents/threads/~agent/general-assistant')

  mounted.overlay.open = true
  mounted.dismissSideChat()
  assert.equal(mounted.overlay.open, false)
  assert.equal(mounted.hasPausedSideChat.value, false)

  assert.doesNotMatch(composerSFC.template, /dashboard-home--collapsed/)
  assert.match(composerSFC.template, /data-testid="home-resume-side-chat"/)

  assert.doesNotMatch(composerSFC.template, /<select/)
  assert.doesNotMatch(composerSFC.template, /Railgrid Studio · New Thread/)
  assert.match(composerSFC.template, /<DashboardHomeEmptyState/)
  assert.match(composerSFC.template, /<AIWelcomeCanvas/)
  assert.match(composerSFC.template, /heading-id="dashboard-agent-heading"/)
  assert.match(composerSFC.template, /<AIComposer/)
  assert.match(composerSFC.template, /<template #editor>/)
  assert.match(composerSFC.template, /<template #primary>/)
  assert.match(composerSFC.template, /<AIConversationComposer/)
  assert.match(composerSFC.template, /id="dashboard-agent-composer"/)
  assert.match(overviewSFC.template, /<AppLayout :full-bleed="Boolean\(workspace && !isAddon\)"/)
  assert.match(overviewSFC.template, /<div v-else-if="workspace" class="workspace-home-surface"[\s\S]*<DashboardAgentComposer \/>/)
  assert.match(overviewSFC.source, /\.workspace-home-surface\b/)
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

test('Home DashboardAgentComposer loads active agent skills, hands off selected skills, and disables /skill when unsupported', async () => {
  const mounted = mountComposer({ email: 'craig@railgrid.ai' })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(mounted.fetchedURLs[0], '/clusters/c-1/apis/agents.ai.railgrid.ai/v1alpha1/agents/general-assistant/skill-catalog')
  assert.deepEqual(mounted.enabledSkills.value.map(s => s.id), ['system:build-app', 'workspace:deploy'])
  assert.deepEqual(mounted.composerCommands.value.map(c => c.id), ['skill'])

  mounted.selectedSkills.value = [{ id: 'workspace:deploy', name: 'deploy', description: 'Deploy services.', scope: 'workspace', enabled: true }]
  mounted.contentParts.value = [
    { type: 'text', text: 'run ' },
    { type: 'skill', skillID: 'workspace:deploy' },
    { type: 'text', text: ' now' },
  ]
  mounted.draft.value = 'run  now'
  assert.equal(mounted.canSend.value, true)
  await mounted.send()
  assert.deepEqual(mounted.handoffs[0], {
    key: 'c-1:u-1:general-assistant',
    prompt: 'run  now',
    skills: ['workspace:deploy'],
    contentParts: [
      { type: 'text', text: 'run ' },
      { type: 'skill', skillID: 'workspace:deploy' },
      { type: 'text', text: ' now' },
    ],
  })
  assert.deepEqual(mounted.selectedSkills.value, [])
  assert.deepEqual(mounted.contentParts.value, [])

  mounted.openManageSkills()
  assert.equal(mounted.pushed.at(-1), '/org-1/ws-1/addons/agents/general-assistant/skills')

  const harnessMounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [{ name: 'codex-bot', displayName: 'Codex Bot', runtimeType: 'Harness' }],
    skillCatalog: { skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(harnessMounted.skillsAvailable.value, false)
  assert.deepEqual(harnessMounted.composerCommands.value, [])
  assert.equal(harnessMounted.showModelReasoningPicker.value, false)
})

test('Home DashboardAgentComposer scopes model+effort picker to Agent models, adjusts stops by provider, and hands off preferences', async () => {
  const mounted = mountComposer({ email: 'craig@railgrid.ai' })
  await new Promise(resolve => setTimeout(resolve, 10))

  assert.match(composerSFC.template, /<AIAgentModelMenu/)
  assert.doesNotMatch(composerSFC.template, /<AIModelReasoningPicker/)
  assert.equal(mounted.showHomeUnifiedMenu.value, true)
  assert.equal(mounted.showModelReasoningPicker.value, true)
  assert.deepEqual(mounted.homeMenuModels.value.map(m => ({ id: m.id, brand: m.brand })), [
    { id: 'gpt-primary', brand: 'openai' },
    { id: 'claude-sonnet', brand: 'anthropic' },
  ])
  assert.deepEqual(mounted.pickerModels.value.map(m => m.id), ['gpt-primary', 'claude-sonnet'])
  assert.equal(mounted.selectedModelID.value, 'gpt-primary')
  const gptChoice = mounted.homeMenuModels.value.find(m => m.id === 'gpt-primary')
  assert.equal(gptChoice?.defaultEffortLabel, 'Medium')
  assert.deepEqual(gptChoice?.effortOptions.map(o => o.value), ['minimal', 'low', 'medium', 'high', 'xhigh'])

  mounted.selectHomeModelAndEffort({ modelID: 'claude-sonnet', effort: 'max' })
  assert.equal(mounted.selectedModelID.value, 'claude-sonnet')
  const claudeChoice = mounted.homeMenuModels.value.find(m => m.id === 'claude-sonnet')
  assert.deepEqual(claudeChoice?.effortOptions.map(o => o.value), ['low', 'medium', 'high', 'max'])
  assert.equal(claudeChoice?.effort, 'max')

  mounted.draft.value = 'Plan our release'
  await mounted.send()

  assert.deepEqual(mounted.handoffs[0], {
    key: 'c-1:u-1:general-assistant',
    prompt: 'Plan our release',
    model: 'claude-sonnet',
    reasoningEffortByModel: { 'claude-sonnet': 'max' },
  })
})

test('Home DashboardAgentComposer supports agent switching and Configure agent navigation in unified menu', () => {
  const mounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [
      {
        name: 'general-assistant',
        displayName: 'General Assistant',
        runtimeType: 'Model',
        defaultModel: 'gpt-primary',
        models: ['gpt-primary'],
      },
      {
        name: 'codex-bot',
        displayName: 'Codex Bot',
        runtimeType: 'Harness',
        harness: 'codex',
      },
    ],
  })

  assert.deepEqual(mounted.homeAgentChoices.value.map(a => ({ name: a.name, brand: a.brand, runtimeType: a.runtimeType })), [
    { name: 'general-assistant', brand: 'openai', runtimeType: 'Model' },
    { name: 'codex-bot', brand: 'openai', runtimeType: 'Harness' },
  ])
  mounted.openConfigureAgent()
  assert.equal(mounted.pushed.at(-1), '/org-1/ws-1/addons/agents/agents/general-assistant/config')

  mounted.selectHomeAgent('codex-bot')
  assert.deepEqual(mounted.selectedAgents, ['codex-bot'])

  mounted.openConfigureAgent()
  assert.equal(mounted.pushed.at(-1), '/org-1/ws-1/addons/agents/agents/codex-bot/config')
})

test('Home DashboardAgentComposer shows smart AI setup card when 0 chat models exist and avoids dead-end composer', async () => {
  assert.match(composerSFC.template, /<AINoModelsSetupCard/)
  assert.match(composerSFC.template, /data-home-no-models/)
  assert.match(composerSFC.template, /:setup-mode="showNoModelsSetup"/)
  assert.match(composerSFC.template, /v-if="showNoModelsSetup"[\s\S]*?v-else-if="showModelsPending"[\s\S]*?<form v-else/)
  assert.match(composerSFC.template, /create an edge CLI agent/)
  assert.match(composerSFC.template, /data-home-models-pending[\s\S]*?role="status"[\s\S]*?aria-label="Loading workspace models"/)
  assert.doesNotMatch(composerSFC.template, /:badge="noModelsSetupAction\.badge"/)

  // 0 providers -> create/provider
  const zeroProviders = mountComposer({
    initialAgents: [],
    modelsList: [],
    providersList: [],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(zeroProviders.modelsSettled.value, true)
  assert.equal(zeroProviders.chatProviderSummary.value.hasChatProvider, false)
  assert.equal(zeroProviders.chatProviderSummary.value.hasReadyChatProvider, false)
  assert.equal(zeroProviders.showModelsPending.value, false)
  assert.equal(zeroProviders.showNoModelsSetup.value, true)
  assert.equal(zeroProviders.noModelsSetupAction.value.ctaLabel, 'Connect provider')
  assert.equal(zeroProviders.noModelsSetupAction.value.providerState, 'none')
  assert.equal(zeroProviders.noModelsSetupAction.value.statusText, 'No provider connected')
  assert.equal(zeroProviders.noModelsSetupAction.value.placeholder, 'Connect a model provider to start chatting…')
  assert.equal(zeroProviders.noModelsSetupAction.value.to, '/org-1/ws-1/addons/ai/create/provider')
  assert.equal(zeroProviders.createHarnessAgentPath.value, '/org-1/ws-1/addons/agents/create/agent')

  // Unready saved provider must NOT claim the connection is ready
  const unreadyProvider = mountComposer({
    initialAgents: [{ name: 'ops-bot', displayName: 'Ops Bot', runtimeType: 'Model' }],
    modelsList: [],
    providersList: [{ metadata: { name: 'openai' }, spec: { type: 'openai' }, status: { conditions: [{ type: 'Ready', status: 'False' }] } }],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(unreadyProvider.chatProviderSummary.value.hasChatProvider, true)
  assert.equal(unreadyProvider.chatProviderSummary.value.hasReadyChatProvider, false)
  assert.equal(unreadyProvider.noModelsSetupAction.value.providerState, 'unready')
  assert.equal(unreadyProvider.noModelsSetupAction.value.providerLabel, 'OpenAI')
  assert.equal(unreadyProvider.noModelsSetupAction.value.providerBrand, 'openai')
  assert.equal(unreadyProvider.noModelsSetupAction.value.statusText, 'Not ready · 0 models')
  assert.match(unreadyProvider.noModelsSetupAction.value.placeholder, /OpenAI/)
  assert.match(unreadyProvider.noModelsSetupAction.value.placeholder, /Ops Bot/)
  assert.doesNotMatch(unreadyProvider.noModelsSetupAction.value.statusText, /^Ready/)

  // Ready chat provider exists, 0 models -> create/model with ready copy
  const providerNoModels = mountComposer({
    initialAgents: [],
    modelsList: [],
    providersList: [{ metadata: { name: 'openai' }, spec: { type: 'openai' }, status: { conditions: [{ type: 'Ready', status: 'True' }] } }],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(providerNoModels.chatProviderSummary.value.hasChatProvider, true)
  assert.equal(providerNoModels.chatProviderSummary.value.hasReadyChatProvider, true)
  assert.equal(providerNoModels.showNoModelsSetup.value, true)
  assert.equal(providerNoModels.noModelsSetupAction.value.ctaLabel, 'Add a model')
  assert.equal(providerNoModels.noModelsSetupAction.value.providerState, 'ready')
  assert.equal(providerNoModels.noModelsSetupAction.value.providerLabel, 'OpenAI')
  assert.equal(providerNoModels.noModelsSetupAction.value.providerBrand, 'openai')
  assert.equal(providerNoModels.noModelsSetupAction.value.statusText, 'Ready · 0 models')
  assert.equal(providerNoModels.noModelsSetupAction.value.placeholder, 'Add a model from OpenAI to start chatting…')
  assert.equal(providerNoModels.noModelsSetupAction.value.to, '/org-1/ws-1/addons/ai/create/model')

  // Pending state stays true before homeModelsAttempted resolves on non-Harness agents
  let releasePendingModels
  const pendingComposer = mountComposer({
    initialAgents: [],
    authFetchImpl: async url => {
      if (url.endsWith('/models') || url.endsWith('/modelproviders')) {
        return new Promise(resolve => { releasePendingModels = resolve })
      }
      return new Response(JSON.stringify({ items: [] }), { status: 200 })
    },
  })
  await nextTick()
  assert.equal(pendingComposer.showModelsPending.value, true)
  releasePendingModels?.(new Response(JSON.stringify({ items: [] }), { status: 200 }))

  // Harness-only provider & credential -> still counts as 0 chat providers and 0 chat models
  const harnessOnly = mountComposer({
    initialAgents: [],
    modelsList: [{ metadata: { name: 'claude-code-cred' }, spec: { providerRef: { name: 'claude-code' }, model: 'claude-code' } }],
    providersList: [{ metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } }],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(harnessOnly.chatProviderSummary.value.hasChatProvider, false)
  assert.equal(harnessOnly.workspaceChatModels.value.length, 0)
  assert.equal(harnessOnly.showNoModelsSetup.value, true)
  assert.equal(harnessOnly.noModelsSetupAction.value.to, '/org-1/ws-1/addons/ai/create/provider')

  // Active Harness agent bypasses no-models setup card so Harness composer remains usable
  const harnessAgent = mountComposer({
    initialAgents: [{ name: 'claude-bot', displayName: 'Claude Bot', runtimeType: 'Harness' }],
    modelsList: [],
    providersList: [],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(harnessAgent.showNoModelsSetup.value, false)

  // Secondary Model agent + existing Harness agent + 0 models -> offers Switch to Harness agent
  const mixedZeroModels = mountComposer({
    initialAgents: [
      { name: 'workspace-assistant', displayName: 'Workspace Assistant', runtimeType: 'Model', defaultModel: 'default' },
      { name: 'claude-bot', displayName: 'Claude Bot', runtimeType: 'Harness' },
    ],
    modelsList: [],
    providersList: [],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(mixedZeroModels.showNoModelsSetup.value, true)
  assert.equal(mixedZeroModels.availableHarnessAgent.value?.name, 'claude-bot')

  // Agents load error suppresses setup card so agentsError alert stays visible
  mixedZeroModels.overlay.agentsError = 'Could not load agents.'
  assert.equal(mixedZeroModels.showNoModelsSetup.value, false)

  // Missing synthetic 'default' model is omitted from Home menu chips and clears on cluster change
  const withDefaultRef = mountComposer({
    initialAgents: [
      {
        name: 'workspace-assistant',
        displayName: 'Workspace Assistant',
        runtimeType: 'Model',
        defaultModel: 'default',
        models: ['default'],
      },
    ],
    modelsList: [],
    providersList: [],
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(withDefaultRef.homeAgentChoices.value[0]?.defaultModelLabel, '')
  assert.deepEqual(withDefaultRef.homeMenuModels.value, [])

  withDefaultRef.overlay.cluster = 'c-2'
  await nextTick()
  assert.equal(withDefaultRef.modelsSettled.value, false)
  assert.deepEqual(withDefaultRef.workspaceChatModels.value, [])
})

test('Home DashboardAgentComposer does not flash no-models card when /models or /modelproviders fails or resolves stale after workspace switch', async () => {
  const failed = mountComposer({
    initialAgents: [],
    modelsList: [],
    providersList: [],
    authFetchImpl: async () => new Response('Forbidden', { status: 403 }),
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(failed.modelsSettled.value, false)
  assert.equal(failed.overlay.homeModelsAttempted, true)
  assert.equal(failed.homeMenuPending.value, false)
  assert.equal(failed.showNoModelsSetup.value, false)

  // /models 200 OK while /modelproviders 500 must keep modelsSettled=false and clear homeMenuPending
  const partialFail = mountComposer({
    initialAgents: [],
    modelsList: [],
    providersList: [],
    authFetchImpl: async url => {
      if (url.endsWith('/models')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.endsWith('/modelproviders')) {
        return new Response('Upstream error', { status: 500 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: {} }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(partialFail.modelsSettled.value, false)
  assert.equal(partialFail.homeMenuPending.value, false)
  assert.equal(partialFail.showNoModelsSetup.value, false)

  // Slow JSON parse from cluster c-1 finishing after switch to c-2 must not clobber c-2 state
  let resolveSlowModelsJson
  let resolveSlowProvidersJson
  const staleRace = mountComposer({
    initialAgents: [],
    authFetchImpl: async url => {
      if (url.includes('/clusters/c-1/') && url.endsWith('/models')) {
        return { ok: true, json: () => new Promise(r => { resolveSlowModelsJson = r }) }
      }
      if (url.includes('/clusters/c-1/') && url.endsWith('/modelproviders')) {
        return { ok: true, json: () => new Promise(r => { resolveSlowProvidersJson = r }) }
      }
      if (url.includes('/clusters/c-2/') && url.endsWith('/models')) {
        return new Response(JSON.stringify({
          items: [{ metadata: { name: 'gpt-c2' }, spec: { displayName: 'GPT C2', providerRef: { name: 'openai-c2' }, model: 'gpt-5' } }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.includes('/clusters/c-2/') && url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({
          items: [{ metadata: { name: 'openai-c2' }, spec: { type: 'openai' } }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: {} }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(staleRace.modelsSettled.value, false)

  staleRace.overlay.cluster = 'c-2'
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(staleRace.modelsSettled.value, true)
  assert.deepEqual(staleRace.workspaceChatModels.value.map(m => m.metadata.name), ['gpt-c2'])

  resolveSlowModelsJson?.({ items: [] })
  resolveSlowProvidersJson?.({ items: [] })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(staleRace.modelsSettled.value, true)
  assert.deepEqual(staleRace.workspaceChatModels.value.map(m => m.metadata.name), ['gpt-c2'])
})

test('Home DashboardAgentComposer populates Harness agent models and edge-reported thinking levels', async () => {
  const mounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [{
      name: 'agy-bot',
      displayName: 'Agy Bot',
      runtimeType: 'Harness',
      harness: 'antigravity',
      defaultModel: 'gemini-4-hydrogen',
      harnessEdgeRef: { kind: 'LinuxServer', name: 'dev-server' },
    }],
    modelsList: [],
    providersList: [],
    authFetchImpl: async url => {
      if (url.endsWith('/models') || url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      if (url.endsWith('/linuxservers')) {
        return new Response(JSON.stringify({
          items: [{
            metadata: { name: 'dev-server' },
            status: {
              harnesses: [{
                name: 'antigravity',
                ready: true,
                models: [
                  { id: 'gemini-4-hydrogen', displayName: 'Gemini 4 Hydrogen', reasoningEfforts: ['low', 'medium', 'high'], defaultReasoningEffort: 'high' },
                  { id: 'gemini-4-neon', displayName: 'Gemini 4 Neon', reasoningEfforts: ['low', 'medium', 'high', 'xhigh'], defaultReasoningEffort: 'medium' },
                ],
              }],
            },
          }],
        }), { status: 200 })
      }
      if (url.endsWith('/macosservers') || url.endsWith('/windowsservers')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 15))
  assert.equal(mounted.showModelReasoningPicker.value, true)
  assert.deepEqual(mounted.homeMenuModels.value.map(m => m.id), ['gemini-4-hydrogen', 'gemini-4-neon'])
  const neon = mounted.homeMenuModels.value.find(m => m.id === 'gemini-4-neon')
  assert.deepEqual(neon?.effortOptions.map(o => o.value), ['low', 'medium', 'high', 'xhigh'])
  assert.equal(neon?.defaultEffortLabel, 'Medium')

  mounted.selectHomeModelAndEffort({ modelID: 'gemini-4-neon', effort: 'xhigh' })
  mounted.draft.value = 'Inspect the edge runner'
  await mounted.send()
  assert.deepEqual(mounted.handoffs[0], {
    key: 'c-1:u-1:agy-bot',
    prompt: 'Inspect the edge runner',
    model: 'gemini-4-neon',
    reasoningEffortByModel: { 'gemini-4-neon': 'xhigh' },
  })
})

test('Home DashboardAgentComposer persists selected model and effort in localStorage across reload', async () => {
  const sharedStorage = new Map()
  const first = mountComposer({
    email: 'craig@railgrid.ai',
    storage: sharedStorage,
  })
  first.selectHomeModelAndEffort({ modelID: 'claude-sonnet', effort: 'high' })
  assert.equal(first.selectedModelID.value, 'claude-sonnet')

  const reloaded = mountComposer({
    email: 'craig@railgrid.ai',
    storage: sharedStorage,
  })
  assert.equal(reloaded.selectedModelID.value, 'claude-sonnet')
  assert.equal(reloaded.homeMenuModels.value.find(m => m.id === 'claude-sonnet')?.effort, 'high')
})

test('Home DashboardAgentComposer preserves fallback draftModel when edge models are empty and defaultModel is unset', async () => {
  const sharedStorage = new Map()
  saveAgentModelPreference('c-1', 'claude-code', { model: 'opus' }, {
    getItem: k => sharedStorage.get(k) ?? null,
    setItem: (k, v) => sharedStorage.set(k, String(v)),
    removeItem: k => sharedStorage.delete(k),
  }, 'u-1')
  const mounted = mountComposer({
    email: 'craig@railgrid.ai',
    storage: sharedStorage,
    initialAgents: [{
      name: 'claude-code',
      displayName: 'Claude Code',
      runtimeType: 'Harness',
      harness: 'claude',
      harnessEdgeRef: { kind: 'LinuxServer', name: 'dev-server' },
    }],
    modelsList: [],
    providersList: [],
    authFetchImpl: async () => new Response(JSON.stringify({ items: [] }), { status: 200 }),
  })
  assert.equal(mounted.selectedModelID.value, 'opus')
  mounted.selectHomeModelAndEffort({ modelID: 'opus', effort: 'high' })
  assert.equal(mounted.selectedModelID.value, 'opus')
  assert.deepEqual(
    loadAgentModelPreference('c-1', 'claude-code', { getItem: k => sharedStorage.get(k) ?? null }, 'u-1'),
    { model: 'opus', reasoningEffortByModel: { opus: 'high' } },
  )
})

test('Home DashboardAgentComposer preserves target agent persisted preferences on fast submit before agents load', async () => {
  const sharedStorage = new Map()
  saveAgentModelPreference('c-1', 'workspace-assistant', {
    model: 'claude-sonnet',
    reasoningEffortByModel: { 'claude-sonnet': 'max' },
  }, {
    getItem: k => sharedStorage.get(k) ?? null,
    setItem: (k, v) => sharedStorage.set(k, String(v)),
    removeItem: k => sharedStorage.delete(k),
  }, 'u-1')
  const mounted = mountComposer({
    email: 'craig@railgrid.ai',
    storage: sharedStorage,
    initialAgents: [],
  })
  mounted.draft.value = 'Quick prompt before agents load'
  await mounted.send()
  assert.deepEqual(mounted.handoffs[0], {
    key: 'c-1:u-1:workspace-assistant',
    prompt: 'Quick prompt before agents load',
    model: 'claude-sonnet',
    reasoningEffortByModel: { 'claude-sonnet': 'max' },
  })
})

test('Workspace Home wires ambient violet haze, light-theme stops, reduced-motion fallback, and tab-hidden pause', () => {
  const mainCss = readFileSync(new URL('../assets/main.css', import.meta.url), 'utf8')
  const appVue = readFileSync(new URL('../App.vue', import.meta.url), 'utf8')

  assert.match(composerSFC.template, /class="dashboard-home ambient-haze"/)

  assert.match(mainCss, /@keyframes rg-haze-outer\b/)
  assert.match(mainCss, /@keyframes rg-haze-core\b/)
  assert.match(mainCss, /\.ambient-haze::before,\s*\.ambient-haze::after/)
  assert.match(mainCss, /html\.light \.ambient-haze::before/)
  assert.match(mainCss, /html\.light \.ambient-haze::after/)
  assert.match(mainCss, /html\.is-tab-hidden \.ambient-haze::before,\s*html\.is-tab-hidden \.ambient-haze::after[\s\S]*?animation-play-state:\s*paused;/)
  assert.match(mainCss, /\.ambient-haze \.k-ai-welcome-hero:not\(\.k-ai-welcome-hero--compact\) \.k-ai-welcome-hero__mark[\s\S]*?drop-shadow\(/)
  assert.match(mainCss, /html\.light \.ambient-haze \.k-ai-welcome-hero:not\(\.k-ai-welcome-hero--compact\) \.k-ai-welcome-hero__mark[\s\S]*?drop-shadow\(/)
  assert.match(mainCss, /@media \(prefers-reduced-motion: reduce\)[\s\S]*?\.ambient-haze::before,\s*\.ambient-haze::after\s*\{[\s\S]*?animation:\s*none\s*!important;[\s\S]*?opacity:\s*0\.85;/)

  assert.match(appVue, /document\.addEventListener\('visibilitychange', syncDocumentVisibility\)/)
  assert.match(appVue, /document\.removeEventListener\('visibilitychange', syncDocumentVisibility\)/)
  assert.match(appVue, /document\.documentElement\.classList\.remove\('is-tab-hidden'\)/)

  const syncFnSource = appVue.match(/function syncDocumentVisibility\(\) \{[\s\S]*?\n\}/)?.[0] ?? ''
  assert.ok(syncFnSource, 'App.vue must define syncDocumentVisibility')
  const toggles = []
  const mockDoc = {
    hidden: false,
    documentElement: {
      classList: {
        toggle: (cls, force) => toggles.push([cls, force]),
      },
    },
  }
  const syncFn = new Function('document', `${syncFnSource}\nreturn syncDocumentVisibility`)
  const runSync = syncFn(mockDoc)
  runSync()
  mockDoc.hidden = true
  runSync()
  mockDoc.hidden = false
  runSync()
  assert.deepEqual(toggles, [
    ['is-tab-hidden', false],
    ['is-tab-hidden', true],
    ['is-tab-hidden', false],
  ])
})

test('Home DashboardAgentComposer refreshes on revisit, consumes one-shot warm marker, and renders catalog error retry UI', async () => {
  const cold = mountComposer({ preWarmed: false })
  assert.equal(cold.getLoadAgentsCalls(), 1)
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(cold.modelsSettled.value, true)
  assert.equal(cold.overlay.homeModels.length, 3)

  const preWarmed = mountComposer({ preWarmed: true })
  assert.equal(preWarmed.getLoadAgentsCalls(), 0)
  assert.equal(preWarmed.overlay.consumeHomeWarm(), false)

  assert.match(composerSFC.template, /v-if="!addons\.loaded && !addons\.error"/)
  assert.match(composerSFC.template, /v-else-if="!addons\.loaded && addons\.error"[\s\S]*data-testid="home-catalog-error"/)
  assert.match(composerSFC.template, /data-testid="home-catalog-retry"[\s\S]*@click="void addons\.retry\(\)"/)

  const failedCatalog = mountComposer({
    addonsLoaded: false,
    addonsError: 'Could not load add-ons (HTTP 500).',
    retryAddonsImpl: async (addons) => {
      addons.error = ''
      addons.loaded = true
    },
  })
  assert.equal(failedCatalog.getLoadAgentsCalls(), 0)
  await failedCatalog.addons.retry()
  assert.equal(failedCatalog.getRetryCalls(), 1)
  await nextTick()
  assert.equal(failedCatalog.getLoadAgentsCalls(), 1)
})

test('Home DashboardAgentComposer marks unready models in homeMenuModels without hiding them', async () => {
  const menuSFC = splitSFC('../agentkit/AIAgentModelMenu.vue')
  assert.match(menuSFC.template, /Not ready/)
  assert.match(menuSFC.template, /m\.ready === false/)

  const mounted = mountComposer({
    initialAgents: [{
      name: 'claude-bot',
      displayName: 'claude-bot',
      runtimeType: 'Model',
      defaultModel: 'claude-haiku-5-5',
      models: ['claude-haiku-5-5', 'gemini-4-hydrogen'],
    }],
    authFetchImpl: async url => {
      if (url.endsWith('/models')) {
        return new Response(JSON.stringify({
          items: [
            {
              metadata: { name: 'claude-haiku-5-5' },
              spec: { displayName: 'claude-haiku-5-5', providerRef: { name: 'anthropic' }, model: 'claude-haiku-5-5' },
              status: { conditions: [{ type: 'Ready', status: 'True' }] },
            },
            {
              metadata: { name: 'gemini-4-hydrogen' },
              spec: { displayName: 'gemini-4-hydrogen', providerRef: { name: 'google' }, model: 'gemini-4-hydrogen' },
              status: { conditions: [{ type: 'Ready', status: 'False', message: 'provider google timed out' }] },
            },
          ],
        }), { status: 200 })
      }
      if (url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({
          items: [
            { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
            { metadata: { name: 'google' }, spec: { type: 'google' } },
          ],
        }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 15))
  const primary = mounted.homeMenuModels.value.find(m => m.id === 'claude-haiku-5-5')
  const fallback = mounted.homeMenuModels.value.find(m => m.id === 'gemini-4-hydrogen')
  assert.equal(primary?.ready, undefined)
  assert.equal(fallback?.ready, false)
  assert.equal(fallback?.statusMessage, 'provider google timed out')
})

test('Home DashboardAgentComposer renders EdgeWorkspaceTray in #tray and hands off local project + branch selection', async () => {
  assert.match(composerSFC.template, /<template v-if="showHomeWorkspaceTray" #tray>/)
  assert.match(composerSFC.template, /<EdgeWorkspaceTray/)

  const mounted = mountComposer({
    initialAgents: [{
      name: 'claude-code',
      displayName: 'Claude Code',
      runtimeType: 'Harness',
      harnessEdgeRef: { kind: 'LinuxServer', name: 'dev-server' },
    }],
    authFetchImpl: async url => {
      if (url.endsWith('/linuxservers')) {
        return new Response(JSON.stringify({
          items: [{
            kind: 'LinuxServer',
            metadata: { name: 'dev-server' },
            spec: {
              folders: [{ id: 'railgrid', displayName: 'Railgrid', path: '/repos/railgrid', allowDirect: true, defaultMode: 'worktree' }],
            },
            status: {
              folders: [{ id: 'railgrid', path: '/repos/railgrid', ready: true, isGitRepo: true, allowDirect: true, defaultMode: 'worktree', currentBranch: 'main' }],
            },
          }],
        }), { status: 200 })
      }
      if (url.endsWith('/macosservers') || url.endsWith('/projects') || url.endsWith('/models') || url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 20))
  assert.equal(mounted.showHomeWorkspaceTray.value, true)
  assert.equal(mounted.activeEdgeCatalog.value?.edgeName, 'dev-server')

  mounted.updateHomeEdgeWorkspace({
    primaryFolderId: 'railgrid',
    mode: 'worktree',
    baseRefs: { railgrid: 'feat-home-tray' },
  })
  mounted.draft.value = 'Check git status'
  await mounted.send()

  assert.equal(mounted.handoffs.length, 1)
  assert.deepEqual(mounted.handoffs[0].edgeWorkspace, {
    primaryFolderId: 'railgrid',
    mode: 'worktree',
    baseRefs: { railgrid: 'feat-home-tray' },
  })
  assert.equal(mounted.pendingEdgeWorkspace.value?.baseRefs, undefined)
})

test('Home DashboardAgentComposer hands off hosted project and switches agent for cross-edge local projects', async () => {
  const mounted = mountComposer({
    initialAgents: [
      {
        name: 'workspace-assistant',
        displayName: 'Workspace Assistant',
        runtimeType: 'Model',
        defaultModel: 'gpt-primary',
        models: ['gpt-primary'],
      },
      {
        name: 'codex-edge',
        displayName: 'Codex',
        runtimeType: 'Harness',
        harnessEdgeRef: { kind: 'LinuxServer', name: 'dev-server' },
      },
    ],
    authFetchImpl: async url => {
      if (url.endsWith('/projects')) {
        return new Response(JSON.stringify({
          items: [{ metadata: { name: 'todo-app' }, spec: { displayName: 'Todo App' } }],
        }), { status: 200 })
      }
      if (url.endsWith('/linuxservers')) {
        return new Response(JSON.stringify({
          items: [{
            kind: 'LinuxServer',
            metadata: { name: 'dev-server' },
            spec: { folders: [{ id: 'railgrid', displayName: 'Railgrid', path: '/repos/railgrid', allowDirect: false }] },
            status: { folders: [{ id: 'railgrid', path: '/repos/railgrid', ready: true, isGitRepo: true, currentBranch: 'main' }] },
          }],
        }), { status: 200 })
      }
      if (url.endsWith('/macosservers')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      if (url.endsWith('/models')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      if (url.endsWith('/modelproviders')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 20))
  assert.equal(mounted.showHomeWorkspaceTray.value, true)
  assert.equal(mounted.homeHostedProjects.value[0]?.name, 'todo-app')

  mounted.selectHomeHostedProject('todo-app')
  mounted.draft.value = 'Add dark mode'
  await mounted.send()
  assert.equal(mounted.handoffs[0]?.project, 'todo-app')
  assert.equal(mounted.handoffs[0]?.edgeWorkspace, undefined)

  const localProj = mounted.workspaceLocalProjects.value[0]
  assert.ok(localProj)
  mounted.selectHomeLocalProjectOnEdge(localProj)
  await nextTick()
  assert.equal(mounted.pendingHostedProject.value, '')
  assert.ok(mounted.selectedAgents.includes('codex-edge'))
  assert.equal(mounted.pendingEdgeWorkspace.value?.primaryFolderId, 'railgrid')
})

test('Home DashboardAgentComposer shows unified tray and enables New Project when projects API is available with 0 projects', async () => {
  assert.match(composerSFC.template, /:can-create-hosted-project="overlay\.homeProjectsAvailable"/)
  const mounted = mountComposer({
    initialAgents: [{
      name: 'workspace-assistant',
      displayName: 'Workspace Assistant',
      runtimeType: 'Model',
      defaultModel: 'gpt-primary',
      models: ['gpt-primary'],
    }],
    authFetchImpl: async url => {
      if (url.endsWith('/projects')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      if (url.endsWith('/linuxservers') || url.endsWith('/macosservers') || url.endsWith('/models') || url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 20))
  assert.equal(mounted.overlay.homeProjectsAvailable, true)
  assert.equal(mounted.showHomeWorkspaceTray.value, true)
  assert.equal(typeof mounted.homeEdgeWorkspaceClient.value.createHostedProject, 'function')
  assert.equal(typeof mounted.homeEdgeWorkspaceClient.value.refreshProjects, 'function')
})

test('Home store and edgeWorkspace client include and route WindowsServer edges', async () => {
  const winEdge = {
    metadata: { name: 'win-box' },
    spec: { folders: [{ id: 'app', displayName: 'App', path: 'C:\\repos\\app' }] },
    status: { folders: [{ id: 'app', path: 'C:\\repos\\app', ready: true, isGitRepo: true, currentBranch: 'main' }] },
  }
  const seenRequests = []
  let failModels = false
  const mounted = mountComposer({
    initialAgents: [{
      name: 'codex-win',
      displayName: 'Codex Win',
      runtimeType: 'Harness',
      harnessEdgeRef: { kind: 'WindowsServer', name: 'win-box' },
    }],
    authFetchImpl: async (url, init) => {
      seenRequests.push({ method: init?.method || 'GET', url })
      if (url.endsWith('/windowsservers')) return new Response(JSON.stringify({ items: [winEdge] }), { status: 200 })
      if (url.endsWith('/windowsservers/win-box')) {
        if ((init?.method || 'GET') === 'PUT') return new Response(JSON.stringify({ ...winEdge }), { status: 200 })
        return new Response(JSON.stringify(winEdge), { status: 200 })
      }
      if (url.endsWith('/models') || url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({ items: [] }), { status: failModels ? 500 : 200 })
      }
      if (url.endsWith('/linuxservers') || url.endsWith('/macosservers') || url.endsWith('/projects')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 20))

  // loadHomeModels success path keeps WindowsServer edges.
  assert.deepEqual(mounted.overlay.homeEdges.map(e => [e.kind, e.metadata.name]), [['WindowsServer', 'win-box']])

  // refreshHomeEdges keeps WindowsServer edges.
  await mounted.overlay.refreshHomeEdges()
  assert.deepEqual(mounted.overlay.homeEdges.map(e => [e.kind, e.metadata.name]), [['WindowsServer', 'win-box']])

  // loadHomeModels failure branch (models 500) still preserves WindowsServer edges.
  failModels = true
  await mounted.overlay.loadHomeModels(true)
  assert.deepEqual(mounted.overlay.homeEdges.map(e => [e.kind, e.metadata.name]), [['WindowsServer', 'win-box']])

  // updateLocalProjects routes WindowsServer GET/PUT to /windowsservers/.
  seenRequests.length = 0
  await mounted.homeEdgeWorkspaceClient.value.updateLocalProjects('WindowsServer', 'win-box', spec => spec)
  assert.deepEqual(
    seenRequests.map(r => [r.method, r.url.endsWith('/apis/edges.railgrid.ai/v1alpha1/windowsservers/win-box')]),
    [['GET', true], ['PUT', true]],
  )
})

test('Home DashboardAgentComposer enables attachments for Model agents, commits and hands them off, and gates Harness agents', async () => {
  const receipt = {
    id: 'att-home-1',
    filename: 'notes.txt',
    contentType: 'text/plain',
    sizeBytes: 18,
    sha256: 'a'.repeat(64),
    createdAt: '2026-12-22T00:00:00Z',
  }
  const mounted = mountComposer({ email: 'craig@railgrid.ai' })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(mounted.homeAttachmentsAvailable.value, true)
  assert.ok(mounted.homeAttachmentTransport.value)
  assert.equal(mounted.homeAttachmentsUnavailableReason.value, '')

  const commits = []
  mounted.input.value = {
    commitAttachments: (ids, scope, owner) => {
      commits.push({ ids, scope, owner })
    },
  }
  const originalSession = mounted.pendingSessionID.value
  const expectedOwner = mounted.homeAttachmentOwnerKey.value
  mounted.contentParts.value = [{ type: 'attachment', attachment: receipt }]
  assert.equal(mounted.draftAttachments.value.length, 1)
  assert.equal(mounted.canSend.value, true)

  // Block send while an upload is still pending.
  mounted.attachmentsPending.value = true
  assert.equal(mounted.canSend.value, false)
  mounted.attachmentsPending.value = false
  assert.equal(mounted.canSend.value, true)

  await mounted.send()
  assert.deepEqual(commits, [{ ids: ['att-home-1'], scope: originalSession, owner: expectedOwner }])
  assert.deepEqual(mounted.handoffs[0], {
    key: 'c-1:u-1:general-assistant',
    prompt: '',
    sessionID: originalSession,
    attachments: [receipt],
  })
  assert.notEqual(mounted.pendingSessionID.value, originalSession)
  assert.deepEqual(mounted.contentParts.value, [])

  const harnessMounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [{ name: 'codex-bot', displayName: 'Codex Bot', runtimeType: 'Harness' }],
    skillCatalog: {
      skills: [],
      inputCapabilities: { attachments: false, skills: false, resources: false, reason: 'Harness agents cannot receive files yet.' },
    },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(harnessMounted.homeAttachmentsAvailable.value, false)
  assert.equal(harnessMounted.homeAttachmentTransport.value, null)
  assert.equal(harnessMounted.homeAttachmentsUnavailableLabel.value, 'Files & skills')
  assert.equal(harnessMounted.homeAttachmentsUnavailableReason.value, 'Harness agents cannot receive files yet.')
})

test('Home attachmentTransport shares FormData/status-error contract, handles 501/404, and bootstraps 0-agent workspaces', async () => {
  const requests = []
  let nextStatus = 201
  const receipt = {
    id: 'att-zero-1',
    filename: 'spec.md',
    contentType: 'text/markdown',
    sizeBytes: 24,
    sha256: 'c'.repeat(64),
    createdAt: '2026-12-22T00:00:00Z',
  }
  const mounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [{ name: 'general-assistant', displayName: 'General Assistant' }, { name: 'other-agent', displayName: 'Other Agent' }],
    authFetchImpl: async (url, init) => {
      requests.push({ method: init?.method || 'GET', url, body: init?.body })
      if (url.endsWith('/skill-catalog')) {
        return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: true, skills: true } }), { status: 200 })
      }
      if (url.includes('/attachments')) {
        if ((init?.method || 'GET') === 'POST') {
          if (nextStatus === 501) return new Response(JSON.stringify({ message: 'no storage' }), { status: 501 })
          return new Response(JSON.stringify(receipt), { status: nextStatus })
        }
        if ((init?.method || 'GET') === 'DELETE') {
          return new Response(null, { status: 404 })
        }
      }
      return new Response(JSON.stringify({ items: [] }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  const transport = mounted.homeAttachmentTransport.value
  assert.ok(transport)

  const file = new File(['hello markdown content!!'], 'spec.md', { type: 'text/markdown' })
  const uploaded = await transport.upload(file, undefined, 'client-id-1')
  assert.deepEqual(uploaded, receipt)
  const postReq = requests.find(r => r.method === 'POST')
  assert.ok(postReq.url.endsWith('/agents/general-assistant/attachments'))
  assert.equal(postReq.body.get('sessionID'), mounted.pendingSessionID.value)
  assert.equal(postReq.body.get('draft'), 'true')
  assert.equal(postReq.body.get('clientAttachmentID'), 'client-id-1')

  // DELETE treats 404 as success; isNotFoundError matches status even without "(404)" in message.
  await transport.delete('att-zero-1')
  assert.equal(transport.isNotFoundError(new AttachmentHTTPError(404, 'not found')), true)
  assert.equal(transport.isNotFoundError(new AttachmentHTTPError(500, 'server error')), false)

  // Stale 501 after switching agents is ignored.
  const firstTransport = transport
  mounted.selectHomeAgent('other-agent')
  await new Promise(resolve => setTimeout(resolve, 10))
  nextStatus = 501
  await assert.rejects(() => firstTransport.upload(file, undefined, 'client-id-2'), err => err.status === 501)
  assert.equal(mounted.homeAttachmentsAvailable.value, true)

  // Active-agent 501 disables attachments with the storage reason.
  await assert.rejects(() => mounted.homeAttachmentTransport.value.upload(file, undefined, 'client-id-3'), err => err.status === 501)
  assert.equal(mounted.homeAttachmentsAvailable.value, false)
  assert.match(mounted.homeAttachmentsUnavailableReason.value, /no attachment storage configured/)

  // Missing reason on inputCapabilities.attachments=false falls back cleanly.
  const noReasonHarness = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [{ name: 'codex-bot', displayName: 'Codex Bot', runtimeType: 'Harness' }],
    skillCatalog: { skills: [], inputCapabilities: { attachments: false, skills: true } },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(noReasonHarness.homeAttachmentsAvailable.value, false)
  assert.equal(noReasonHarness.homeAttachmentsUnavailableReason.value, 'This agent cannot receive files.')

  // 0-agent workspace on /home bootstraps workspace-assistant on upload and hands off cleanly.
  const zeroRequests = []
  const zeroMounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [],
    authFetchImpl: async (url, init) => {
      zeroRequests.push({ method: init?.method || 'GET', url })
      if (url.includes('/agents/workspace-assistant/attachments') && init?.method === 'POST') {
        return new Response(JSON.stringify(receipt), { status: 201 })
      }
      return new Response(JSON.stringify({ items: [] }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 10))
  assert.equal(zeroMounted.homeAttachmentsAvailable.value, true)
  const zeroUploaded = await zeroMounted.homeAttachmentTransport.value.upload(file, undefined, 'client-zero')
  assert.deepEqual(zeroUploaded, receipt)
  assert.equal(zeroMounted.getEnsureCalls(), 1)
  assert.ok(zeroRequests.some(r => r.method === 'POST' && r.url.endsWith('/agents/workspace-assistant/attachments')))
})

test('Home DashboardAgentComposer fetches usage only for openai-compatible providers and binds menu props', async () => {
  assert.match(composerSFC.template, /:provider-usage="homeProviderUsage"/)
  assert.match(composerSFC.template, /:active-provider="homeActiveProviderName"/)
  assert.match(composerSFC.template, /:usage-refreshing="homeUsageRefreshing"/)
  assert.match(composerSFC.template, /@refresh-usage="loadHomeProviderUsage\(\)"/)

  const usageCalls = []
  const mounted = mountComposer({
    initialAgents: [{
      name: 'cloud-bot',
      displayName: 'Cloud Bot',
      runtimeType: 'Model',
      defaultModel: 'gemini-cloud',
      models: ['gemini-cloud', 'claude-direct'],
    }],
    authFetchImpl: async (url, init) => {
      if (url.endsWith('/usage')) {
        usageCalls.push({ url, method: init?.method })
        return new Response(JSON.stringify({
          result: {
            supported: true,
            source: 'switchboard',
            windows: [
              { name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 604800, limit: 1000, remaining: 170 },
            ],
          },
        }), { status: 200 })
      }
      if (url.endsWith('/models')) {
        return new Response(JSON.stringify({
          items: [
            { metadata: { name: 'gemini-cloud' }, spec: { displayName: 'Gemini Cloud', providerRef: { name: 'railgrid-cloud' }, model: 'gemini-2.5-pro' } },
            { metadata: { name: 'claude-direct' }, spec: { displayName: 'Claude Direct', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4' } },
          ],
        }), { status: 200 })
      }
      if (url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({
          items: [
            { metadata: { name: 'railgrid-cloud' }, spec: { type: 'openai-compatible' } },
            { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
          ],
        }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 25))

  assert.deepEqual(mounted.homeUsageProviderNames.value, ['railgrid-cloud'])
  assert.equal(mounted.homeActiveProviderName.value, 'railgrid-cloud')
  assert.equal(usageCalls.length, 1)
  assert.equal(usageCalls[0].method, 'POST')
  assert.match(usageCalls[0].url, /\/modelproviders\/railgrid-cloud\/usage$/)
  assert.equal(mounted.homeProviderUsage.value.length, 1)
  assert.equal(mounted.homeProviderUsage.value[0].provider, 'railgrid-cloud')

  // Switching workspace scope clears stale quota entries immediately.
  mounted.tenant.activeWorkspace = { uuid: 'ws-2', clusterName: 'c-2' }
  await nextTick()
  assert.deepEqual(mounted.homeProviderUsage.value, [])
})

test('Home DashboardAgentComposer wires Connect Edge link and edge status into EdgeWorkspaceTray', async () => {
  assert.match(composerSFC.template, /:connect-edge-href="connectEdgePath"/)
  assert.match(composerSFC.template, /:has-connected-edge="hasConnectedEdge"/)
  assert.match(composerSFC.template, /@connect-edge="openConnectEdge"/)

  const mounted = mountComposer({
    initialAgents: [{
      name: 'workspace-assistant',
      displayName: 'Workspace Assistant',
      runtimeType: 'Model',
      defaultModel: 'gpt-primary',
      models: ['gpt-primary'],
    }],
    authFetchImpl: async url => {
      if (url.endsWith('/projects')) return new Response(JSON.stringify({ items: [] }), { status: 200 })
      if (url.endsWith('/linuxservers') || url.endsWith('/macosservers') || url.endsWith('/models') || url.endsWith('/modelproviders')) {
        return new Response(JSON.stringify({ items: [] }), { status: 200 })
      }
      return new Response(JSON.stringify({ skills: [], inputCapabilities: { attachments: false, skills: false, resources: false } }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 20))

  assert.equal(mounted.connectEdgePath.value, '/org-1/ws-1/addons/edges/connect')
  assert.equal(mounted.hasConnectedEdge.value, false)

  mounted.overlay.homeEdges = [{ kind: 'LinuxServer', metadata: { name: 'dev-box' }, spec: {}, status: {} }]
  await nextTick()
  assert.equal(mounted.hasConnectedEdge.value, true)

  const makeEvent = (overrides = {}) => {
    let prevented = false
    return {
      button: 0,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      ...overrides,
      preventDefault() { prevented = true },
      get defaultPrevented() { return prevented },
    }
  }

  for (const mod of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
    const ev = makeEvent(mod)
    mounted.openConnectEdge(ev)
    assert.equal(ev.defaultPrevented, false)
  }
  const alreadyPrevented = makeEvent()
  alreadyPrevented.preventDefault()
  mounted.openConnectEdge(alreadyPrevented)
  assert.equal(mounted.pushed.length, 0)

  const plainClick = makeEvent()
  mounted.openConnectEdge(plainClick)
  assert.equal(plainClick.defaultPrevented, true)
  assert.deepEqual(mounted.pushed, ['/org-1/ws-1/addons/edges/connect'])
})

test('Home DashboardAgentComposer loads harness session-meta commands reactively on folder changes and submits invoked slash commands', async () => {
  assert.match(composerSFC.template, /@invoke-command="handleComposerInvokeCommand"/)
  const seenSessionMeta = []
  const mounted = mountComposer({
    email: 'craig@railgrid.ai',
    initialAgents: [{
      name: 'agy-coder',
      displayName: 'AGY Coder',
      runtimeType: 'Harness',
      harness: 'antigravity',
    }],
    authFetchImpl: async url => {
      if (url.includes('/workspace/_edge/session-meta')) {
        seenSessionMeta.push(url)
        const folder = new URL(url, 'https://example.test').searchParams.get('folderId') || ''
        return new Response(JSON.stringify({
          harness: 'antigravity',
          configOptions: [],
          availableCommands: folder === 'repo-2'
            ? [{ name: 'repo-two-cmd', description: 'Folder 2 command.' }]
            : [{ name: 'grill-me', description: 'Interview me to align on a plan.' }],
        }), { status: 200 })
      }
      if (url.includes('/skill-catalog')) {
        return new Response(JSON.stringify({
          skills: [{ id: 'system:grill-me', name: 'grill-me', description: 'Built-in grill-me skill.', scope: 'system', enabled: true }],
          inputCapabilities: { attachments: true, skills: true, resources: false },
        }), { status: 200 })
      }
      return new Response(JSON.stringify({ items: [] }), { status: 200 })
    },
  })
  await new Promise(resolve => setTimeout(resolve, 25))

  assert.ok(seenSessionMeta.some(u => u.endsWith('/agents/agy-coder/workspace/_edge/session-meta')))
  const grillCmd = mounted.composerCommands.value.find(c => c.id === 'grill-me')
  assert.deepEqual(grillCmd, {
    id: 'grill-me',
    label: 'grill-me',
    description: 'Interview me to align on a plan.',
    action: true,
    inline: true,
    icon: 'harness',
    source: 'harness',
    group: 'Antigravity',
    badge: 'Antigravity',
  })

  // Changing pendingEdgeWorkspace.primaryFolderId re-fetches session-meta with folderId (debounced 150ms).
  mounted.pendingEdgeWorkspace.value = { primaryFolderId: 'repo-2', mode: 'worktree' }
  await nextTick()
  await new Promise(resolve => setTimeout(resolve, 220))
  assert.ok(seenSessionMeta.some(u => u.endsWith('/agents/agy-coder/workspace/_edge/session-meta?folderId=repo-2')))
  const repoTwoCmd = mounted.composerCommands.value.find(c => c.id === 'repo-two-cmd')
  assert.equal(repoTwoCmd?.inline, true)
  assert.equal(repoTwoCmd?.source, 'harness')
  assert.equal(repoTwoCmd?.group, 'Antigravity')

  // Bare inline harness command chip enables send and hands off contentParts cleanly.
  mounted.draft.value = ''
  mounted.contentParts.value = [{ type: 'command', commandID: 'repo-two-cmd', label: 'repo-two-cmd' }]
  await nextTick()
  assert.equal(mounted.canSend.value, true)
  await mounted.send()
  assert.deepEqual(mounted.handoffs.at(-1)?.contentParts, [
    { type: 'command', commandID: 'repo-two-cmd', label: 'repo-two-cmd' },
  ])
  assert.equal(mounted.handoffs.at(-1)?.prompt, '')

  // Inline harness command chip + prose hands off both text and command part.
  mounted.draft.value = 'check tests'
  mounted.contentParts.value = [
    { type: 'command', commandID: 'repo-two-cmd', label: 'repo-two-cmd' },
    { type: 'text', text: ' check tests' },
  ]
  await nextTick()
  assert.equal(mounted.canSend.value, true)
  await mounted.send()
  assert.equal(mounted.handoffs.at(-1)?.prompt, 'check tests')
  assert.deepEqual(mounted.handoffs.at(-1)?.contentParts, [
    { type: 'command', commandID: 'repo-two-cmd', label: 'repo-two-cmd' },
    { type: 'text', text: ' check tests' },
  ])

  // Direct programmatic invokeCommand still submits /<id> <arg>.
  await mounted.handleComposerInvokeCommand({ id: 'repo-two-cmd', argument: 'check tests' })
  assert.equal(mounted.handoffs.at(-1)?.prompt, '/repo-two-cmd check tests')
})
