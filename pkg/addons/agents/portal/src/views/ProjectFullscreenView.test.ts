import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import fullscreenSource from './ProjectFullscreenView.vue?raw'

const fullscreenScript = fullscreenSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const fullscreenTemplate = fullscreenSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''
const compiledFullscreen = ts.transpileModule(
  fullscreenScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountFullscreenState(opts?: {
  cluster?: string
  name?: string
  project?: { name: string; displayName?: string; deleting?: boolean } | null
  loaded?: boolean
  hasSnapshot?: boolean
  projectsAvailable?: boolean
  error?: string | null
}) {
  const cluster = opts?.cluster ?? 'cluster-1'
  const projectRef = ref(opts?.project === undefined ? { name: opts?.name ?? 'bob-loblaw-app', displayName: 'Bob Loblaw: No Double Talk' } : opts.project)
  const store = reactive({
    projects: {
      data: projectRef.value ? [projectRef.value] : [],
      loaded: opts?.loaded ?? true,
      hasSnapshot: opts?.hasSnapshot ?? true,
      loading: false,
      error: opts?.error ?? null,
    },
    projectsAvailable: opts?.projectsAvailable ?? true,
    project: (name: string) => (projectRef.value?.name === name ? projectRef.value : undefined),
    refresh: vi.fn(async () => {}),
  })
  const props = reactive({
    store,
    api: { cluster, ctx: { basePath: '/o/w/addons/agents', onAssistantEvent: undefined } },
    name: opts?.name ?? 'bob-loblaw-app',
  })
  const emit = vi.fn()
  const offerPendingProjectHandoff = vi.fn()

  const state = new Function(
    'computed', 'ref', 'watch',
    'AppWindow', 'ExternalLink', 'MessageSquarePlus', 'RefreshCw', 'Share2',
    'AIConversationIdentity', 'ensureAgentUIStyles', 'InlineNotification', 'LoadingSkeleton', 'ResourceBackLink', 'StatusBadge',
    'projectStatusTag', 'offerPendingProjectHandoff', 'pathFor', 'useStoreRevision',
    'ProjectPreviewPane', 'ProjectShareDialog',
    'defineProps', 'defineEmits',
    `${compiledFullscreen}
    return { canShowPreview, previewStatus, openInNewTabURL, startConversation }`,
  )(
    computed, ref, watch,
    {}, {}, {}, {}, {},
    {}, () => {}, {}, {}, {}, {},
    () => ({ label: 'DEV', tone: 'warning' }), offerPendingProjectHandoff, () => 'projects', () => ref(0),
    {}, {},
    () => props, () => emit,
  )

  return { state, props, store, projectRef, emit, offerPendingProjectHandoff }
}

describe('ProjectFullscreenView header actions', () => {
  it('computes openInNewTabURL only when canShowPreview is true and previewURL is populated', () => {
    const { state, store, projectRef } = mountFullscreenState()
    expect(state.canShowPreview.value).toBe(true)
    expect(state.openInNewTabURL.value).toBe('')

    state.previewStatus.value = {
      previewURL: '  https://bob-loblaw-app-dev-96cfd76da181.apps.deathstar.kyrosos.com  ',
      loading: false,
      ready: true,
      latestSHA: '',
    }
    expect(state.openInNewTabURL.value).toBe('https://bob-loblaw-app-dev-96cfd76da181.apps.deathstar.kyrosos.com')

    projectRef.value = { name: 'bob-loblaw-app', deleting: true }
    expect(state.canShowPreview.value).toBe(false)
    expect(state.openInNewTabURL.value).toBe('')

    projectRef.value = null
    expect(state.canShowPreview.value).toBe(false)
    expect(state.openInNewTabURL.value).toBe('')

    projectRef.value = { name: 'bob-loblaw-app' }
    store.projectsAvailable = false
    expect(state.canShowPreview.value).toBe(false)
    expect(state.openInNewTabURL.value).toBe('')
  })

  it('starts a new project-bound Threads conversation only when preview is available', () => {
    const { state, emit, offerPendingProjectHandoff, projectRef } = mountFullscreenState({
      cluster: '2nzne3jebgi70wbb',
      name: 'bob-loblaw-app',
    })

    state.startConversation()
    expect(offerPendingProjectHandoff).toHaveBeenCalledTimes(1)
    expect(offerPendingProjectHandoff).toHaveBeenCalledWith('2nzne3jebgi70wbb', 'bob-loblaw-app')
    expect(emit).toHaveBeenCalledTimes(1)
    expect(emit).toHaveBeenCalledWith('navigate', { kind: 'threads' })

    offerPendingProjectHandoff.mockClear()
    emit.mockClear()
    projectRef.value = { name: 'bob-loblaw-app', deleting: true }
    state.startConversation()
    expect(offerPendingProjectHandoff).not.toHaveBeenCalled()
    expect(emit).not.toHaveBeenCalled()
  })

  it('renders new-tab link and Chat with Agents button in the header actions', () => {
    expect(fullscreenTemplate).toContain('aria-label="Chat with Agents"')
    expect(fullscreenTemplate).toContain('@click="startConversation"')
    expect(fullscreenTemplate).toContain(':href="openInNewTabURL"')
    expect(fullscreenTemplate).toContain('target="_blank"')
    expect(fullscreenTemplate).toContain('rel="noopener noreferrer"')
    expect(fullscreenTemplate).toContain('aria-label="Open in new tab"')
  })
})
