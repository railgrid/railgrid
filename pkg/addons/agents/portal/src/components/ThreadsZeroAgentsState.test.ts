import ts from 'typescript'
import { computed, reactive, ref } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import zeroSource from './ThreadsZeroAgentsState.vue?raw'
import { welcomeFirstName, welcomeGreeting } from '../../../../../../portal/src/agentkit/welcome'
import { aiModelSetupAction, hasChatModelProvider, modelsLoadError, noConfirmedChatModels } from '../workspaceBootstrap'

const zeroScript = zeroSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledZero = ts.transpileModule(
  zeroScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountZeroState({
  models = [] as Array<{ metadata: { name: string }; spec: { providerRef: { name: string }; model: string; default?: boolean }; status?: { conditions?: Array<{ type: string; status: string }> } }>,
  providers = [{ metadata: { name: 'openai' }, spec: { type: 'openai' } }],
  modelsHasSnapshot = true,
  modelsLoaded = true,
  modelsError = null as string | null,
  providersHasSnapshot = true,
  providersLoaded = true,
  providersError = null as string | null,
  submitting = false,
  userEmail = 'admin@example.com' as string | null,
  boundAddons = ['ai', 'agents', 'edges', 'code'] as string[],
} = {}) {
  const emitted: Array<{ event: string; args: unknown[] }> = []
  const props = reactive({
    store: {
      models: { data: models, hasSnapshot: modelsHasSnapshot, loaded: modelsLoaded, loading: false, error: modelsError },
      modelProviders: { data: providers, hasSnapshot: providersHasSnapshot, loaded: providersLoaded, loading: false, error: providersError },
      refresh: vi.fn(),
      refreshAll: vi.fn(),
    },
    api: {
      ctx: {
        addon: 'agents',
        basePath: '/org/ws/addons/agents',
        user: userEmail ? { id: 'u-1', email: userEmail } : null,
        hrefFor: (target: { addon?: string; path?: string; console?: string }) => {
          if (target.console === 'mcp') return '/org/ws/mcp'
          if (!target.addon) return null
          if (!boundAddons.includes(target.addon)) return `/org/ws/addons?addon=${encodeURIComponent(target.addon)}`
          return target.path ? `/org/ws/addons/${target.addon}/${target.path}` : `/org/ws/addons/${target.addon}`
        },
      },
    },
    compact: false,
    submitting,
    error: '',
  })
  const revision = ref(0)

  const state = new Function(
    'computed', 'ref',
    'ArrowRight',
    'addonTargetHref', 'AIComposer', 'AIConversationComposer', 'AINoModelsSetupCard', 'AIPrimaryAction', 'AIWelcomeCanvas',
    'welcomeFirstName', 'welcomeGreeting', 'InlineNotification', 'WorkspaceActionsNav',
    'useAgentsRuntime', 'useStoreRevision', 'aiModelSetupAction', 'hasChatModelProvider', 'modelsLoadError', 'noConfirmedChatModels',
    'defineProps', 'withDefaults', 'defineEmits', 'defineExpose', 'revRef',
    `${compiledZero}
    return { draft, composerRef, primaryCtaRef, hasChatProvider, setupAction, aiModelsHref, modelsError, noChatModels, isReady, setupMode, greeting, canSend, submit, focusComposer, retryModels }`,
  )(
    computed, ref,
    {},
    (_ctx: unknown, target: { addon: string; path: string }) => (boundAddons.includes(target.addon) ? `/org/ws/addons/${target.addon}/${target.path}` : `/org/ws/addons?addon=${target.addon}`), {}, {}, {}, {}, {},
    welcomeFirstName, welcomeGreeting, {}, {},
    () => null, () => revision, aiModelSetupAction, hasChatModelProvider, modelsLoadError, noConfirmedChatModels,
    () => props,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
    () => {},
    revision,
  )

  return { ...state, props, emitted, revision }
}

describe('ThreadsZeroAgentsState', () => {
  it('shows modelsError instead of noChatModels when model or provider loading fails and retries both slices', () => {
    const view = mountZeroState({
      modelsHasSnapshot: false,
      modelsLoaded: true,
      modelsError: 'Forbidden',
    })
    expect(view.modelsError.value).toBe('Forbidden')
    expect(view.noChatModels.value).toBe(false)
    expect(view.setupMode.value).toBe(true)

    const provFailed = mountZeroState({
      modelsHasSnapshot: true,
      modelsLoaded: true,
      providersHasSnapshot: false,
      providersLoaded: true,
      providersError: 'Upstream 500',
    })
    expect(provFailed.modelsError.value).toBe('Upstream 500')
    expect(provFailed.noChatModels.value).toBe(false)
    provFailed.retryModels()
    expect(provFailed.props.store.refreshAll).toHaveBeenCalledWith(['models', 'modelProviders'])
  })

  it('shows noChatModels when snapshot is confirmed empty and picks smart AI setup route', () => {
    const view = mountZeroState({ models: [], providers: [], modelsHasSnapshot: true, modelsLoaded: true })
    expect(view.modelsError.value).toBe('')
    expect(view.noChatModels.value).toBe(true)
    expect(view.setupMode.value).toBe(true)
    expect(view.hasChatProvider.value).toBe(false)
    expect(view.setupAction.value).toEqual({ path: 'create/provider', label: 'Connect a model provider' })
    expect(view.aiModelsHref.value).toBe('/org/ws/addons/ai/create/provider')

    const withProvider = mountZeroState({
      models: [],
      providers: [{ metadata: { name: 'openai' }, spec: { type: 'openai' } }],
      modelsHasSnapshot: true,
      modelsLoaded: true,
    })
    expect(withProvider.hasChatProvider.value).toBe(true)
    expect(withProvider.setupAction.value).toEqual({ path: 'create/model', label: 'Add a model' })
    expect(withProvider.aiModelsHref.value).toBe('/org/ws/addons/ai/create/model')

    const ctaFocus = vi.fn()
    view.primaryCtaRef.value = { focus: ctaFocus }
    view.focusComposer()
    expect(ctaFocus).toHaveBeenCalledTimes(1)
  })

  it('renders home-aligned shared welcome canvas, personalizes greeting, focuses composer, and emits trimmed prompt on submit', () => {
    const view = mountZeroState({
      models: [{
        metadata: { name: 'gpt-5' },
        spec: { providerRef: { name: 'openai' }, model: 'gpt-5', default: true },
        status: { conditions: [{ type: 'Ready', status: 'True' }] },
      }],
    })
    expect(view.noChatModels.value).toBe(false)
    expect(view.isReady.value).toBe(true)
    expect(view.setupMode.value).toBe(false)
    expect(view.greeting.value).toBe("Good to see you, Admin. What's next?")
    expect(view.canSend.value).toBe(false)

    const anonView = mountZeroState({
      models: [{
        metadata: { name: 'gpt-5' },
        spec: { providerRef: { name: 'openai' }, model: 'gpt-5', default: true },
        status: { conditions: [{ type: 'Ready', status: 'True' }] },
      }],
      userEmail: null,
    })
    expect(anonView.greeting.value).toBe("Good to see you. What's next?")

    const composerFocus = vi.fn()
    view.composerRef.value = { focus: composerFocus }
    view.focusComposer()
    expect(composerFocus).toHaveBeenCalledTimes(1)

    view.submit()
    expect(view.emitted).toEqual([])

    view.draft.value = '  Inspect connected clusters  '
    expect(view.canSend.value).toBe(true)
    view.submit()
    expect(view.emitted).toEqual([{ event: 'send', args: ['Inspect connected clusters'] }])

    view.props.submitting = true
    view.submit()
    expect(view.emitted).toHaveLength(1)

    expect(zeroSource).toContain('<AIWelcomeCanvas')
    expect(zeroSource).toContain(":heading-tag=\"compact ? 'h2' : 'h1'\"")
    expect(zeroSource).toContain('<AINoModelsSetupCard')
    expect(zeroSource).toContain('<AIConversationComposer')
    expect(zeroSource).toContain(':commands="[]"')
    expect(zeroSource).toContain('k-ai-composer--adaptive')
    expect(zeroSource).toContain('Your first message automatically creates a Workspace Assistant.')
    expect(zeroSource).toContain('agents-zero-status-link')
    expect(zeroSource).toContain('<WorkspaceActionsNav')
    expect(zeroSource).not.toContain('Start your first thread')
    expect(zeroSource).not.toContain('Workspace Assistant (auto)')
  })
})
