import { effectScope, nextTick, reactive, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
vi.mock('@portal/portalkit/confirm', () => ({ confirmDialog: vi.fn(async () => true) }))
vi.mock('@portal/portalkit/toast', () => ({ toast: () => {} }))
import activitySource from './Activity.vue?raw'
import agentConfigSource from './AgentConfig.vue?raw'
import agentConfigConsoleSource from './AgentConfigConsole.vue?raw'
import agentDelegationSource from '../components/AgentDelegationConfig.vue?raw'
import agentManageSource from './AgentManageView.vue?raw'
import agentSkillsConsoleSource from './AgentSkillsConsole.vue?raw'
import agentToolsConsoleSource from './AgentToolsConsole.vue?raw'
import { useAgentConfig } from '../vue/useAgentConfig'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import type { Agent } from '../types'

function makeAgent(overrides: Partial<Agent['spec']> = {}): Agent {
  return {
    apiVersion: 'agents.railgrid.ai/v1alpha1',
    kind: 'Agent',
    metadata: { name: 'workspace-assistant', uid: 'uid-1', resourceVersion: '10', generation: 4 },
    spec: {
      displayName: 'Workspace Assistant',
      description: 'Default conversational assistant.',
      systemPrompt: 'Help with workspace tasks.',
      autonomy: 'ask',
      memory: { enabled: true, maxNotes: 12 },
      limits: { maxToolTurns: 20, timeoutSeconds: 300 },
      runtime: {
        type: 'Model',
        model: { modelRef: { name: 'gemini-4-hydrogen' }, fallbacks: [] },
      },
      tools: {
        interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['github-prod:create_issue'] },
        background: { connections: [], requireApproval: ['*'] },
      },
      channels: [{ name: 'primary', channelRef: { name: 'ops-alerts' }, primary: true }],
      ...overrides,
    },
    status: {
      observedGeneration: 4,
      serviceAccount: { namespace: 'default', name: 'agent-workspace-assistant' },
      conditions: [{ type: 'Ready', status: 'True', reason: 'Reconciled', observedGeneration: 4 }],
    },
  }
}

function makeSlice<T>(data: T[]) {
  return { data, loaded: true, hasSnapshot: true, loading: false, error: null as string | null, errorStatus: undefined }
}

