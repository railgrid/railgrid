import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import pickerSource from './components/ModelPickerList.vue?raw'
import modelEditorSource from './views/ModelEditor.vue?raw'
import providerDetailSource from './views/ProviderDetail.vue?raw'
import providerEditorSource from './views/ProviderEditor.vue?raw'
import { presetFor, harnessNativeLoginCommand, PROVIDER_PRESETS, providerPreset } from './conn-defs'
import { endpointInputError, isValidEndpoint } from './endpoint'
import { failedProbe, presentModelProbeResult } from './model-probe-result'
import { mayReportUsage, presentProviderUsage } from './provider-usage'
import {
  brandForPreset,
  defaultEndpointForPreset,
  filterModelCatalog,
  planModelCreations,
  recommendedModelsFor,
} from './model-picker'
import { emptyDraft, settingsOf } from './model-settings'
import { modelName, uniqueName } from './reasoning'
import { isHarness } from './types'

function compileScript(source: string): string {
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  return ts.transpileModule(
    script.replace(/^import .*$/gm, ''),
    { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
  ).outputText
}

const compiledPicker = compileScript(pickerSource)
const compiledModelEditor = compileScript(modelEditorSource)
const compiledProviderDetail = compileScript(providerDetailSource)
const compiledProviderEditor = compileScript(providerEditorSource)

describe('ModelPickerList', () => {
  it('avoids nested checkbox inputs inside option buttons and handles Enter in search cleanly', () => {
    const template = pickerSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''
    expect(template).toContain('@keydown.enter.prevent="onSearchEnter"')
    expect(template).toContain('role="group" :aria-label="group.label"')
    expect(template).toContain('ai-picker__check')
    expect(template).not.toContain('<input type="checkbox"')

    const modelValue = ref<string[]>([])
    const emit = vi.fn((event: string, payload?: unknown) => {
      if (event === 'update:modelValue') modelValue.value = payload as string[]
    })

    const picker = new Function(
      'computed',
      'ref',
      'withDefaults',
      'defineProps',
      'defineEmits',
      'filterModelCatalog',
      'recommendedModelsFor',
      `${compiledPicker}
      return { query, onSearchEnter, toggle }`,
    )(
      computed,
      ref,
      (p: any) => p,
      () => ({
        get models() { return ['gpt-5', 'gpt-4.1'] },
        get modelValue() { return modelValue.value },
        providerType: 'openai',
        addedIds: [],
        disabled: false,
        refreshing: false,
        showRefresh: false,
        emptyText: 'None',
      }),
      () => emit,
      filterModelCatalog,
      recommendedModelsFor,
    )

    picker.query.value = 'ft:gpt-5:acme'
    picker.onSearchEnter()
    expect(modelValue.value).toEqual(['ft:gpt-5:acme'])
    expect(picker.query.value).toBe('')
  })
})

describe('ModelEditor & ProviderEditor reliability', () => {
  it('ModelEditor removes succeeded models on partial batch failure so retry does not duplicate', async () => {
    let failSecond = true
    const createModel = vi.fn(async (name: string) => {
      if (name === 'gpt-4.1' && failSecond) {
        failSecond = false
        throw new Error('rate limit')
      }
      return { name }
    })
    const unsetDefault = vi.fn(async () => undefined)
    const emit = vi.fn()
    const toast = vi.fn()

    const api = {
      listProviders: vi.fn(),
      listModels: vi.fn(),
      createModel,
      unsetDefault,
      testProvider: vi.fn(),
    }

    const editor = new Function(
      'computed',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'trackEvent',
      'presetFor',
      'failedProbe',
      'presentModelProbeResult',
      'brandForPreset',
      'planModelCreations',
      'emptyDraft',
      'settingsOf',
      'modelName',
      'uniqueName',
      'isHarness',
      'useRead',
      'confirmDialog',
      'toast',
      `${compiledModelEditor}
      return { selected, selectedModels, saveError, busy, save, follow }`,
    )(
      computed,
      ref,
      watch,
      () => ({ provider: 'openai', model: '' }),
      () => emit,
      api,
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      () => {},
      presetFor,
      failedProbe,
      presentModelProbeResult,
      brandForPreset,
      planModelCreations,
      emptyDraft,
      settingsOf,
      modelName,
      uniqueName,
      isHarness,
      (fn: () => unknown) => {
        if (String(fn).includes('listProviders')) {
          return {
            value: ref([{ name: 'openai', type: 'openai', ready: true, models: ['gpt-5', 'gpt-4.1'] }]),
            loaded: ref(true),
          }
        }
        return {
          value: ref([{ name: 'existing-default', markedDefault: true }]),
          loaded: ref(true),
        }
      },
      vi.fn(async () => true),
      toast,
    )

    editor.selectedModels.value = ['gpt-5', 'gpt-4.1']
    await nextTick()

    await editor.save()
    expect(createModel).toHaveBeenCalledTimes(2)
    expect(editor.selectedModels.value).toEqual(['gpt-4.1'])
    expect(editor.saveError.value).toContain('Added 1 model before this error')
    expect(emit).not.toHaveBeenCalled()

    await editor.save()
    expect(createModel).toHaveBeenCalledTimes(3)
    expect(createModel.mock.calls.map(c => c[0])).toEqual(['gpt-5', 'gpt-4.1', 'gpt-4.1'])
    expect(emit).toHaveBeenCalledWith('saved', ['gpt-5', 'gpt-4.1'])

    editor.busy.value = true
    const preventDefault = vi.fn()
    editor.follow({ button: 0, preventDefault }, 'create/provider')
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(emit).toHaveBeenCalledTimes(1)
  })

  it('ModelEditor completes saved flow even when unsetDefault fails', async () => {
    const createModel = vi.fn(async (name: string) => ({ name }))
    const unsetDefault = vi.fn(async () => { throw new Error('forbidden') })
    const emit = vi.fn()
    const toast = vi.fn()

    const editor = new Function(
      'computed',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'trackEvent',
      'presetFor',
      'failedProbe',
      'presentModelProbeResult',
      'brandForPreset',
      'planModelCreations',
      'emptyDraft',
      'settingsOf',
      'modelName',
      'uniqueName',
      'isHarness',
      'useRead',
      'confirmDialog',
      'toast',
      `${compiledModelEditor}
      return { selectedModels, makeDefault, defaultModelID, save }`,
    )(
      computed,
      ref,
      watch,
      () => ({ provider: 'openai', model: '' }),
      () => emit,
      { listProviders: vi.fn(), listModels: vi.fn(), createModel, unsetDefault, testProvider: vi.fn() },
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      () => {},
      presetFor,
      failedProbe,
      presentModelProbeResult,
      brandForPreset,
      planModelCreations,
      emptyDraft,
      settingsOf,
      modelName,
      uniqueName,
      isHarness,
      (fn: () => unknown) => {
        if (String(fn).includes('listProviders')) {
          return { value: ref([{ name: 'openai', type: 'openai', ready: true, models: ['gpt-5'] }]), loaded: ref(true) }
        }
        return { value: ref([{ name: 'old-default', markedDefault: true }]), loaded: ref(true) }
      },
      vi.fn(async () => true),
      toast,
    )

    editor.selectedModels.value = ['gpt-5']
    await nextTick()
    editor.makeDefault.value = true
    editor.defaultModelID.value = 'gpt-5'
    await editor.save()

    expect(emit).toHaveBeenCalledWith('saved', ['gpt-5'])
    expect(toast).toHaveBeenCalledWith('info', expect.stringContaining('could not clear the previous workspace default'))
  })

  it('ProviderEditor avoids duplicating provider or models on retry and clears summaryName when emptied', async () => {
    const createProvider = vi.fn(async () => ({ name: 'openai' }))
    let failSecondModel = true
    const createModel = vi.fn(async (name: string) => {
      if (name === 'gpt-4.1' && failSecondModel) {
        failSecondModel = false
        throw new Error('timeout')
      }
      return { name }
    })
    const testProvider = vi.fn(async () => ({ ok: true, models: ['gpt-5', 'gpt-4.1'] }))
    const emit = vi.fn()

    const pe = new Function(
      'computed',
      'onBeforeUnmount',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'trackEvent',
      'failureReason',
      'harnessNativeLoginCommand',
      'PROVIDER_PRESETS',
      'providerPreset',
      'endpointInputError',
      'isValidEndpoint',
      'failedProbe',
      'presentModelProbeResult',
      'brandForPreset',
      'defaultEndpointForPreset',
      'planModelCreations',
      'recommendedModelsFor',
      'emptyDraft',
      'settingsOf',
      'uniqueName',
      'useRead',
      'confirmDialog',
      'toast',
      `${compiledProviderEditor}
      return { credential, name, nameTouched, summaryName, selectedModels, discover, save, locked }`,
    )(
      computed,
      onBeforeUnmount,
      ref,
      watch,
      () => ({ family: 'chat' }),
      () => emit,
      {
        listProviders: vi.fn(),
        listModels: vi.fn(),
        createProvider,
        createModel,
        unsetDefault: vi.fn(async () => undefined),
        testProvider,
      },
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      () => {},
      () => 'error',
      harnessNativeLoginCommand,
      PROVIDER_PRESETS,
      providerPreset,
      endpointInputError,
      isValidEndpoint,
      failedProbe,
      presentModelProbeResult,
      brandForPreset,
      defaultEndpointForPreset,
      planModelCreations,
      recommendedModelsFor,
      emptyDraft,
      settingsOf,
      uniqueName,
      () => ({ value: ref([]), loaded: ref(true) }),
      vi.fn(async () => true),
      vi.fn(),
    )

    pe.nameTouched.value = true
    pe.name.value = ''
    expect(pe.summaryName.value).toBe('Not set')

    pe.name.value = 'openai'
    pe.credential.value = 'sk-test-123'
    await pe.discover()
    pe.selectedModels.value = ['gpt-5', 'gpt-4.1']

    await pe.save()
    expect(createProvider).toHaveBeenCalledTimes(1)
    expect(pe.selectedModels.value).toEqual(['gpt-4.1'])

    await pe.save()
    expect(createProvider).toHaveBeenCalledTimes(1)
    expect(createModel.mock.calls.map(c => c[0])).toEqual(['gpt-5', 'gpt-4.1', 'gpt-4.1'])
    expect(emit).toHaveBeenCalledWith('saved', 'openai', ['gpt-5', 'gpt-4.1'])
  })

  it('ModelEditor and ProviderEditor set default on only one model across partial batch retries', async () => {
    let failModelEditorSecond = true
    const createModelME = vi.fn(async (name: string, _provider: string, _id: string, settings: { default?: boolean }) => {
      if (name === 'gpt-4.1' && failModelEditorSecond) {
        failModelEditorSecond = false
        throw new Error('transient error')
      }
      return { name, default: !!settings.default }
    })
    const emitME = vi.fn()
    const editor = new Function(
      'computed',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'trackEvent',
      'presetFor',
      'failedProbe',
      'presentModelProbeResult',
      'brandForPreset',
      'planModelCreations',
      'emptyDraft',
      'settingsOf',
      'modelName',
      'uniqueName',
      'isHarness',
      'useRead',
      'confirmDialog',
      'toast',
      `${compiledModelEditor}
      return { selectedModels, makeDefault, defaultModelID, save }`,
    )(
      computed,
      ref,
      watch,
      () => ({ provider: 'openai', model: '' }),
      () => emitME,
      { listProviders: vi.fn(), listModels: vi.fn(), createModel: createModelME, unsetDefault: vi.fn(), testProvider: vi.fn() },
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      () => {},
      presetFor,
      failedProbe,
      presentModelProbeResult,
      brandForPreset,
      planModelCreations,
      emptyDraft,
      settingsOf,
      modelName,
      uniqueName,
      isHarness,
      (fn: () => unknown) => {
        if (String(fn).includes('listProviders')) {
          return { value: ref([{ name: 'openai', type: 'openai', ready: true, models: ['gpt-5', 'gpt-4.1'] }]), loaded: ref(true) }
        }
        return { value: ref([]), loaded: ref(true) }
      },
      vi.fn(async () => true),
      vi.fn(),
    )

    editor.selectedModels.value = ['gpt-5', 'gpt-4.1']
    await nextTick()
    expect(editor.makeDefault.value).toBe(true)
    expect(editor.defaultModelID.value).toBe('gpt-5')

    await editor.save()
    expect(editor.makeDefault.value).toBe(false)
    expect(editor.selectedModels.value).toEqual(['gpt-4.1'])
    await nextTick()

    await editor.save()
    expect(createModelME.mock.calls.map(c => [c[0], !!c[3]?.default])).toEqual([
      ['gpt-5', true],
      ['gpt-4.1', false],
      ['gpt-4.1', false],
    ])
    expect(emitME).toHaveBeenCalledWith('saved', ['gpt-5', 'gpt-4.1'])

    let failProviderEditorSecond = true
    const createModelPE = vi.fn(async (name: string, _provider: string, _id: string, settings: { default?: boolean }) => {
      if (name === 'gpt-4.1' && failProviderEditorSecond) {
        failProviderEditorSecond = false
        throw new Error('transient error')
      }
      return { name, default: !!settings.default }
    })
    const emitPE = vi.fn()
    const pe = new Function(
      'computed',
      'onBeforeUnmount',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'trackEvent',
      'failureReason',
      'harnessNativeLoginCommand',
      'PROVIDER_PRESETS',
      'providerPreset',
      'endpointInputError',
      'isValidEndpoint',
      'failedProbe',
      'presentModelProbeResult',
      'brandForPreset',
      'defaultEndpointForPreset',
      'planModelCreations',
      'recommendedModelsFor',
      'emptyDraft',
      'settingsOf',
      'uniqueName',
      'useRead',
      'confirmDialog',
      'toast',
      `${compiledProviderEditor}
      return { credential, name, selectedModels, makeDefault, defaultModelID, discover, save }`,
    )(
      computed,
      onBeforeUnmount,
      ref,
      watch,
      () => ({ family: 'chat' }),
      () => emitPE,
      {
        listProviders: vi.fn(),
        listModels: vi.fn(),
        createProvider: vi.fn(async () => ({ name: 'openai' })),
        createModel: createModelPE,
        unsetDefault: vi.fn(async () => undefined),
        testProvider: vi.fn(async () => ({ ok: true, models: ['gpt-5', 'gpt-4.1'] })),
      },
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      () => {},
      () => 'error',
      harnessNativeLoginCommand,
      PROVIDER_PRESETS,
      providerPreset,
      endpointInputError,
      isValidEndpoint,
      failedProbe,
      presentModelProbeResult,
      brandForPreset,
      defaultEndpointForPreset,
      planModelCreations,
      recommendedModelsFor,
      emptyDraft,
      settingsOf,
      uniqueName,
      () => ({ value: ref([]), loaded: ref(true) }),
      vi.fn(async () => true),
      vi.fn(),
    )

    pe.name.value = 'openai'
    pe.credential.value = 'sk-test-123'
    await pe.discover()
    pe.selectedModels.value = ['gpt-5', 'gpt-4.1']
    await nextTick()
    expect(pe.makeDefault.value).toBe(true)
    expect(pe.defaultModelID.value).toBe('gpt-5')

    await pe.save()
    expect(pe.makeDefault.value).toBe(false)
    expect(pe.selectedModels.value).toEqual(['gpt-4.1'])
    await nextTick()

    await pe.save()
    expect(createModelPE.mock.calls.map(c => [c[0], !!c[3]?.default])).toEqual([
      ['gpt-5', true],
      ['gpt-4.1', false],
      ['gpt-4.1', false],
    ])
    expect(emitPE).toHaveBeenCalledWith('saved', 'openai', ['gpt-5', 'gpt-4.1'])
  })

  it('ProviderEditor enforces host-only auth for claude-code, codex, and antigravity', async () => {
    const createProvider = vi.fn(async () => ({ name: 'harness-id' }))
    const testProvider = vi.fn(async () => ({ ok: true, models: [] }))
    const pe = new Function(
      'computed',
      'onBeforeUnmount',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'trackEvent',
      'failureReason',
      'harnessNativeLoginCommand',
      'PROVIDER_PRESETS',
      'providerPreset',
      'endpointInputError',
      'isValidEndpoint',
      'failedProbe',
      'presentModelProbeResult',
      'brandForPreset',
      'defaultEndpointForPreset',
      'planModelCreations',
      'recommendedModelsFor',
      'emptyDraft',
      'settingsOf',
      'uniqueName',
      'useRead',
      'confirmDialog',
      'toast',
      `${compiledProviderEditor}
      return { preset, isHostAuth, draft, valid }`,
    )(
      computed,
      onBeforeUnmount,
      ref,
      watch,
      () => ({ family: 'harness' }),
      () => vi.fn(),
      {
        listProviders: vi.fn(),
        listModels: vi.fn(),
        createProvider,
        createModel: vi.fn(),
        unsetDefault: vi.fn(),
        testProvider,
      },
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      () => {},
      () => 'error',
      harnessNativeLoginCommand,
      PROVIDER_PRESETS,
      providerPreset,
      endpointInputError,
      isValidEndpoint,
      failedProbe,
      presentModelProbeResult,
      brandForPreset,
      defaultEndpointForPreset,
      planModelCreations,
      recommendedModelsFor,
      emptyDraft,
      settingsOf,
      uniqueName,
      () => ({ value: ref([]), loaded: ref(true) }),
      vi.fn(async () => true),
      vi.fn(),
    )

    for (const id of ['claude-code', 'codex', 'antigravity']) {
      pe.preset.value = id
      await nextTick()
      expect(pe.isHostAuth.value).toBe(true)
      expect(pe.draft.value).toEqual({
        type: id,
        authMode: 'host',
        baseURL: undefined,
        credential: undefined,
      })
      expect(pe.valid()).toBe(true)
    }
  })

  it('ProviderDetail migrates legacy secret-backed harness providers to host auth and leaves host providers unchanged', async () => {
    const providerObj = ref({
      name: 'agy',
      uid: 'uid-agy',
      type: 'antigravity',
      authMode: 'secret',
      secretName: 'agy-key',
      secretKey: 'apiKey',
      endpoint: '',
      models: [],
      ready: false,
    })
    const updateProvider = vi.fn(async () => undefined)
    const testProvider = vi.fn(async () => ({ ok: true, models: [] }))
    const providerUsage = vi.fn(async () => null)
    const pd = new Function(
      'computed',
      'ref',
      'watch',
      'defineProps',
      'defineEmits',
      'api',
      'errorMessage',
      'harnessNativeLoginCommand',
      'presetFor',
      'endpointInputError',
      'isValidEndpoint',
      'failedProbe',
      'presentModelProbeResult',
      'addonHref',
      'isHarness',
      'PROVIDER_TYPE_LABELS',
      'useRead',
      'confirmDialog',
      'toast',
      'isKubeNotFound',
      'shallowRef',
      'useReactiveTimestampNow',
      'presentProviderUsage',
      'mayReportUsage',
      `${compiledProviderDetail}
      return { changed, saveError, save }`,
    )(
      computed,
      ref,
      watch,
      () => ({ name: 'agy' }),
      () => vi.fn(),
      {
        getProvider: vi.fn(),
        listModels: vi.fn(),
        updateProvider,
        testProvider,
        providerUsage,
        deleteProvider: vi.fn(),
      },
      (e: unknown) => (e instanceof Error ? e.message : String(e)),
      harnessNativeLoginCommand,
      presetFor,
      endpointInputError,
      isValidEndpoint,
      failedProbe,
      presentModelProbeResult,
      () => '/ai',
      isHarness,
      {},
      (fn: unknown) => (fn === undefined ? undefined : { value: providerObj, error: ref(''), loading: ref(false), reload: vi.fn(async () => undefined) }),
      vi.fn(async () => true),
      vi.fn(),
      () => false,
      shallowRef,
      () => ref(0),
      presentProviderUsage,
      mayReportUsage,
    )

    await nextTick()
    expect(pd.changed.value).toBe(true)
    await pd.save()

    expect(pd.saveError.value).toBe('')
    expect(testProvider).toHaveBeenCalledWith('agy', { type: 'antigravity', authMode: 'host' })
    expect(updateProvider).toHaveBeenCalledWith(providerObj.value, { authMode: 'host' })
    // A harness identity has no allowance to ask about.
    expect(providerUsage).not.toHaveBeenCalled()

    providerObj.value = { ...providerObj.value, authMode: 'host', secretName: '', secretKey: '', ready: true }
    await nextTick()
    expect(pd.changed.value).toBe(false)
  })
})
