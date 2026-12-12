import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import modelFieldSource from '../components/AgentModelField.vue?raw'
import agentCreateSource from './AgentCreate.vue?raw'
import {
  chatModelProviders,
  chatModels,
  modelLabel,
  modelReady,
  providerDiscoveredModels,
  uniqueModelName,
} from '../agent-config'
import type { Model, ModelProvider } from '../types'
import type { AppStore } from '../store'

const modelFieldScript = modelFieldSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const modelFieldTemplate = modelFieldSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''
const compiledModelField = ts.transpileModule(
  modelFieldScript
    .replace(/^import type .*$/gm, '')
    .replace(/^import [\s\S]*?from ['"][^'"]+['"]\s*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function makeStore(models: Model[], modelProviders: ModelProvider[], loadingModels = false): AppStore {
  return reactive({
    models: { data: models, loading: loadingModels, error: null, loaded: true, hasSnapshot: true },
    modelProviders: { data: modelProviders, loading: false, error: null, loaded: true, hasSnapshot: true },
    refresh: vi.fn(async () => {}),
  }) as unknown as AppStore
}

function setupModelField(opts: {
  models?: Model[]
  modelProviders?: ModelProvider[]
  modelValue?: string
  disabled?: boolean
  checking?: boolean
  loadingModels?: boolean
  createModel?: ReturnType<typeof vi.fn>
}) {
  const store = makeStore(opts.models ?? [], opts.modelProviders ?? [], opts.loadingModels ?? false)
  const createModel = opts.createModel ?? vi.fn(async (name: string, providerName: string, model: string) => ({
    metadata: { name },
    spec: { providerRef: { name: providerName }, model },
  }))
  const props = reactive({
    store,
    api: {
      ctx: { basePath: '/services/portal', cluster: 'root:org', fetch: vi.fn() },
      createModel,
    },
    modelValue: opts.modelValue ?? '',
    disabled: opts.disabled ?? false,
    error: '',
    checking: opts.checking ?? false,
  })
  const emit = vi.fn()
  const toast = vi.fn()
  const state = new Function(
    'computed', 'ref', 'watch',
    'toast', 'aiPageHref', 'errorMessage',
    'chatModelProviders', 'chatModels', 'modelLabel', 'modelReady', 'providerDiscoveredModels', 'uniqueModelName',
    'useStoreRevision', 'withDefaults', 'defineProps', 'defineEmits',
    `${compiledModelField}
    return {
      chatModelList, credentialOptions, selectedModel, selectedModelReady,
      chatProviders, soleProvider, providerOptions, isChecking,
      quickAddOpen, quickAddBusy, quickAddError,
      selectedProviderName, selectedModelChoice, customModelId,
      discoveredModels, discoveredModelOptions, showCustomInput, resolvedModelId,
      toggleQuickAdd, submitQuickAdd
    }`,
  )(
    computed, ref, watch,
    toast, (_ctx: unknown, p: string) => `#ai/${p}`, (e: unknown) => (e instanceof Error ? e.message : String(e)),
    chatModelProviders, chatModels, modelLabel, modelReady, providerDiscoveredModels, uniqueModelName,
    () => ref(1), <T,>(p: T) => p, () => props, () => emit,
  )
  return { props, store, emit, toast, createModel, ...state }
}

describe('agent-config chat provider & unique model name helpers', () => {
  it('filters out coding harness providers and keeps chat providers', () => {
    const store = makeStore([], [
      { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
      { metadata: { name: 'claude-harness' }, spec: { type: 'claude-code' } },
      { metadata: { name: 'codex-harness' }, spec: { type: 'codex' } },
      { metadata: { name: 'agy-harness' }, spec: { type: 'antigravity' } },
      { metadata: { name: 'openai' }, spec: { type: 'openai' } },
    ])
    expect(chatModelProviders(store).map(p => p.metadata.name)).toEqual(['anthropic', 'openai'])
  })

  it('deduplicates and trims discovered models on a provider', () => {
    expect(providerDiscoveredModels({
      metadata: { name: 'anthropic' },
      spec: { type: 'anthropic' },
      status: { models: [' claude-sonnet-4-5 ', '', 'claude-sonnet-4-5', 'claude-opus-4-1'] },
    })).toEqual(['claude-sonnet-4-5', 'claude-opus-4-1'])
  })

  it('derives DNS-safe unique Model names from model IDs', () => {
    const existing: Model[] = [
      { metadata: { name: 'claude-sonnet-4-5' }, spec: { providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-5' } },
      { metadata: { name: 'claude-sonnet-4-5-2' }, spec: { providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-5' } },
    ]
    expect(uniqueModelName('OpenAI/GPT-5', [])).toBe('openai-gpt-5')
    expect(uniqueModelName('claude-sonnet-4-5', existing)).toBe('claude-sonnet-4-5-3')
  })
})

describe('AgentModelField states and quick-add flow', () => {
  it('enters no-provider state cleanly when workspace has no chat providers or models', () => {
    const field = setupModelField({
      modelProviders: [{ metadata: { name: 'claude-harness' }, spec: { type: 'claude-code' } }],
    })
    expect(field.credentialOptions.value).toEqual([])
    expect(field.chatProviders.value).toEqual([])
    expect(field.isChecking.value).toBe(false)
    expect(modelFieldTemplate).toContain('No chat model in this workspace')
    expect(modelFieldTemplate).toContain("aiPageHref(api.ctx, 'create/provider')")
  })

  it('enters checking state while models are being refreshed', () => {
    const field = setupModelField({ checking: true })
    expect(field.isChecking.value).toBe(true)
    expect(modelFieldTemplate).toContain('Checking workspace for new models…')
  })

  it('supports inline quick-add from an existing provider and selects the new model', async () => {
    const field = setupModelField({
      modelProviders: [
        {
          metadata: { name: 'anthropic' },
          spec: { type: 'anthropic' },
          status: { models: ['claude-sonnet-4-5', 'claude-opus-4-1'] },
        },
      ],
    })
    expect(field.soleProvider.value?.metadata.name).toBe('anthropic')
    expect(field.discoveredModels.value).toEqual(['claude-sonnet-4-5', 'claude-opus-4-1'])
    expect(field.selectedModelChoice.value).toBe('claude-sonnet-4-5')

    field.toggleQuickAdd()
    expect(field.quickAddOpen.value).toBe(true)

    await field.submitQuickAdd()
    expect(field.createModel).toHaveBeenCalledWith(
      'claude-sonnet-4-5',
      'anthropic',
      'claude-sonnet-4-5',
      { displayName: 'claude-sonnet-4-5', default: true },
    )
    expect(field.store.refresh).toHaveBeenCalledWith('models')
    expect(field.emit).toHaveBeenCalledWith('update:modelValue', 'claude-sonnet-4-5')
    expect(field.quickAddOpen.value).toBe(false)
    expect(field.toast).toHaveBeenCalledWith('info', 'Model connected.')
  })

  it('allows entering a custom model ID and preserves drawer state on API error', async () => {
    const createModel = vi.fn().mockRejectedValue(new Error('forbidden'))
    const field = setupModelField({
      modelProviders: [{ metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } }],
      createModel,
    })
    field.toggleQuickAdd()
    expect(field.showCustomInput.value).toBe(true)
    field.customModelId.value = 'claude-3-7-sonnet'
    expect(field.resolvedModelId.value).toBe('claude-3-7-sonnet')

    await field.submitQuickAdd()
    expect(field.quickAddError.value).toBe('forbidden')
    expect(field.quickAddOpen.value).toBe(true)
    expect(field.quickAddBusy.value).toBe(false)
  })

  it('computes ready status when a ready chat model is selected', () => {
    const field = setupModelField({
      models: [
        {
          metadata: { name: 'claude-sonnet-4-5' },
          spec: { providerRef: { name: 'anthropic' }, model: 'claude-sonnet-4-5', default: true },
          status: { conditions: [{ type: 'Ready', status: 'True' }] },
        },
      ],
      modelProviders: [{ metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } }],
      modelValue: 'claude-sonnet-4-5',
    })
    expect(field.credentialOptions.value).toHaveLength(1)
    expect(field.selectedModelReady.value).toBe(true)
  })

  it('hides the empty select placeholder, prevents accidental form submit, and sizes icons cleanly', () => {
    expect(modelFieldTemplate).toContain('placeholder="Select a model"')
    expect(modelFieldTemplate).not.toContain('— pick a model —')
    expect(agentCreateSource).not.toContain('— pick a model —')
    expect(agentCreateSource).not.toContain('<ExternalLink aria-hidden="true" />')
    expect(modelFieldTemplate).not.toContain('<ExternalLink aria-hidden="true" />')
    expect(modelFieldTemplate).toContain('@keydown.enter.prevent="submitQuickAdd"')
    const buttonTags = modelFieldTemplate.match(/<button\b[^>]*>/g) ?? []
    expect(buttonTags.length).toBeGreaterThanOrEqual(4)
    expect(agentCreateSource).toContain('<AgentModelField')
    expect(agentCreateSource).toContain(':checking="checkingModels"')
    expect(agentCreateSource).toContain('@refresh="refreshModels"')
    for (const tag of buttonTags) {
      expect(tag).toContain('type="button"')
    }
  })
})