describe('Console AgentManageView and Console subviews', () => {
  it('uses ResourcePage #meta summary, #status, 5 tabs, ActionMenu, and top-of-body delete failures without workbench chrome or stat cards', () => {
    expect(agentManageSource).not.toContain('<ResourceStatCards')
    expect(agentManageSource).toContain('agents-manage-meta')
    expect(agentManageSource).toContain('<ActionMenu')
    expect(agentManageSource).toContain('#meta')
    expect(agentManageSource).toContain('#status')
    expect(agentManageSource).toContain("label: 'Settings'")
    expect(agentManageSource).toContain("label: 'Tools'")
    expect(agentManageSource).toContain("label: 'Skills'")
    expect(agentManageSource).toContain("label: 'Automations'")
    expect(agentManageSource).toContain("label: 'Runs'")
    expect(agentManageSource).toContain("countTone: pendingReviewCount.value > 0 ? 'attention' : undefined")
    expect(agentManageSource).toContain('<ResourceDeleteFailure')
    expect(agentManageSource).toContain(':workbench="false"')
    expect(agentManageSource).toContain('<AgentConfigConsole')
    expect(agentManageSource).toContain('<AgentToolsConsole')
    expect(agentManageSource).toContain('<AgentSkillsConsole')

    expect(agentManageSource).not.toContain('AgentWorkbench')
    expect(agentManageSource).not.toContain('AIWorkbenchPane')
    expect(agentManageSource).not.toContain('#destructive-actions')
    expect(agentManageSource).not.toContain('AgentSkillsWorkbench')

    expect(agentConfigConsoleSource).not.toContain('AIWorkbenchPane')
    expect(agentConfigConsoleSource).not.toContain('<Teleport')
    expect(agentToolsConsoleSource).not.toContain('AIWorkbenchPane')
    expect(agentToolsConsoleSource).not.toContain('<Teleport')
    expect(agentSkillsConsoleSource).not.toContain('<Teleport')
  })

  it('decouples Activity workbench layout from agent scoping while preserving workbench default', () => {
    expect(activitySource).toContain('workbench?: boolean')
    expect(activitySource).toContain('const isWorkbench = computed(() => props.workbench ?? Boolean(props.agent))')
    expect(activitySource).toContain('if (isWorkbench.value) return [')
    expect(activitySource).toContain(":is=\"isWorkbench ? AIWorkbenchPane : agent ? 'div' : ResourcePage\"")
    expect(activitySource).toContain(":is=\"isWorkbench ? AgentsWorkbenchSection : agent ? ResourceSectionCard : 'div'\"")
    expect(activitySource).toContain('v-if="viewingInbox || inboxSlice.error || pending.length"')
    expect(activitySource).toContain('agents-live-pill')
  })

  it('uses .k-toggle switches on Tools & Skills, ModalDialog on Skills, unified Delegation limits, and preserves Diagnostics before savebar', async () => {
    expect(agentSkillsConsoleSource).toContain('<ResourceTable')
    expect(agentSkillsConsoleSource).toContain('class="agents-console-table"')
    expect(agentSkillsConsoleSource).toContain('agents-console-table__wrap')
    expect(agentSkillsConsoleSource).toContain('agents-console-table__skill-btn')
    expect(agentSkillsConsoleSource).toContain('v-if="selected && active"')
    expect(agentSkillsConsoleSource).toContain('watch(() => props.active')
    expect(agentSkillsConsoleSource).toContain('<ModalDialog')
    expect(agentSkillsConsoleSource).toContain(':teleport-to="false"')
    expect(agentSkillsConsoleSource).toContain('role="switch"')
    expect(agentSkillsConsoleSource).toContain('class="k-toggle"')
    expect(agentSkillsConsoleSource).toContain('Enabled only')

    expect(agentToolsConsoleSource).toContain('<ResourceTable')
    expect(agentToolsConsoleSource).toContain('class="agents-console-table"')
    expect(agentToolsConsoleSource).toContain('role="switch"')
    expect(agentToolsConsoleSource).toContain('class="k-toggle"')
    expect(agentToolsConsoleSource).toContain('toolApprovalMode')
    expect(agentToolsConsoleSource).toContain('Custom approval patterns (Advanced)')

    const diagnosticsIdx = agentConfigConsoleSource.indexOf('eyebrow="Diagnostics"')
    const savebarIdx = agentConfigConsoleSource.indexOf('class="agents-console-savebar k-card"')
    expect(diagnosticsIdx).toBeGreaterThan(-1)
    expect(savebarIdx).toBeGreaterThan(diagnosticsIdx)
    expect(agentConfigConsoleSource).toContain('unified-limits')
    expect(agentConfigConsoleSource).toContain('agents-advanced-disclosure')
    expect(agentConfigConsoleSource).toContain('agents-segmented')
    expect(agentConfigConsoleSource).toContain("serviceAccount.namespace || 'default'")
    expect(agentConfigConsoleSource).toContain('<ResourceTable')
    expect(agentConfigConsoleSource).toContain('class="agents-console-table"')
    expect(agentConfigConsoleSource).toContain('APP_BUILDER_ROLE')
    expect(agentConfigConsoleSource).toContain('WORKSPACE_PERMISSION_LEVELS')
    expect(agentConfigConsoleSource).toContain('managedByLabel')

    expect(agentSkillsConsoleSource).toContain('requestedSkill')
    expect(agentManageSource).toContain('skillId')
    expect(agentManageSource).toContain(':requested-skill="requestedSkill"')

    expect(agentDelegationSource).toContain("surface === 'console' ? 'agents-console-form' : undefined")
    expect(agentDelegationSource).toContain('!unifiedLimits')
    expect(agentManageSource).toContain("sa.namespace || 'default'")
    expect(agentManageSource).toContain('navigator.clipboard')
    expect(agentManageSource).toContain('let refreshOperation = 0')
    expect(agentManageSource).toContain("a.spec.tools?.background?.connections")

    const fsSpec = 'node:fs'
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')
    expect(styleSource).toContain('.agents-console-table tbody th')
    expect(styleSource).toContain('text-transform: none;')
    expect(styleSource).toContain('.agents-console-table__wrap')
    expect(styleSource).toContain('white-space: normal;')
  })

  it('uses ResourceSectionCard and single Enabled only toggle chip without nested Tabs in AgentSkillsConsole', () => {
    expect(agentSkillsConsoleSource).toContain('<ResourceSectionCard')
    expect(agentSkillsConsoleSource).toContain('agents-chip-toggle')
    expect(agentSkillsConsoleSource).not.toContain('agents-console-segmented')
    expect(agentSkillsConsoleSource).not.toContain('AIWorkbenchPane')
    expect(agentSkillsConsoleSource).not.toContain('<Tabs')
    expect(agentSkillsConsoleSource).toContain('Build skill')
    expect(agentSkillsConsoleSource).toContain("emit('build-skill')")
    expect(agentManageSource).toContain('can-build-skill')
    expect(agentManageSource).toContain('offerAgentDraftHandoff(props.api.cluster, props.name, BUILD_SKILL_PRIMED_DRAFT)')
  })
})

