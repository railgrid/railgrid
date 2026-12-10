import ts from 'typescript'
import { computed, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import chatSource from './AgentChat.vue?raw'
import {
  effectiveEffortForModel,
  isUnsupportedReasoningEffort,
  normalizeReasoningEffortMap,
  reasoningEffortLabel,
  reasoningOptionsForModel,
} from '@portal/agentkit/modelReasoning'

const section = chatSource.match(
  /\/\/ ---- per-thread model and reasoning effort ------------------------------------------[\s\S]*?(?=\n\/\/ ---- readiness:)/,
)?.[0] ?? ''

const compiled = ts.transpileModule(section, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setupModelPicker(options: {
  runtimeType?: 'Model' | 'Harness'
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
        ],
      },
      modelProviders: {
        data: [
          { metadata: { name: 'openai' }, spec: { type: 'openai' } },
          { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
        ],
      },
    },
  })
  const slots = {}
  const agent = ref({
    metadata: { name: 'helper' },
    spec: {
      runtime: options.runtimeType === 'Harness'
        ? { type: 'Harness' }
        : {
            type: 'Model',
            model: {
              modelRef: { name: 'gpt-primary' },
              fallbacks: [{ name: 'claude-sonnet' }],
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
    'effectiveEffortForModel', 'isUnsupportedReasoningEffort', 'normalizeReasoningEffortMap', 'reasoningEffortLabel', 'reasoningOptionsForModel',
    'captureAuthority', 'authorityIsCurrent',
    `${compiled.replace(/props\./g, 'propsProxy.')}
    return {
      draftModel, draftReasoningEffortByModel, pickerModels, showModelReasoningPicker, hasComposerActions,
      selectedModelID, selectedEffortOptions, selectedModelDefaultEffortLabel, selectedEffort,
      selectSessionModel, updateSessionEffort, modelSaveError, retryModelSave,
    }`,
  )(
    computed, ref, revision, props, propsProxy, slots, agent, harnessBacked,
    sessionID, sessions, activeSession, chat, chatVersion,
    effectiveEffortForModel, isUnsupportedReasoningEffort, normalizeReasoningEffortMap, reasoningEffortLabel, reasoningOptionsForModel,
    () => ({ api: { editSession } }), () => true,
  )

  return { editSession, sessions, ...state }
}

describe('AgentChat per-thread model and reasoning effort picker', () => {
  it('wires AIModelReasoningPicker into AgentChat composer #actions and hides for Harness agents', () => {
    expect(chatSource).toContain('<AIModelReasoningPicker')
    expect(chatSource).toContain('@select="selectSessionModel"')
    expect(chatSource).toContain('@update:effort="updateSessionEffort"')

    const harness = setupModelPicker({ runtimeType: 'Harness' })
    expect(harness.showModelReasoningPicker.value).toBe(false)
    expect(harness.pickerModels.value).toEqual([])
  })

  it('scopes pickerModels to Agent CR models and selects provider/model-aware effort stops', () => {
    const s = setupModelPicker()
    expect(s.showModelReasoningPicker.value).toBe(true)
    expect(s.pickerModels.value.map((m: { id: string }) => m.id)).toEqual(['gpt-primary', 'claude-sonnet'])
    expect(s.selectedModelID.value).toBe('gpt-primary')
    expect(s.selectedModelDefaultEffortLabel.value).toBe('Medium')
    expect(s.selectedEffortOptions.value.map((o: { value: string }) => o.value)).toEqual(['minimal', 'low', 'medium', 'high', 'xhigh'])
  })

  it('preserves existing session settings (project/folder) when saving per-thread effort and model', async () => {
    const s = setupModelPicker({
      sessionID: 'sess-1',
      sessionModel: 'gpt-primary',
      sessionSettings: { project: 'my-app', folder: 'work' },
    })

    await s.selectSessionModel('claude-sonnet')
    expect(s.editSession).toHaveBeenLastCalledWith('helper', {
      sessionID: 'sess-1',
      model: 'claude-sonnet',
    })
    expect(s.selectedModelID.value).toBe('claude-sonnet')
    expect(s.selectedEffortOptions.value.map((o: { value: string }) => o.value)).toEqual(['low', 'medium', 'high', 'max'])

    await s.updateSessionEffort('max')
    expect(s.editSession).toHaveBeenLastCalledWith('helper', {
      sessionID: 'sess-1',
      settings: {
        project: 'my-app',
        folder: 'work',
        reasoningEffortByModel: { 'claude-sonnet': 'max' },
      },
    })
    expect(s.selectedEffort.value).toBe('max')
  })
})
