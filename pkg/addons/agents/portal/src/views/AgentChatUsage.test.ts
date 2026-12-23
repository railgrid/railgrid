import ts from 'typescript'
import { computed, nextTick, ref, shallowRef, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { mayReportProviderUsage, type AIProviderUsage } from '@portal/agentkit/providerUsage'
import chatSource from './AgentChat.vue?raw'

const slice = chatSource.match(
  /const activeProviderName = computed\([\s\S]*?(?=\nonMounted\()/,
)?.[0] ?? ''

const compiled = ts.transpileModule(slice, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

const switchboardUsage = (remaining: number): AIProviderUsage => ({
  supported: true,
  source: 'switchboard',
  windows: [{ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 604800, limit: 1000, remaining }],
})

function setupUsage(options: {
  harnessBacked?: boolean
  harnessProviderRef?: string
  selectedModelID?: string
  agentModelNames?: string[]
  models?: Array<{ metadata: { name: string }; spec: { providerRef?: { name?: string } } }>
  providers?: Array<{ metadata: { name: string }; spec: { type: string } }>
  providerListError?: string | null
  providerUsageImpl?: (provider: string) => Promise<AIProviderUsage | null>
  sessionID?: string
  composerHasActiveRun?: boolean
} = {}) {
  const providerUsageApi = vi.fn(options.providerUsageImpl ?? (async () => switchboardUsage(500)))
  const props = {
    name: 'cloud-assistant',
    api: { providerUsage: providerUsageApi },
  }
  const harnessBacked = ref(options.harnessBacked ?? false)
  const agent = ref(options.harnessBacked
    ? { spec: { runtime: { harness: { providerRef: options.harnessProviderRef ? { name: options.harnessProviderRef } : undefined } } } }
    : { spec: { runtime: {} } })
  const sessionID = ref(options.sessionID ?? 'sess-1')
  const composerHasActiveRun = ref(options.composerHasActiveRun ?? false)
  const selectedModelID = ref(options.selectedModelID ?? 'gemini-cloud')
  const agentModelNames = ref(options.agentModelNames ?? ['gemini-cloud', 'claude-direct', 'or-sonnet'])
  const modelSlice = ref({
    data: options.models ?? [
      { metadata: { name: 'gemini-cloud' }, spec: { providerRef: { name: 'railgrid-cloud' } } },
      { metadata: { name: 'claude-direct' }, spec: { providerRef: { name: 'anthropic' } } },
      { metadata: { name: 'or-sonnet' }, spec: { providerRef: { name: 'openrouter' } } },
    ],
  })
  const modelProviderSlice = ref({
    data: options.providers ?? [
      { metadata: { name: 'railgrid-cloud' }, spec: { type: 'openai-compatible' } },
      { metadata: { name: 'anthropic' }, spec: { type: 'anthropic' } },
      { metadata: { name: 'openrouter' }, spec: { type: 'openai-compatible' } },
    ],
    error: options.providerListError ?? null,
  })

  const state = new Function(
    'computed', 'ref', 'shallowRef', 'watch', 'props', 'harnessBacked', 'agent', 'sessionID', 'composerHasActiveRun',
    'selectedModelID', 'agentModelNames', 'modelSlice', 'modelProviderSlice', 'mayReportProviderUsage',
    `${compiled}
    return { activeProviderName, usageProviderNames, providerUsageEntries, providerUsageRefreshing, providerUsage, loadProviderUsage, refreshUsageForInspection }`,
  )(
    computed, ref, shallowRef, watch, props, harnessBacked, agent, sessionID, composerHasActiveRun,
    selectedModelID, agentModelNames, modelSlice, modelProviderSlice, mayReportProviderUsage,
  )

  return { providerUsageApi, harnessBacked, agent, sessionID, composerHasActiveRun, selectedModelID, modelSlice, modelProviderSlice, ...state }
}

async function flush() {
  await Promise.resolve()
  await nextTick()
  await Promise.resolve()
  await nextTick()
}

describe('AgentChat provider usage loading', () => {
  it('wires AgentChat template props and refresh event to AIAgentModelMenu and ProviderUsageHint', () => {
    expect(chatSource).toContain(':provider-usage="providerUsageEntries"')
    expect(chatSource).toContain(':active-provider="activeProviderName"')
    expect(chatSource).toContain(':usage-refreshing="providerUsageRefreshing"')
    expect(chatSource).toContain('@refresh-usage="loadProviderUsage()"')
    expect(chatSource).toContain('<ProviderUsageHint v-if="providerUsage"')
  })

  it('asks only unique openai-compatible providers with the active provider first and skips anthropic', async () => {
    const ctx = setupUsage()
    await flush()

    expect(ctx.usageProviderNames.value).toEqual(['railgrid-cloud', 'openrouter'])
    expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud'], ['openrouter']])
    expect(ctx.providerUsageEntries.value.map((e: { provider: string }) => e.provider)).toEqual(['railgrid-cloud', 'openrouter'])
    expect(ctx.providerUsage.value?.provider).toBe('railgrid-cloud')
    expect(ctx.providerUsageRefreshing.value).toBe(false)
  })

  it('still asks the active provider when modelProviderSlice has an error', async () => {
    const ctx = setupUsage({
      providers: [],
      providerListError: 'list failed',
    })
    await flush()

    expect(ctx.usageProviderNames.value).toEqual(['railgrid-cloud'])
    expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud']])
    expect(ctx.providerUsageEntries.value.length).toBe(1)
  })

  it('preserves previous entry on background refresh failure and drops it on manual refresh failure', async () => {
    let failRailgrid = false
    const ctx = setupUsage({
      providerUsageImpl: async provider => {
        if (provider === 'railgrid-cloud' && failRailgrid) throw new Error('temporary failure')
        return switchboardUsage(provider === 'railgrid-cloud' ? 170 : 1000)
      },
    })
    await flush()
    expect(ctx.providerUsageEntries.value.map((e: { provider: string }) => e.provider)).toEqual(['railgrid-cloud', 'openrouter'])

    failRailgrid = true
    await ctx.loadProviderUsage({ background: true })
    expect(ctx.providerUsageEntries.value.map((e: { provider: string }) => e.provider)).toEqual(['railgrid-cloud', 'openrouter'])
    expect(ctx.providerUsageRefreshing.value).toBe(false)

    await ctx.loadProviderUsage()
    expect(ctx.providerUsageEntries.value.map((e: { provider: string }) => e.provider)).toEqual(['openrouter'])
    expect(ctx.providerUsageRefreshing.value).toBe(false)
  })

  it('clears providerUsageRefreshing when a background refresh supersedes an in-flight manual refresh', async () => {
    let resolveFirst!: (value: AIProviderUsage | null) => void
    const ctx = setupUsage({
      agentModelNames: ['gemini-cloud'],
      providerUsageImpl: () => new Promise(resolve => { resolveFirst = resolve }),
    })
    expect(ctx.providerUsageRefreshing.value).toBe(true)

    const bg = ctx.loadProviderUsage({ background: true })
    resolveFirst(switchboardUsage(300))
    await bg
    await flush()
    expect(ctx.providerUsageRefreshing.value).toBe(false)
  })

  it('reloads in the background when a run finishes in the same session, and not on session switches', async () => {
    const ctx = setupUsage({ sessionID: 'sess-1', composerHasActiveRun: true })
    await flush()
    ctx.providerUsageApi.mockClear()

    // Finishing a run in the same session triggers a quiet background refresh.
    ctx.composerHasActiveRun.value = false
    await flush()
    expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud'], ['openrouter']])

    // Switching sessions while transitioning active -> inactive does not double-fetch.
    ctx.composerHasActiveRun.value = true
    await flush()
    ctx.providerUsageApi.mockClear()

    ctx.sessionID.value = 'sess-2'
    ctx.composerHasActiveRun.value = false
    await flush()
    // Exactly one refresh per provider (from the sessionID watcher), not two.
    expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud'], ['openrouter']])
  })

  it('uses runtime.harness.providerRef.name for harness-backed agents', async () => {
    const ctx = setupUsage({
      harnessBacked: true,
      harnessProviderRef: 'railgrid-cloud',
      agentModelNames: [],
    })
    await flush()

    expect(ctx.activeProviderName.value).toBe('railgrid-cloud')
    expect(ctx.usageProviderNames.value).toEqual(['railgrid-cloud'])
    expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud']])
  })

  it('wires inspect-usage and throttles quiet mid-turn refreshUsageForInspection', async () => {
    expect(chatSource).toContain('@inspect-usage="refreshUsageForInspection"')
    const nowSpy = vi.spyOn(Date, 'now').mockReturnValue(100_000)
    try {
      const ctx = setupUsage({ sessionID: 'sess-1', composerHasActiveRun: false })
      await flush()
      ctx.providerUsageApi.mockClear()

      // Still a no-op when idle even after 15s has elapsed.
      nowSpy.mockReturnValue(115_000)
      ctx.refreshUsageForInspection()
      await flush()
      expect(ctx.providerUsageApi).not.toHaveBeenCalled()

      // Starting a run immediately after a load (t = 100_000) stays throttled.
      nowSpy.mockReturnValue(100_000)
      await ctx.loadProviderUsage()
      await flush()
      ctx.providerUsageApi.mockClear()
      ctx.composerHasActiveRun.value = true
      ctx.refreshUsageForInspection()
      await flush()
      expect(ctx.providerUsageApi).not.toHaveBeenCalled()

      // Active run after 15s triggers a quiet background refresh.
      nowSpy.mockReturnValue(115_000)
      ctx.refreshUsageForInspection()
      await flush()
      expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud'], ['openrouter']])
      expect(ctx.providerUsageRefreshing.value).toBe(false)

      // Throttled within 15s of the refresh.
      ctx.providerUsageApi.mockClear()
      nowSpy.mockReturnValue(125_000)
      ctx.refreshUsageForInspection()
      await flush()
      expect(ctx.providerUsageApi).not.toHaveBeenCalled()

      // Allowed again after 15s.
      nowSpy.mockReturnValue(130_000)
      ctx.refreshUsageForInspection()
      await flush()
      expect(ctx.providerUsageApi.mock.calls).toEqual([['railgrid-cloud'], ['openrouter']])

      // Does not supersede an in-flight manual refresh even after 15s.
      const resolvers: Array<(value: AIProviderUsage | null) => void> = []
      ctx.providerUsageApi.mockReset()
      ctx.providerUsageApi.mockImplementation(() => new Promise(resolve => { resolvers.push(resolve) }))
      const manualPromise = ctx.loadProviderUsage()
      expect(ctx.providerUsageRefreshing.value).toBe(true)
      nowSpy.mockReturnValue(150_000)
      ctx.refreshUsageForInspection()
      expect(ctx.providerUsageApi).toHaveBeenCalledTimes(2)
      for (const resolve of resolvers) resolve(switchboardUsage(250))
      await manualPromise
      await flush()
      expect(ctx.providerUsageRefreshing.value).toBe(false)
    } finally {
      nowSpy.mockRestore()
    }
  })
})