describe('useAgentConfig unified dirty tracking, discard, and merge-patch save', () => {
  it('tracks dirty sections, discards edits cleanly, and sends one patch in saveAllDirtySpec', async () => {
    const patchAgent = vi.fn(async () => makeAgent())
    const refresh = vi.fn(async () => {})
    const store = reactive({
      agents: makeSlice([makeAgent()]),
      models: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Model', metadata: { name: 'gemini-4-hydrogen' }, spec: { displayName: 'Gemini 4 Hydrogen', providerRef: { name: 'google' }, model: 'gemini-4-hydrogen' } },
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Model', metadata: { name: 'claude-sonnet-4-6' }, spec: { displayName: 'Claude Sonnet 4.6', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-6' } },
      ]),
      modelProviders: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'google' }, spec: { type: 'google' } },
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
      ]),
      toolConnections: makeSlice([]),
      channels: makeSlice([{ apiVersion: 'agents.railgrid.ai/v1alpha1', kind: 'Channel', metadata: { name: 'ops-alerts' }, spec: { type: 'slack', displayName: '#ops-alerts' } }]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh,
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent: () => true,
      },
    }))!

    expect(cfg.hasDirtySpec.value).toBe(false)
    expect(cfg.approvalsDirty.value).toBe(false)

    cfg.systemPrompt.value = 'Updated prompt'
    cfg.modelRef.value = 'claude-sonnet-4-6'
    cfg.autonomy.value = 'auto'
    cfg.approvalDrafts.interactive = 'github-prod:*'

    expect(cfg.specDirtySections.value).toEqual([
      'Profile & behavior',
      'Runtime',
      'Memory & limits',
    ])
    expect(cfg.hasDirtySpec.value).toBe(true)
    expect(cfg.approvalsDirty.value).toBe(true)

    cfg.discardSpecChanges()
    expect(cfg.hasDirtySpec.value).toBe(false)
    expect(cfg.systemPrompt.value).toBe('Help with workspace tasks.')
    expect(cfg.modelRef.value).toBe('gemini-4-hydrogen')
    expect(cfg.autonomy.value).toBe('ask')

    cfg.displayName.value = 'Workspace Helper'
    cfg.modelRef.value = 'claude-sonnet-4-6'
    const ok = await cfg.saveAllDirtySpec()
    expect(ok).toBe(true)
    expect(patchAgent).toHaveBeenCalledTimes(1)
    expect(patchAgent).toHaveBeenCalledWith('workspace-assistant', {
      spec: {
        displayName: 'Workspace Helper',
        description: 'Default conversational assistant.',
        systemPrompt: 'Help with workspace tasks.',
        runtime: {
          type: 'Model',
          harness: null,
          model: {
            modelRef: { name: 'claude-sonnet-4-6' },
            background: null,
            fallbacks: null,
          },
        },
      },
    })

    scope.stop()
  })

  it('resets dirty drafts and errors synchronously when switching agents', async () => {
    const first = makeAgent()
    const second: Agent = {
      ...makeAgent({
        displayName: 'Build Bot',
        description: 'Handles CI.',
        systemPrompt: 'Check CI failures.',
        tools: {
          interactive: { connections: [], requireApproval: ['bash:*'] },
          background: { connections: [], requireApproval: [] },
        },
      }),
      metadata: { name: 'build-bot', uid: 'uid-2', resourceVersion: '22', generation: 1 },
    }
    const store = reactive({
      agents: makeSlice([first, second]),
      models: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Model', metadata: { name: 'gemini-4-hydrogen' }, spec: { displayName: 'Gemini 4 Hydrogen', providerRef: { name: 'google' }, model: 'gemini-4-hydrogen' } },
      ]),
      modelProviders: makeSlice([{ apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'google' }, spec: { type: 'google' } }]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent: vi.fn(async () => first),
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const activeName = ref('workspace-assistant')
    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => activeName.value,
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: `agents/${activeName.value}/config` }),
        authorityIsCurrent: () => true,
      },
    }))!

    cfg.displayName.value = 'Dirty Title'
    cfg.approvalDrafts.interactive = 'dirty:*'
    cfg.specSaveError.value = 'Prior error'
    cfg.harnessError.value = 'Prior harness error'
    await nextTick()
    expect(cfg.hasDirtySpec.value).toBe(true)

    activeName.value = 'build-bot'
    expect(cfg.displayName.value).toBe('Build Bot')
    expect(cfg.systemPrompt.value).toBe('Check CI failures.')
    expect(cfg.approvalDrafts.interactive).toBe('bash:*')
    expect(cfg.specSaveError.value).toBe('')
    expect(cfg.harnessError.value).toBe('')
    expect(cfg.hasDirtySpec.value).toBe(false)
    expect(cfg.approvalsDirty.value).toBe(false)
    await nextTick()
    expect(cfg.hasDirtySpec.value).toBe(false)

    scope.stop()
  })

  it('re-hydrates server-normalized values after saveAllDirtySpec', async () => {
    const serverAgent = makeAgent()
    const store = reactive({
      agents: makeSlice([serverAgent]),
      models: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Model', metadata: { name: 'gemini-4-hydrogen' }, spec: { displayName: 'Gemini 4 Hydrogen', providerRef: { name: 'google' }, model: 'gemini-4-hydrogen' } },
      ]),
      modelProviders: makeSlice([{ apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'google' }, spec: { type: 'google' } }]),
      toolConnections: makeSlice([]),
      channels: makeSlice([{ apiVersion: 'agents.railgrid.ai/v1alpha1', kind: 'Channel', metadata: { name: 'ops-alerts' }, spec: { type: 'slack', displayName: '#ops-alerts' } }]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {
        store.agents = makeSlice([{
          ...serverAgent,
          metadata: { ...serverAgent.metadata, resourceVersion: '11' },
          spec: { ...serverAgent.spec, displayName: 'workspace-assistant' },
        }])
      }),
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent: vi.fn(async () => makeAgent({ displayName: 'workspace-assistant' })),
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent: () => true,
      },
    }))!

    cfg.displayName.value = ''
    await nextTick()
    expect(cfg.personaDirty.value).toBe(true)

    const ok = await cfg.saveAllDirtySpec()
    await nextTick()
    expect(ok).toBe(true)
    expect(cfg.displayName.value).toBe('workspace-assistant')
    expect(cfg.personaDirty.value).toBe(false)
    expect(cfg.hasDirtySpec.value).toBe(false)

    scope.stop()
  })

  it('isolates approvalDrafts from tool connection toggles and background updates', async () => {
    let current = makeAgent()
    const patchAgent = vi.fn(async (_name: string, body: { spec: Record<string, unknown> }) => {
      const nextTools = body.spec.tools as Agent['spec']['tools']
      current = {
        ...current,
        metadata: { ...current.metadata, resourceVersion: String(Number(current.metadata.resourceVersion) + 1) },
        spec: { ...current.spec, tools: nextTools },
      }
      return current
    })
    const store = reactive({
      agents: makeSlice([current]),
      models: makeSlice([]),
      modelProviders: makeSlice([]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {
        store.agents = makeSlice([current])
      }),
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/tools' }),
        authorityIsCurrent: () => true,
      },
    }))!

    cfg.approvalDrafts.interactive = 'github-prod:merge_*'
    await nextTick()
    expect(cfg.approvalsDirty.value).toBe(true)

    // Background agent reload must not clobber dirty approvalDrafts
    current = {
      ...current,
      metadata: { ...current.metadata, resourceVersion: '11' },
    }
    store.agents = makeSlice([current])
    await nextTick()
    expect(cfg.approvalDrafts.interactive).toBe('github-prod:merge_*')

    // Toggling a tool connection writes server requireApproval, not unsubmitted drafts
    cfg.setToolLinked(current, 'slack-bot', true)
    await vi.waitFor(() => expect(cfg.saveState.tools.status).toBe('saved'))
    expect(patchAgent).toHaveBeenCalledTimes(1)
    expect(patchAgent).toHaveBeenCalledWith('workspace-assistant', {
      spec: {
        tools: {
          interactive: {
            connections: [{ name: 'github-prod' }, { name: 'slack-bot' }],
            requireApproval: ['github-prod:create_issue'],
          },
          background: {
            connections: [],
            requireApproval: ['*'],
          },
        },
      },
    })
    await nextTick()
    expect(cfg.approvalDrafts.interactive).toBe('github-prod:merge_*')

    // Explicit Save rules commits the draft and clears dirty state
    cfg.saveApprovals()
    await vi.waitFor(() => expect(patchAgent).toHaveBeenCalledTimes(2))
    await vi.waitFor(() => expect(cfg.saveState.tools.status).toBe('saved'))
    await nextTick()
    expect(patchAgent).toHaveBeenLastCalledWith('workspace-assistant', {
      spec: {
        tools: {
          interactive: {
            connections: [{ name: 'github-prod' }, { name: 'slack-bot' }],
            requireApproval: ['github-prod:merge_*'],
          },
          background: {
            connections: [],
            requireApproval: ['*'],
          },
        },
      },
    })
    expect(cfg.approvalsDirty.value).toBe(false)

    scope.stop()
  })

  it('hydrates direct harness fields, clears incompatible provider/models on harness change, and patches new schema in saveAllDirtySpec', async () => {
    const patchAgent = vi.fn(async () => makeAgent())
    const harnessAgent = {
      ...makeAgent(),
      metadata: { name: 'codex-smoke', resourceVersion: '1', generation: 1 },
      spec: {
        displayName: 'Codex Smoke',
        runtime: {
          type: 'Harness',
          harness: {
            edgeRef: { kind: 'LinuxServer', name: 'dev-server' },
            harness: 'codex',
            providerRef: { name: 'codex-secret' },
            defaultModel: 'gpt-5-codex',
            backgroundModel: 'gpt-5-codex-mini',
            workspace: 'persistent',
          },
        },
      },
    }
    const store = reactive({
      agents: makeSlice([harnessAgent]),
      models: makeSlice([]),
      modelProviders: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'codex-secret' }, spec: { type: 'codex' } },
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'antigravity-host' }, spec: { type: 'antigravity', authMode: 'host' } },
      ]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'codex-smoke',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/codex-smoke/config' }),
        authorityIsCurrent: () => true,
      },
    }))!

    expect(cfg.harnessNameRef.value).toBe('codex')
    expect(cfg.harnessProviderRef.value).toBe('codex-secret')
    expect(cfg.harnessDefaultModel.value).toBe('gpt-5-codex')
    expect(cfg.harnessBackgroundModel.value).toBe('gpt-5-codex-mini')
    expect(cfg.hasDirtySpec.value).toBe(false)

    // Switching harness clears incompatible providerRef and model IDs synchronously.
    cfg.harnessNameRef.value = 'antigravity'
    expect(cfg.harnessProviderRef.value).toBe('')
    expect(cfg.harnessDefaultModel.value).toBe('')
    expect(cfg.harnessBackgroundModel.value).toBe('')

    cfg.harnessDefaultModel.value = 'gemini-4-hydrogen'
    await nextTick()
    const ok = await cfg.saveAllDirtySpec()
    expect(ok).toBe(true)
    expect(patchAgent).toHaveBeenCalledTimes(1)
    expect(patchAgent).toHaveBeenCalledWith('codex-smoke', {
      spec: {
        runtime: {
          type: 'Harness',
          model: null,
          harness: {
            edgeRef: { kind: 'LinuxServer', name: 'dev-server' },
            harness: 'antigravity',
            providerRef: null,
            defaultModel: 'gemini-4-hydrogen',
            backgroundModel: null,
            workspace: 'persistent',
            githubConnectionRef: null,
          },
        },
      },
    })

    // Toggling Model -> Harness -> Model leaves backendDirty false.
    cfg.backendType.value = 'model'
    await nextTick()
    const cleanModelAgent = makeAgent()
    store.agents = makeSlice([cleanModelAgent])
    scope.stop()

    const modelScope = effectScope()
    const modelCfg = modelScope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent: () => true,
      },
    }))!
    modelCfg.backendType.value = 'harness'
    modelCfg.harnessEdge.value = 'LinuxServer/dev-server'
    modelCfg.harnessNameRef.value = 'claude'
    await nextTick()
    expect(modelCfg.backendDirty.value).toBe(true)
    modelCfg.backendType.value = 'model'
    await nextTick()
    expect(modelCfg.backendDirty.value).toBe(false)
    modelScope.stop()
  })

  it('tracks unreadyFallbacks from Ready=False models without blocking model saving', async () => {
    const patchAgent = vi.fn(async () => makeAgent())
    const agentWithFallback = makeAgent({
      runtime: {
        type: 'Model',
        model: {
          modelRef: { name: 'claude-haiku-5-5' },
          fallbacks: [{ name: 'gemini-4-hydrogen' }, { name: 'gemini-4-neon' }],
        },
      },
    })
    const store = reactive({
      agents: makeSlice([agentWithFallback]),
      models: makeSlice([
        {
          apiVersion: 'ai.railgrid.ai/v1alpha1',
          kind: 'Model',
          metadata: { name: 'claude-haiku-5-5' },
          spec: { displayName: 'Claude Haiku 5.5', providerRef: { name: 'anthropic' }, model: 'claude-haiku-5-5' },
          status: { conditions: [{ type: 'Ready', status: 'True', reason: 'Ready' }] },
        },
        {
          apiVersion: 'ai.railgrid.ai/v1alpha1',
          kind: 'Model',
          metadata: { name: 'gemini-4-hydrogen' },
          spec: { displayName: 'Gemini 4 Hydrogen', providerRef: { name: 'google' }, model: 'gemini-4-hydrogen' },
          status: { conditions: [{ type: 'Ready', status: 'False', reason: 'ProviderNotReady', message: 'provider lookup timed out' }] },
        },
        {
          apiVersion: 'ai.railgrid.ai/v1alpha1',
          kind: 'Model',
          metadata: { name: 'gemini-4-neon' },
          spec: { displayName: 'Gemini 4 Neon', providerRef: { name: 'google' }, model: 'gemini-4-neon' },
          status: { conditions: [{ type: 'Ready', status: 'Unknown', reason: 'Probing', message: 'checking provider' }] },
        },
      ]),
      modelProviders: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'google' }, spec: { type: 'google' } },
      ]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent: () => true,
      },
    }))!

    expect(cfg.missingFallbacks.value).toEqual([])
    expect(cfg.unreadyFallbacks.value).toEqual(['gemini-4-hydrogen', 'gemini-4-neon'])
    expect(cfg.fallbackStatusMessage('gemini-4-hydrogen')).toBe('provider lookup timed out')
    expect(cfg.fallbackStatusMessage('gemini-4-neon')).toBe('checking provider')
    expect(cfg.fallbackStatusMessage('claude-haiku-5-5')).toBe('')

    cfg.saveModel()
    await vi.waitFor(() => expect(patchAgent).toHaveBeenCalledTimes(1))
    expect(agentConfigConsoleSource).toContain("unreadyFallbacks.includes(fallback) ? ' — not ready' : ''")
    expect(agentConfigConsoleSource).toContain(':title="fallbackStatusMessage(fallback) || undefined"')

    scope.stop()
  })

  it('warns when harness auto autonomy is capped by the selected edge permissionMode and links to the edge', async () => {
    const linuxEdge = {
      apiVersion: 'edges.railgrid.ai/v1alpha1',
      kind: 'LinuxServer',
      metadata: { name: 'dev-server' },
      spec: { displayName: 'Dev Server', harness: { mode: 'auto', permissionMode: 'acceptEdits' } },
      status: { harnesses: [{ name: 'claude', detected: true, enabled: true, ready: true }] },
    }
    const macEdge = {
      apiVersion: 'edges.railgrid.ai/v1alpha1',
      kind: 'MacOSServer',
      metadata: { name: 'mac-mini' },
      spec: { displayName: 'Mac Mini', harness: { mode: 'auto', permissionMode: 'bypassPermissions' } },
      status: { harnesses: [{ name: 'claude', detected: true, enabled: true, ready: true }] },
    }
    const harnessAgent = makeAgent({
      autonomy: 'auto',
      runtime: {
        type: 'Harness',
        harness: {
          edgeRef: { kind: 'LinuxServer', name: 'dev-server' },
          harness: 'claude',
        },
      },
    })
    const store = reactive({
      agents: makeSlice([harnessAgent]),
      models: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Model', metadata: { name: 'claude-sonnet' }, spec: { displayName: 'Claude Sonnet', providerRef: { name: 'claude-code' }, model: 'sonnet' } },
      ]),
      modelProviders: makeSlice([
        { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'ModelProvider', metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } },
      ]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([linuxEdge, macEdge]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore

    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent: vi.fn(async () => harnessAgent),
      agentAccess: vi.fn(async () => ({ uses: [], edge: true, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent: () => true,
      },
    }))!

    expect(cfg.selectedEdgePermissionMode.value).toBe('acceptEdits')
    expect(cfg.selectedEdgePath.value).toBe('server/dev-server')
    expect(cfg.harnessAutoCapped.value).toBe(true)

    cfg.autonomy.value = 'ask'
    await nextTick()
    expect(cfg.harnessAutoCapped.value).toBe(false)

    cfg.autonomy.value = 'auto'
    cfg.harnessEdge.value = 'MacOSServer/mac-mini'
    await nextTick()
    expect(cfg.selectedEdgePermissionMode.value).toBe('bypassPermissions')
    expect(cfg.selectedEdgePath.value).toBe('mac/mac-mini')
    expect(cfg.harnessAutoCapped.value).toBe(false)

    cfg.backendType.value = 'model'
    cfg.harnessEdge.value = 'dev-server'
    await nextTick()
    expect(cfg.harnessAutoCapped.value).toBe(false)

    for (const source of [agentConfigSource, agentConfigConsoleSource]) {
      expect(source).toContain("domID('agent-harness-auto-capped')")
      expect(source).toContain('edgesPageHref(api.ctx, selectedEdgePath)')
      expect(source).toContain("followAddonLink(api.ctx, 'edges', selectedEdgePath, $event)")
      expect(source).not.toContain('Autonomy and approval patterns do not apply to it.')
    }

    scope.stop()
  })

  it('folds Delegation limits into saveAllDirtySpec, validates spawn limits, and gates hidden invalid fields', async () => {
    const patchAgent = vi.fn(async () => makeAgent({
      delegates: [{ name: 'worker' }],
      limits: { maxToolTurns: 40, timeoutSeconds: 300, maxSpawnsPerRun: 12, maxConcurrentSpawns: 4 },
    }))
    const store = reactive({
      agents: makeSlice([makeAgent({
        delegates: [{ name: 'worker' }],
        limits: { maxToolTurns: 20, timeoutSeconds: 300, maxSpawnsPerRun: 5, maxConcurrentSpawns: 2 },
      })]),
      models: makeSlice([]),
      modelProviders: makeSlice([]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore
    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent: () => true,
      },
    }))!

    expect(cfg.hasDelegates.value).toBe(true)
    expect(cfg.maxSpawnsPerRun.value).toBe('5')
    expect(cfg.maxConcurrentSpawns.value).toBe('2')
    expect(cfg.delegationLimitsDirty.value).toBe(false)

    // Invalid spawns & concurrent values block save.
    cfg.maxSpawnsPerRun.value = '25'
    expect(cfg.spawnsError.value).not.toBe('')
    expect(cfg.specDirtySections.value).toContain('Delegation limits')
    expect(await cfg.saveAllDirtySpec()).toBe(false)
    expect(patchAgent).not.toHaveBeenCalled()

    cfg.maxSpawnsPerRun.value = '5'
    cfg.maxConcurrentSpawns.value = '9'
    expect(cfg.concurrentError.value).not.toBe('')
    expect(await cfg.saveAllDirtySpec()).toBe(false)
    expect(patchAgent).not.toHaveBeenCalled()

    cfg.maxConcurrentSpawns.value = '0'
    expect(cfg.concurrentError.value).not.toBe('')
    expect(await cfg.saveAllDirtySpec()).toBe(false)

    cfg.discardSpecChanges()
    expect(cfg.maxSpawnsPerRun.value).toBe('5')
    expect(cfg.maxConcurrentSpawns.value).toBe('2')
    expect(cfg.hasDirtySpec.value).toBe(false)

    // Hidden invalid maxNotes does NOT block Save changes when memoryEnabled is false.
    cfg.maxNotes.value = 'abc'
    expect(cfg.maxNotesError.value).not.toBe('')
    cfg.memoryEnabled.value = false
    await nextTick()
    expect(cfg.maxNotesError.value).toBe('')
    expect(cfg.policyInvalid.value).toBe(false)
    cfg.memoryEnabled.value = true
    cfg.maxNotes.value = '12'
    await nextTick()

    // Phantom runtime dirty clears when toggling Model -> Harness (edit) -> Model.
    cfg.backendType.value = 'harness'
    cfg.harnessEdge.value = 'LinuxServer/temp-edge'
    await nextTick()
    expect(cfg.backendDirty.value).toBe(true)
    cfg.backendType.value = 'model'
    await nextTick()
    expect(cfg.backendDirty.value).toBe(false)
    expect(cfg.modelDirty.value).toBe(false)

    // Combined policy + delegation limits save in one merge-patch.
    cfg.maxToolTurns.value = '40'
    cfg.maxSpawnsPerRun.value = '12'
    cfg.maxConcurrentSpawns.value = '4'
    expect(await cfg.saveAllDirtySpec()).toBe(true)
    expect(patchAgent).toHaveBeenCalledWith('workspace-assistant', {
      spec: expect.objectContaining({
        limits: { maxToolTurns: 40, timeoutSeconds: 300, maxSpawnsPerRun: 12, maxConcurrentSpawns: 4 },
      }),
    })

    // Solo delegation limit clear sends only spawn keys as null.
    patchAgent.mockClear()
    cfg.maxSpawnsPerRun.value = ''
    cfg.maxConcurrentSpawns.value = ''
    expect(cfg.specDirtySections.value).toEqual(['Delegation limits'])
    expect(await cfg.saveAllDirtySpec()).toBe(true)
    expect(patchAgent).toHaveBeenCalledWith('workspace-assistant', {
      spec: { limits: { maxSpawnsPerRun: null, maxConcurrentSpawns: null } },
    })

    // Removing the last delegate gates hidden spawn limits cleanly.
    store.agents.data[0].spec.delegates = []
    await nextTick()
    expect(cfg.hasDelegates.value).toBe(false)
    cfg.maxSpawnsPerRun.value = '99'
    expect(cfg.spawnsError.value).toBe('')
    expect(cfg.delegationLimitsInvalid.value).toBe(false)
    expect(cfg.delegationLimitsDirty.value).toBe(false)

    scope.stop()
  })

  it('clears specSaving when switching tabs mid-save (ignoreRoute: true)', async () => {
    let resolvePatch!: (value: Agent) => void
    const patchAgent = vi.fn(() => new Promise<Agent>(resolve => { resolvePatch = resolve }))
    const authorityIsCurrent = vi.fn((_auth: unknown, opts?: { ignoreRoute?: boolean }) => Boolean(opts?.ignoreRoute))
    const store = reactive({
      agents: makeSlice([makeAgent()]),
      models: makeSlice([]),
      modelProviders: makeSlice([]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore
    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/config' }),
        authorityIsCurrent,
      },
    }))!

    cfg.displayName.value = 'Renamed Assistant'
    const savePromise = cfg.saveAllDirtySpec()
    expect(cfg.specSaving.value).toBe(true)
    resolvePatch(makeAgent({ displayName: 'Renamed Assistant' }))
    expect(await savePromise).toBe(true)
    expect(cfg.specSaving.value).toBe(false)
    expect(authorityIsCurrent).toHaveBeenCalledWith(expect.anything(), { ignoreRoute: true })
    scope.stop()
  })

  it('handles per-tool approval states, global *, no-ops, and preserves dirty background draft', async () => {
    const patchAgent = vi.fn(async () => makeAgent())
    const target = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['github-prod:create_issue'] },
        background: { connections: [], requireApproval: ['*'] },
      },
    })
    const store = reactive({
      agents: makeSlice([target]),
      models: makeSlice([]),
      modelProviders: makeSlice([]),
      toolConnections: makeSlice([]),
      channels: makeSlice([]),
      edges: makeSlice([]),
      agent: (name: string) => store.agents.data.find(a => a.metadata.name === name),
      refresh: vi.fn(async () => {}),
      invalidate: vi.fn(),
    }) as unknown as AppStore
    const api = {
      ctx: { cluster: 'c-1', basePath: '/org/ws/addons/agents' },
      patchAgent,
      agentAccess: vi.fn(async () => ({ uses: [], edge: false, workspaceAccess: true })),
    } as unknown as ApiClient

    const scope = effectScope()
    const cfg = scope.run(() => useAgentConfig({
      store: () => store,
      api: () => api,
      name: () => 'workspace-assistant',
      domID: id => id,
      authorityGuard: {
        captureAuthority: () => ({ store, api, epoch: 1, routeKey: 'agents/workspace-assistant/tools' }),
        authorityIsCurrent: () => true,
      },
    }))!

    // Custom granular rule is reported as 'custom', not silently 'allow'.
    expect(cfg.toolApprovalState(target, 'github-prod')).toBe('custom')
    expect(cfg.toolApprovalMode(target, 'github-prod')).toBe('custom')

    // Prefix wildcards, bare tool names, and sanitized connection prefixes match Go's NeedsApproval.
    const wildcardPrefix = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }, { name: 'my.github' }], requireApproval: ['github-prod__*'] },
        background: { connections: [], requireApproval: [] },
      },
    })
    expect(cfg.toolApprovalState(wildcardPrefix, 'github-prod')).toBe('custom')
    expect(cfg.toolApprovalMode(wildcardPrefix, 'github-prod')).toBe('custom')
    cfg.setToolApprovalMode(wildcardPrefix, 'github-prod', 'allow')
    expect(patchAgent).toHaveBeenCalledTimes(0)

    const sanitizedAndBare = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }, { name: 'my.github' }], requireApproval: ['my_github__*', 'my_github__merge_pr', 'github-prod__merge_pr', 'slack__post_message', 'run_command'] },
        background: { connections: [], requireApproval: [] },
      },
    })
    expect(cfg.toolApprovalState(sanitizedAndBare, 'my.github')).toBe('custom')
    expect(cfg.toolApprovalMode(sanitizedAndBare, 'my.github')).toBe('custom')
    expect(cfg.toolApprovalState(sanitizedAndBare, 'github-prod')).toBe('custom')
    expect(cfg.toolApprovalMode(sanitizedAndBare, 'github-prod')).toBe('custom')

    const unrelatedOnly = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['slack__post_message', 'run_command'] },
        background: { connections: [], requireApproval: [] },
      },
    })
    expect(cfg.toolApprovalState(unrelatedOnly, 'github-prod')).toBe('allow')
    expect(cfg.toolApprovalMode(unrelatedOnly, 'github-prod')).toBe('allow')

    const broadGlob = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['git*'] },
        background: { connections: [], requireApproval: [] },
      },
    })
    expect(cfg.toolApprovalState(broadGlob, 'github-prod')).toBe('custom')
    expect(cfg.toolApprovalMode(broadGlob, 'github-prod')).toBe('custom')

    // Keep an unsaved background draft — toggling interactive approval must NOT clobber it.
    cfg.approvalDrafts.background = 'custom-bg:*'
    cfg.setToolApprovalMode(target, 'github-prod', 'ask')
    await vi.waitFor(() => expect(cfg.saveState.tools.status).toBe('saved'))
    expect(patchAgent).toHaveBeenCalledTimes(1)
    expect(cfg.approvalDrafts.background).toBe('custom-bg:*')
    expect(patchAgent).toHaveBeenCalledWith('workspace-assistant', {
      spec: {
        tools: {
          interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['github-prod:create_issue', 'github-prod:*'] },
          background: { connections: [], requireApproval: ['*'] },
        },
      },
    })

    // Global '*' reports 'global-ask' and clicking Allow is a no-op (zero PATCHes).
    const globalAsk = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['*'] },
        background: { connections: [], requireApproval: ['*'] },
      },
    })
    expect(cfg.toolApprovalState(globalAsk, 'github-prod')).toBe('global-ask')
    expect(cfg.toolApprovalMode(globalAsk, 'github-prod')).toBe('ask')
    cfg.setToolApprovalMode(globalAsk, 'github-prod', 'allow')
    expect(patchAgent).toHaveBeenCalledTimes(1)

    // Clicking the already-active state is a no-op (zero PATCHes).
    const updated = makeAgent({
      tools: {
        interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['github-prod:create_issue', 'github-prod:*'] },
        background: { connections: [], requireApproval: ['*'] },
      },
    })
    cfg.setToolApprovalMode(updated, 'github-prod', 'ask')
    expect(patchAgent).toHaveBeenCalledTimes(1)

    expect(cfg.toolApprovalMode(updated, 'github-prod')).toBe('ask')
    cfg.setToolApprovalMode(updated, 'github-prod', 'allow')
    await vi.waitFor(() => expect(patchAgent).toHaveBeenCalledTimes(2))
    expect(patchAgent).toHaveBeenLastCalledWith('workspace-assistant', {
      spec: {
        tools: {
          interactive: { connections: [{ name: 'github-prod' }], requireApproval: ['github-prod:create_issue'] },
          background: { connections: [], requireApproval: ['*'] },
        },
      },
    })

    scope.stop()
  })
})
