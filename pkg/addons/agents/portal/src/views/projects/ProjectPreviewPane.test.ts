import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import previewSource from './ProjectPreviewPane.vue?raw'

const previewScript = previewSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const previewTemplate = previewSource.match(/<template>([\s\S]*?)<\/template>/)?.[1] ?? ''
const compiledPreview = ts.transpileModule(
  previewScript.replace(/^import .*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

describe('ProjectPreviewPane polling and setup diagnostics', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('auto-polls while starting, stops once ready or unmounted, and exposes setup blocker lines', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: {} },
      projectName: 'meow-mail',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'meow-mail',
      displayName: 'Meow Mail',
      createdAt: '',
      setup: {
        state: 'waiting',
        line: 'component addon sync returned 503: the add-on runs without a runtime cluster',
        condition: 'DevelopmentSynced',
      },
    }))

    let authAttempt = 0
    const authorizeDevelopmentPreview = vi.fn(async () => {
      authAttempt += 1
      if (authAttempt < 3) {
        return { ready: false, message: 'Preview is getting ready.' }
      }
      return { ready: true, previewURL: 'https://meow-mail-dev.apps.dev.kyrosos.com' }
    })

    let unmountCb: (() => void) | undefined
    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'ExternalLink', 'Loader2', 'Monitor', 'RefreshCw', 'Smartphone',
      'InlineNotification', 'authorizeDevelopmentPreview', 'getProjectView',
      'defineProps', 'defineEmits',
      `${compiledPreview}
      return { previewURL, readinessMessage, setupBlocker, error, loading }`,
    )(
      computed, (cb: () => void) => { unmountCb = cb }, ref, watch,
      {}, {}, {}, {}, {},
      {}, authorizeDevelopmentPreview, getProjectView,
      () => props, () => vi.fn(),
    )

    await vi.advanceTimersByTimeAsync(0)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)
    expect(state.previewURL.value).toBe('')
    expect(state.setupBlocker.value).toContain('runs without a runtime cluster')

    // First retry fires after 2000ms.
    await vi.advanceTimersByTimeAsync(2_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(2)
    expect(state.previewURL.value).toBe('')

    // Second retry uses exponential backoff (4000ms) and transitions to ready.
    await vi.advanceTimersByTimeAsync(4_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(3)
    expect(state.previewURL.value).toBe('https://meow-mail-dev.apps.dev.kyrosos.com')

    // No further polling once ready.
    await vi.advanceTimersByTimeAsync(20_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(3)

    unmountCb?.()
    expect(previewTemplate).toContain('Development sandbox needs attention')
    expect(previewTemplate).toContain('setupBlocker')
  })
})
