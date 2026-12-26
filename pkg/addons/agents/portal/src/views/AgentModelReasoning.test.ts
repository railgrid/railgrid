import ts from 'typescript'
import { computed, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import chatSource from './AgentChat.vue?raw'
import threadsSource from './ThreadsWorkspace.vue?raw'
import { detectAIModelBrand, harnessLabelForName, providerTypeForHarness } from '@portal/agentkit/modelBrand'
import { loadAgentModelPreference, saveAgentModelPreference } from '@portal/agentkit/modelPreference'
import {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} from '@portal/agentkit/modelReasoning'
import { edgeHarnessModelsForAgent, modelUnreadyMessage } from '../agent-config'
import { mergeSessionMonotonic } from '@portal/agentkit/thread/sessionFreshness'

const section = chatSource.match(
  /\/\/ ---- per-thread model and reasoning effort ------------------------------------------[\s\S]*?(?=\n\/\/ ---- readiness:)/,
)?.[0] ?? ''

const compiled = ts.transpileModule(section, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setupModelPicker(options: {
  runtimeType?: 'Model' | 'Harness'
  modelRefName?: string
  harnessName?: 'claude' | 'codex' | 'antigravity' | ''
  defaultModel?: string
  fallbacks?: Array<{ name: string }>
  harnessEdgeModels?: Array<{ id: string; displayName?: string; reasoningEfforts?: string[]; defaultReasoningEffort?: string }>
  extraModels?: Array<Record<string, unknown>>
  extraProviders?: Array<Record<string, unknown>>
  sessionID?: string
  sessionModel?: string
  sessionSettings?: Record<string, unknown>
} = {}) {
  const storage = new Map<string, string>()
  ;(globalThis as Record<string, unknown>).localStorage = {
    getItem: (k: string) => storage.get(k) ?? null,
    setItem: (k: string, v: string) => { storage.set(k, String(v)) },
    removeItem: (k: string) => { storage.delete(k) },
  }
  const revision = ref(0)
  const props = ref({
    name: 'helper',
    api: { cluster: 'c-1' },
    store: {
      models: {
        data: [
          { metadata: { name: 'gpt-primary' }, spec: { displayName: 'GPT-5.2', providerRef: { name: 'openai' }, model: 'gpt-5.2', reasoningEffort: 'medium' } },
          { metadata: { name: 'claude-sonnet' }, spec: { displayName: 'Claude Sonnet 4.6', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-6' } },
          { metadata: { name: 'other-model' }, spec: { displayName: 'Other Model', providerRef: { name: 'openai' }, model: 'gpt-5' } },
          ...(options.extraModels ?? []),
        ],
      },
      modelProviders: {
        data: [
          { metadata: { name: 'openai' }, spec: { type: 'openai' } },
          { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
          ...(options.extraProviders ?? []),
        ],
      },
      edges: {
        data: [
          {
            kind: 'LinuxServer',
            metadata: { name: 'box' },
            status: {
              harnesses: [
                {
                  name: 'antigravity',
                  ready: true,
                  models: options.harnessEdgeModels ?? [
                    { id: 'gemini-4-hydrogen', displayName: 'Gemini 4 Hydrogen', reasoningEfforts: ['low', 'medium', 'high', 'xhigh'], defaultReasoningEffort: 'high' },
                    { id: 'gemini-4-neon', displayName: 'Gemini 4 Neon', reasoningEfforts: ['low', 'medium', 'high', 'xhigh'], defaultReasoningEffort: 'high' },
                  ],
                },
              ],
            },
          },
        ],
      },
    },
  })
  const slots = {}
  const agent = ref({
    metadata: { name: 'helper' },
    spec: {
      runtime: options.runtimeType === 'Harness'
        ? (options.harnessName === ''
            ? { type: 'Harness' }
            : {
                type: 'Harness',
                harness: {
                  edgeRef: { kind: 'LinuxServer', name: 'box' },
                  harness: options.harnessName ?? 'antigravity',
                  ...(options.defaultModel ? { defaultModel: options.defaultModel } : {}),
                },
              })
        : {
            type: 'Model',
            model: {
              modelRef: { name: options.modelRefName ?? 'gpt-primary' },
              fallbacks: options.fallbacks ?? [{ name: 'claude-sonnet' }],
            },
          },
    },
  })
  const harnessBacked = computed(() => agent.value.spec.runtime.type === 'Harness')
  const sessionID = ref(options.sessionID ?? '')
  const sessions = ref(
    options.sessionID
      ? [{ id: options.sessionID, model: options.sessionModel, settings: options.sessionSettings }]
      : [],
  )
  const activeSession = computed(() => sessions.value.find(s => s.id === sessionID.value))
  const chat = ref<{ sessionID: string; session?: Record<string, unknown> } | null>(
    options.sessionID ? { sessionID: options.sessionID, session: { id: options.sessionID, model: options.sessionModel, settings: options.sessionSettings } } : null,
  )
  const chatVersion = ref(0)
  const editSession = vi.fn(async (_agent: string, input: Record<string, unknown>) => ({
    ...activeSession.value,
    ...(typeof input.model === 'string' ? { model: input.model } : {}),
    ...(input.settings ? { settings: input.settings } : {}),
  }))

  const user = ref({ id: 'u-1', email: 'u1@example.com' })
  const propsProxy = new Proxy({}, { get: (_t, k) => (props.value as Record<string, unknown>)[k as string] })
  const state = new Function(
    'computed', 'ref', 'revision', 'props', 'propsProxy', 'slots', 'agent', 'harnessBacked', 'user',
    'sessionID', 'sessions', 'activeSession', 'chat', 'chatVersion',
    'effectiveEffortForModel', 'isUnsupportedReasoningEffort', 'normalizeReasoningEffortMap', 'reasoningEffortLabel', 'reasoningOptionsForModel', 'detectAIModelBrand', 'harnessLabelForName', 'providerTypeForHarness', 'loadAgentModelPreference', 'saveAgentModelPreference', 'edgeHarnessModelsForAgent', 'modelUnreadyMessage',
    'captureAuthority', 'authorityIsCurrent', 'mergeSessionMonotonic',
    `${compiled.replace(/props\./g, 'propsProxy.')}
    return {
      draftModel, draftReasoningEffortByModel, menuModels, showModelReasoningPicker, showUnifiedModelMenu, harnessDisplayLabel, hasComposerActions,
      selectedModelID,
      loadDraftModelPreference, selectSessionModel, selectModelAndEffort, modelSaveError, retryModelSave,
    }`,
  )(
    computed, ref, revision, props, propsProxy, slots, agent, harnessBacked, user,
    sessionID, sessions, activeSession, chat, chatVersion,
    effectiveEffortForModel, isUnsupportedReasoningEffort, normalizeReasoningEffortMap, reasoningEffortLabel, reasoningOptionsForModel, detectAIModelBrand, harnessLabelForName, providerTypeForHarness, loadAgentModelPreference, saveAgentModelPreference, edgeHarnessModelsForAgent, modelUnreadyMessage,
    () => ({ api: { editSession } }), () => true, mergeSessionMonotonic,
  )

  return { editSession, sessions, props, revision, ...state }
}

describe('AgentChat per-thread model and reasoning effort picker', () => {
  it('wires AIAgentModelMenu into AgentChat composer #actions and exposes edge-catalog models and efforts for Harness agents', () => {
    expect(chatSource).toContain('<AIAgentModelMenu')
    expect(chatSource).toContain(':selection-disabled="sending || composerHasActiveRun"')
    expect(chatSource).toContain(':selection-disabled-reason=')
    expect(chatSource).not.toContain(':disabled="sending || composerHasActiveRun"\n                        :models-disabled=')
    expect(chatSource).toContain(':models-disabled="!sessionInputReady || !agentReady"')
    expect(chatSource).toContain('@select-model-effort="selectModelAndEffort"')
    expect(chatSource).toContain('@select-agent="emit(\'select-agent\', $event)"')
    expect(chatSource).not.toContain('<AIModelReasoningPicker')

    expect(threadsSource).toContain(':agent-choices="composerAgentChoices"')
    expect(threadsSource).toContain(':can-switch-agent="!activeSessionID"')
    expect(threadsSource).toContain('@select-agent="selectComposeAgent"')
    expect(threadsSource).not.toContain('agents-composer-agent-picker')

    const emptyHarness = setupModelPicker({ runtimeType: 'Harness', harnessName: '' })
    expect(emptyHarness.showModelReasoningPicker.value).toBe(false)
    expect(emptyHarness.menuModels.value).toEqual([])
    expect(emptyHarness.harnessDisplayLabel.value).toBe('Harness')

    const harness = setupModelPicker({ runtimeType: 'Harness', harnessName: 'antigravity', defaultModel: 'gemini-4-hydrogen' })
    expect(harness.showModelReasoningPicker.value).toBe(true)
    expect(harness.menuModels.value.map((m: { id: string; brand: string | null }) => ({ id: m.id, brand: m.brand }))).toEqual([
      { id: 'gemini-4-hydrogen', brand: 'google' },
      { id: 'gemini-4-neon', brand: 'google' },
    ])
    const hydrogen = harness.menuModels.value.find((m: { id: string }) => m.id === 'gemini-4-hydrogen')
    expect(hydrogen?.effortOptions.map((o: { value: string }) => o.value)).toEqual(['low', 'medium', 'high', 'xhigh'])
    expect(hydrogen?.defaultEffortLabel).toBe('High')
    const neon = harness.menuModels.value.find((m: { id: string }) => m.id === 'gemini-4-neon')
    expect(neon?.defaultEffortLabel).toBe('High')
  })

  it('scopes menuModels with brand metadata to Agent CR models and selects provider/model-aware effort stops', () => {
    const s = setupModelPicker()
    expect(s.showUnifiedModelMenu.value).toBe(true)
    expect(s.menuModels.value.map((m: { id: string; brand: string | null }) => ({ id: m.id, brand: m.brand }))).toEqual([
      { id: 'gpt-primary', brand: 'openai' },
      { id: 'claude-sonnet', brand: 'anthropic' },
    ])
    expect(s.selectedModelID.value).toBe('gpt-primary')
    const gptChoice = s.menuModels.value.find((m: { id: string }) => m.id === 'gpt-primary')
    expect(gptChoice?.defaultEffortLabel).toBe('Medium')
    expect(gptChoice?.effortOptions.map((o: { value: string }) => o.value)).toEqual(['minimal', 'low', 'medium', 'high', 'xhigh'])
  })

  it('preserves existing session settings (project/folder) when atomically saving model and effort', async () => {
    const s = setupModelPicker({
      sessionID: 'sess-1',
      sessionModel: 'gpt-primary',
      sessionSettings: { project: 'my-app', folder: 'work' },
    })

    await s.selectModelAndEffort({ modelID: 'claude-sonnet', effort: 'max' })
    expect(s.editSession).toHaveBeenCalledTimes(1)
    expect(s.editSession).toHaveBeenLastCalledWith('helper', {
      sessionID: 'sess-1',
      model: 'claude-sonnet',
      settings: {
        project: 'my-app',
        folder: 'work',
        reasoningEffortByModel: { 'claude-sonnet': 'max' },
      },
    })
    expect(s.selectedModelID.value).toBe('claude-sonnet')
    const claudeChoice = s.menuModels.value.find((m: { id: string }) => m.id === 'claude-sonnet')
    expect(claudeChoice?.effort).toBe('max')
  })

  it('omits missing synthetic default model placeholder from menuModels', () => {
    const s = setupModelPicker({ modelRefName: 'default', fallbacks: [] })
    expect(s.menuModels.value).toEqual([])
    expect(s.showModelReasoningPicker.value).toBe(false)
  })

  it('marks unready models in menuModels with ready: false and statusMessage without hiding them', () => {
    const s = setupModelPicker({
      modelRefName: 'claude-sonnet',
      fallbacks: [{ name: 'gemini-4-hydrogen' }],
      extraProviders: [{ metadata: { name: 'google' }, spec: { type: 'google' } }],
      extraModels: [
        {
          metadata: { name: 'gemini-4-hydrogen' },
          spec: { displayName: 'Gemini 4 Hydrogen', providerRef: { name: 'google' }, model: 'gemini-4-hydrogen' },
          status: { conditions: [{ type: 'Ready', status: 'False', message: 'provider "google" lookup timed out' }] },
        },
      ],
    })
    const primary = s.menuModels.value.find((m: { id: string }) => m.id === 'claude-sonnet')
    const fallback = s.menuModels.value.find((m: { id: string }) => m.id === 'gemini-4-hydrogen')
    expect(primary?.ready).toBeUndefined()
    expect(fallback?.ready).toBe(false)
    expect(fallback?.statusMessage).toBe('provider "google" lookup timed out')
  })

  it('tracks revision.value when edges arrive later and falls back cleanly for claude-code harness models', () => {
    const s = setupModelPicker({
      runtimeType: 'Harness',
      harnessName: 'claude',
      defaultModel: 'opus',
    })
    // Before the edge reports claude harness models, fallback gives standard Claude effort stops.
    s.props.value.store.edges.data = []
    s.revision.value += 1
    expect(
      s.menuModels.value.find((m: { id: string }) => m.id === 'opus')?.effortOptions.map((o: { value: string }) => o.value),
    ).toEqual(['low', 'medium', 'high', 'max'])

    // Once edges load and revision bumps (without changing agent ref), menuModels picks up all edge models and efforts.
    s.props.value.store.edges.data = [
      {
        kind: 'LinuxServer',
        metadata: { name: 'box' },
        status: {
          harnesses: [
            {
              name: 'claude',
              ready: true,
              models: [
                { id: 'opus', displayName: 'Opus 5.5', reasoningEfforts: ['low', 'medium', 'high', 'xhigh', 'max'] },
                { id: 'haiku', displayName: 'Haiku 5.5', reasoningEfforts: ['low', 'medium', 'high', 'xhigh', 'max'] },
              ],
            },
          ],
        },
      },
    ]
    s.revision.value += 1
    expect(s.menuModels.value.map((m: { id: string }) => m.id)).toEqual(['opus', 'haiku'])
    expect(
      s.menuModels.value.find((m: { id: string }) => m.id === 'haiku')?.effortOptions.map((o: { value: string }) => o.value),
    ).toEqual(['low', 'medium', 'high', 'xhigh', 'max'])
  })

  it('persists selected model and effort to localStorage and restores via loadDraftModelPreference', async () => {
    const s = setupModelPicker({
      runtimeType: 'Harness',
      harnessName: 'antigravity',
      defaultModel: 'gemini-4-hydrogen',
    })
    await s.selectModelAndEffort({ modelID: 'gemini-4-neon', effort: 'xhigh' })
    expect(s.selectedModelID.value).toBe('gemini-4-neon')

    s.draftModel.value = ''
    s.draftReasoningEffortByModel.value = {}
    s.loadDraftModelPreference()
    expect(s.draftModel.value).toBe('gemini-4-neon')
    expect(s.draftReasoningEffortByModel.value).toEqual({ 'gemini-4-neon': 'xhigh' })
    expect(s.selectedModelID.value).toBe('gemini-4-neon')
  })
})
