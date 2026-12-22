import ts from 'typescript'
import { computed, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import chatSource from './AgentChat.vue?raw'
import threadsSource from './ThreadsWorkspace.vue?raw'
import { detectAIModelBrand } from '@portal/agentkit/modelBrand'
import {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} from '@portal/agentkit/modelReasoning'
import { edgeHarnessModelsForAgent, modelUnreadyMessage } from '../agent-config'

const section = chatSource.match(
  /\/\/ ---- per-thread model and reasoning effort ------------------------------------------[\s\S]*?(?=\n\/\/ ---- readiness:)/,
)?.[0] ?? ''

const compiled = ts.transpileModule(section, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setupModelPicker(options: {
  runtimeType?: 'Model' | 'Harness'
  modelRefName?: string
  fallbacks?: Array<{ name: string }>
  harnessModels?: Array<{ name: string }>
  harnessEdgeModels?: Array<{ id: string; displayName?: string; reasoningEfforts?: string[]; defaultReasoningEffort?: string }>
  extraModels?: Array<Record<string, unknown>>
  extraProviders?: Array<Record<string, unknown>>
  sessionID?: string
  sessionModel?: string
  sessionSettings?: Record<string, unknown>
} = {}) {
  const revision = ref(0)
  const props = ref({
    name: 'helper',
    store: {
      models: {
        data: [
          { metadata: { name: 'gpt-primary' }, spec: { displayName: 'GPT-5.2', providerRef: { name: 'openai' }, model: 'gpt-5.2', reasoningEffort: 'medium' } },
          { metadata: { name: 'claude-sonnet' }, spec: { displayName: 'Claude Sonnet 4.6', providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-6' } },
          { metadata: { name: 'other-model' }, spec: { displayName: 'Other Model', providerRef: { name: 'openai' }, model: 'gpt-5' } },
          { metadata: { name: 'agy-hydrogen' }, spec: { displayName: 'Gemini 4 Hydrogen', providerRef: { name: 'antigravity' }, model: 'gemini-4-hydrogen' } },
          { metadata: { name: 'agy-neon' }, spec: { displayName: 'Gemini 4 Neon', providerRef: { name: 'antigravity' }, model: 'gemini-4-neon', reasoningEffort: 'xhigh' } },
          ...(options.extraModels ?? []),
        ],
      },
      modelProviders: {
        data: [
          { metadata: { name: 'openai' }, spec: { type: 'openai' } },
          { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
          { metadata: { name: 'antigravity' }, spec: { type: 'antigravity', authMode: 'host' } },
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
        ? (options.modelRefName === ''
            ? { type: 'Harness' }
            : {
                type: 'Harness',
                harness: {
                  edgeRef: { kind: 'LinuxServer', name: 'box' },
                  modelRef: { name: options.modelRefName ?? 'agy-hydrogen' },
                  models: options.harnessModels ?? [{ name: 'agy-neon' }],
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

  const propsProxy = new Proxy({}, { get: (_t, k) => (props.value as Record<string, unknown>)[k as string] })
  const state = new Function(
    'computed', 'ref', 'revision', 'props', 'propsProxy', 'slots', 'agent', 'harnessBacked',
    'sessionID', 'sessions', 'activeSession', 'chat', 'chatVersion',
    'effectiveEffortForModel', 'isUnsupportedReasoningEffort', 'normalizeReasoningEffortMap', 'reasoningEffortLabel', 'reasoningOptionsForModel', 'detectAIModelBrand', 'edgeHarnessModelsForAgent', 'modelUnreadyMessage',
    'captureAuthority', 'authorityIsCurrent',
    `${compiled.replace(/props\./g, 'propsProxy.')}
    return {
      draftModel, draftReasoningEffortByModel, menuModels, showModelReasoningPicker, showUnifiedModelMenu, harnessDisplayLabel, hasComposerActions,
      selectedModelID,
      selectSessionModel, selectModelAndEffort, modelSaveError, retryModelSave,
    }`,
  )(
    computed, ref, revision, props, propsProxy, slots, agent, harnessBacked,
    sessionID, sessions, activeSession, chat, chatVersion,
    effectiveEffortForModel, isUnsupportedReasoningEffort, normalizeReasoningEffortMap, reasoningEffortLabel, reasoningOptionsForModel, detectAIModelBrand, edgeHarnessModelsForAgent, modelUnreadyMessage,
    () => ({ api: { editSession } }), () => true,
  )

  return { editSession, sessions, props, revision, ...state }
}

describe('AgentChat per-thread model and reasoning effort picker', () => {
  it('wires AIAgentModelMenu into AgentChat composer #actions and exposes edge-catalog models and efforts for Harness agents', () => {
    expect(chatSource).toContain('<AIAgentModelMenu')
    expect(chatSource).toContain('@select-model-effort="selectModelAndEffort"')
    expect(chatSource).toContain('@select-agent="emit(\'select-agent\', $event)"')
    expect(chatSource).not.toContain('<AIModelReasoningPicker')

    expect(threadsSource).toContain(':agent-choices="composerAgentChoices"')
    expect(threadsSource).toContain(':can-switch-agent="!activeSessionID"')
    expect(threadsSource).toContain('@select-agent="selectComposeAgent"')
    expect(threadsSource).not.toContain('agents-composer-agent-picker')

    const emptyHarness = setupModelPicker({ runtimeType: 'Harness', modelRefName: '' })
    expect(emptyHarness.showModelReasoningPicker.value).toBe(false)
    expect(emptyHarness.menuModels.value).toEqual([])
    expect(emptyHarness.harnessDisplayLabel.value).toBe('Harness')

    const harness = setupModelPicker({ runtimeType: 'Harness' })
    expect(harness.showModelReasoningPicker.value).toBe(true)
    expect(harness.menuModels.value.map((m: { id: string; brand: string | null }) => ({ id: m.id, brand: m.brand }))).toEqual([
      { id: 'agy-hydrogen', brand: 'google' },
      { id: 'agy-neon', brand: 'google' },
    ])
    const hydrogen = harness.menuModels.value.find((m: { id: string }) => m.id === 'agy-hydrogen')
    expect(hydrogen?.effortOptions.map((o: { value: string }) => o.value)).toEqual(['low', 'medium', 'high', 'xhigh'])
    expect(hydrogen?.defaultEffortLabel).toBe('High')
    const neon = harness.menuModels.value.find((m: { id: string }) => m.id === 'agy-neon')
    expect(neon?.defaultEffortLabel).toBe('Extra high')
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
      modelRefName: 'claude-opus-host',
      harnessModels: [{ name: 'claude-haiku-host' }],
      extraProviders: [{ metadata: { name: 'claude-host' }, spec: { type: 'claude-code', authMode: 'host' } }],
      extraModels: [
        { metadata: { name: 'claude-opus-host' }, spec: { displayName: 'Claude Opus', providerRef: { name: 'claude-host' }, model: 'opus' } },
        { metadata: { name: 'claude-haiku-host' }, spec: { displayName: 'Claude Haiku', providerRef: { name: 'claude-host' }, model: 'haiku' } },
      ],
    })
    // Before the edge reports claude harness models, fallback gives standard Claude effort stops.
    s.props.value.store.edges.data = []
    s.revision.value += 1
    expect(
      s.menuModels.value.find((m: { id: string }) => m.id === 'claude-haiku-host')?.effortOptions.map((o: { value: string }) => o.value),
    ).toEqual(['low', 'medium', 'high', 'max'])

    // Once edges load and revision bumps (without changing agent ref), menuModels picks up edge-reported efforts.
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
    expect(
      s.menuModels.value.find((m: { id: string }) => m.id === 'claude-haiku-host')?.effortOptions.map((o: { value: string }) => o.value),
    ).toEqual(['low', 'medium', 'high', 'xhigh', 'max'])
  })
})
