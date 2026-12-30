import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it } from 'vitest'
import blockedSource from './AgentBlockedState.vue?raw'
import { aiPageHref } from '../api'
import type { BlockedAgentRecovery } from '../blockedRecovery'
import type { SetupStep } from '../readiness'

const blockedScript = blockedSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledBlocked = ts.transpileModule(
  blockedScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

const STEPS: SetupStep[] = [
  { type: 'IdentityReady', label: 'Identity', state: 'done' },
  { type: 'PermissionsReady', label: 'Permissions', state: 'done' },
  { type: 'ModelUsable', label: 'Model', state: 'blocked', message: 'Missing model' },
  { type: 'ToolConnectionsUsable', label: 'Tool connections', state: 'done' },
  { type: 'SkillsResolved', label: 'Skills', state: 'done' },
  { type: 'ChannelsResolved', label: 'Channels', state: 'done' },
  { type: 'BackendReady', label: 'Runtime', state: 'done' },
  { type: 'Validated', label: 'Configuration', state: 'done' },
]

function mountBlocked({
  recovery,
  setupSteps = STEPS,
  switching = false,
}: {
  recovery: BlockedAgentRecovery
  setupSteps?: SetupStep[]
  switching?: boolean
}) {
  const emitted: Array<{ event: string; args: unknown[] }> = []
  const props = reactive({
    agentName: 'Workspace Assistant',
    recovery,
    setupSteps,
    ctx: { hrefFor: ({ addon, path }: { addon: string; path?: string }) => `/org/ws/addons/${addon}/${path ?? ''}` },
    compact: false,
    switching,
    switchError: '',
  })

  const state = new Function(
    'computed', 'ref', 'useId', 'watch',
    'ArrowRight', 'Check', 'ChevronRight', 'Circle', 'Cpu', 'Loader2', 'TriangleAlert', 'Wrench',
    'InlineNotification', 'aiPageHref',
    'defineProps', 'withDefaults', 'defineEmits',
    `${compiledBlocked}
    return { selectedModel, diagSummary, failingDiagnosticNote, primaryAiHref, manageModelsHref, applySelectedModel, switchToModel, stepSelectedModel }`,
  )(
    computed, ref, () => 'test-id', watch,
    {}, {}, {}, {}, {}, {}, {}, {},
    {}, aiPageHref,
    () => props,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  )

  return { ...state, props, emitted }
}

describe('AgentBlockedState', () => {
  it('computes smart deep-link href and diagnostics ratio for 0 workspace models without mentioning default', () => {
    expect(blockedSource).not.toMatch(/\bdefault\b.*is not there/i)
    expect(blockedSource).toContain('data-agent-blocked-card')
    expect(blockedSource).toContain('agents-blocked-diag')
    expect(blockedSource).toContain('agents-blocked-contour')

    const view = mountBlocked({
      setupSteps: [
        ...STEPS.filter(s => s.type !== 'ModelUsable'),
        { type: 'ModelUsable', label: 'Model', state: 'blocked', message: 'Model "default" is not there' },
      ],
      recovery: {
        kind: 'no-workspace-models',
        hasProvider: false,
        hasReadyProvider: false,
        setup: { path: 'create/provider', label: 'Connect provider' },
      },
    })
    expect(view.diagSummary.value).toBe('7/8 ready')
    expect(view.failingDiagnosticNote.value).toBe('No chat models are configured in this workspace yet.')
    expect(view.primaryAiHref.value).toBe('/org/ws/addons/ai/create/provider')
  })

  it('defaults to first ready choice for missing-model-switch and emits switch-model cleanly', () => {
    const view = mountBlocked({
      setupSteps: [
        ...STEPS.filter(s => s.type !== 'ModelUsable'),
        { type: 'ModelUsable', label: 'Model', state: 'blocked', message: 'Model "gpt-4o-old" is not there' },
      ],
      recovery: {
        kind: 'missing-model-switch',
        missingModelName: 'gpt-4o-old',
        availableModels: [
          { name: 'claude-sonnet', label: 'Claude Sonnet', providerName: 'anthropic', providerType: 'anthropic', ready: true, isDefault: true },
          { name: 'gpt-5-mini', label: 'GPT-5 Mini', providerName: 'openai', providerType: 'openai', ready: true, isDefault: false },
        ],
      },
    })
    expect(view.failingDiagnosticNote.value).toBe('Model "gpt-4o-old" is not there')
    expect(view.selectedModel.value).toBe('claude-sonnet')
    view.selectedModel.value = 'gpt-5-mini'
    view.stepSelectedModel(1)
    expect(view.selectedModel.value).toBe('claude-sonnet')
    view.stepSelectedModel(-1)
    expect(view.selectedModel.value).toBe('gpt-5-mini')

    view.applySelectedModel()
    expect(view.emitted).toEqual([{ event: 'switch-model', args: ['gpt-5-mini'] }])

    view.props.switching = true
    view.applySelectedModel()
    expect(view.emitted).toHaveLength(1)
  })

  it('links to broken model settings and allows alternate model quick-switch on ModelNotReady', () => {
    const view = mountBlocked({
      recovery: {
        kind: 'model-not-ready',
        modelName: 'openai/gpt-5',
        detail: 'Provider openai returned 401 Unauthorized',
        settingsPath: 'models/openai%2Fgpt-5',
        alternateReadyModels: [
          { name: 'claude-sonnet', label: 'Claude Sonnet', providerName: 'anthropic', providerType: 'anthropic', ready: true, isDefault: true },
        ],
      },
    })
    expect(view.primaryAiHref.value).toBe('/org/ws/addons/ai/models/openai%2Fgpt-5')
    view.switchToModel('claude-sonnet')
    expect(view.emitted).toEqual([{ event: 'switch-model', args: ['claude-sonnet'] }])
  })

  it('sanitizes Diagnostics note for default sentinel and preserves recovery.detail for other-blocker', () => {
    const viewDefault = mountBlocked({
      setupSteps: [
        ...STEPS.filter(s => s.type !== 'ModelUsable'),
        { type: 'ModelUsable', label: 'Model', state: 'blocked', message: 'Model "default" is not there' },
      ],
      recovery: {
        kind: 'missing-model-switch',
        missingModelName: '',
        availableModels: [
          { name: 'claude-sonnet', label: 'Claude Sonnet', providerName: 'anthropic', providerType: 'anthropic', ready: true, isDefault: true },
        ],
      },
    })
    expect(viewDefault.failingDiagnosticNote.value).toBe('No workspace model is assigned to this agent yet.')

    const viewOther = mountBlocked({
      setupSteps: [
        ...STEPS.filter(s => s.type !== 'ModelUsable'),
        { type: 'ModelUsable', label: 'Model', state: 'blocked', message: 'Model "default" is not there' },
      ],
      recovery: {
        kind: 'other-blocker',
        stepLabel: 'Model',
        detail: 'No workspace model is assigned to this agent yet.',
        fix: 'models',
        fixLabel: 'Manage models',
      },
    })
    expect(viewOther.failingDiagnosticNote.value).toBe('No workspace model is assigned to this agent yet.')
  })
})
