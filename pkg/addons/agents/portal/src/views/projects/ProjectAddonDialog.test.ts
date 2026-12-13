import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { addonPreviewStatus, shouldPollDevelopmentAddon } from './addonPreview'
import addonCardSource from './ProjectAddonCard.vue?raw'
import addonDialogSource from './ProjectAddonDialog.vue?raw'
import projectsListSource from '../ProjectsList.vue?raw'

const dialogScript = addonDialogSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const dialogTemplate = addonDialogSource.match(/<template>([\s\S]*?)<\/template>/)?.[1] ?? ''
const compiledDialog = ts.transpileModule(
  dialogScript.replace(/^import .*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountDialogState(deps: {
  props: Record<string, unknown>
  getProjectView: ReturnType<typeof vi.fn>
  emit?: ReturnType<typeof vi.fn>
}) {
  let unmountCb: (() => void) | undefined
  const emit = deps.emit ?? vi.fn()
  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'ref', 'watch',
    'Blocks', 'X',
    'InlineNotification', 'LoadingSkeleton', 'StatusBadge',
    'getProjectView', 'requestDevelopmentAddon', 'addonPreviewStatus', 'shouldPollDevelopmentAddon',
    'ProjectAddonCard',
    'defineProps', 'defineEmits',
    `${compiledDialog}
    return { loading, error, addon, resolvedTemplate, title, status, refresh }`,
  )(
    computed, nextTick, (cb: () => void) => { unmountCb = cb }, ref, watch,
    {}, {},
    {}, {}, {},
    deps.getProjectView, vi.fn(), addonPreviewStatus, shouldPollDevelopmentAddon,
    {},
    () => deps.props, () => emit,
  )
  return { state, emit, unmount: () => unmountCb?.() }
}

describe('ProjectAddonDialog and ProjectsList modal handoff', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('emits updated while polling WaitingForPublication until Bound', async () => {
    vi.useFakeTimers()
    const props = reactive({
      open: true,
      api: { cluster: 'root:org:ws', ctx: {} },
      projectName: 'renewal-radar',
      projectDisplayName: 'Renewal Radar',
      templateName: 'addon-backend',
      initialAddon: null,
    })

    let attempt = 0
    const getProjectView = vi.fn(async () => {
      attempt += 1
      return {
        name: 'renewal-radar',
        displayName: 'Renewal Radar',
        template: 'addon-backend',
        developmentAddon: attempt < 2
          ? {
              request: 'renewal-radar-dev',
              displayName: 'Renewal Radar (dev)',
              addon: 'addon-123',
              phase: 'Ready',
              binding: 'WaitingForPublication',
            }
          : {
              request: 'renewal-radar-dev',
              displayName: 'Renewal Radar (dev)',
              addon: 'addon-123',
              phase: 'Ready',
              binding: 'Bound',
            },
      }
    })

    const { state, emit, unmount } = mountDialogState({ props, getProjectView })

    await vi.advanceTimersByTimeAsync(0)
    expect(state.addon.value?.binding).toBe('WaitingForPublication')
    expect(emit).toHaveBeenCalledWith('updated', expect.objectContaining({ binding: 'WaitingForPublication' }))

    await vi.advanceTimersByTimeAsync(2_000)
    expect(state.addon.value?.binding).toBe('Bound')
    expect(emit).toHaveBeenCalledWith('updated', expect.objectContaining({ binding: 'Bound' }))

    await vi.advanceTimersByTimeAsync(20_000)
    expect(getProjectView).toHaveBeenCalledTimes(2)
    unmount()
  })

  it('resets loading immediately when closed mid-request', async () => {
    let resolveView!: (value: unknown) => void
    const getProjectView = vi.fn(() => new Promise(resolve => { resolveView = resolve }))
    const props = reactive({
      open: true,
      api: { cluster: 'root:org:ws', ctx: {} },
      projectName: 'renewal-radar',
      initialAddon: null,
    })

    const { state, unmount } = mountDialogState({ props, getProjectView })
    expect(state.loading.value).toBe(true)

    props.open = false
    await nextTick()
    expect(state.loading.value).toBe(false)

    resolveView({
      name: 'renewal-radar',
      developmentAddon: { request: 'renewal-radar-dev', displayName: 'Renewal Radar (dev)' },
    })
    await Promise.resolve()
    expect(state.addon.value).toBeNull()
    unmount()
  })

  it('sets an error instead of rendering an empty body when view has no developmentAddon', async () => {
    const getProjectView = vi.fn(async () => ({
      name: 'plain-app',
      displayName: 'Plain App',
      template: 'simple-webapp',
    }))
    const props = reactive({
      open: true,
      api: { cluster: 'root:org:ws', ctx: {} },
      projectName: 'plain-app',
      initialAddon: null,
    })

    const { state, unmount } = mountDialogState({ props, getProjectView })
    await Promise.resolve()
    await nextTick()

    expect(state.addon.value).toBeNull()
    expect(state.error.value).toContain('development add-on')
    expect(dialogTemplate).toContain('error && !addon')
    unmount()
  })

  it('enforces card click/warning guards and list view add-on modal contracts', () => {
    expect(addonCardSource).toContain('isPlainClick(event)')
    expect(addonCardSource).toContain('addon.problem || (!bound && addon.phase === \'Failed\')')
    expect(projectsListSource).toContain('openingSerial')
    expect(projectsListSource).toContain('@updated="onAddonDialogUpdated"')
    expect(projectsListSource.match(/agents-project-addon-tag/g)?.length).toBeGreaterThanOrEqual(2)
  })
})
