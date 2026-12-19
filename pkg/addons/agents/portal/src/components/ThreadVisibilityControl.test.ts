import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { describe, expect, it } from 'vitest'
import { middleTruncateUrl } from '@portal/portalkit/share'
import controlSource from './ThreadVisibilityControl.vue?raw'

const controlScript = controlSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledControl = ts.transpileModule(
  controlScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountVisibilityControl(initial: {
  visibility?: 'private' | 'shared'
  persisted?: boolean
  sessionKey?: string
  canShare?: boolean
  busy?: boolean
  createdBy?: string
  sideQuestionCount?: number
  hasAttachments?: boolean
  error?: string
  shareUrl?: string
} = {}) {
  const emitted: Array<{ event: string; args: unknown[] }> = []
  const props = reactive({
    visibility: initial.visibility ?? 'private',
    persisted: initial.persisted ?? false,
    sessionKey: initial.sessionKey ?? '',
    canShare: initial.canShare ?? true,
    busy: initial.busy ?? false,
    createdBy: initial.createdBy ?? '',
    sideQuestionCount: initial.sideQuestionCount ?? 0,
    hasAttachments: initial.hasAttachments ?? false,
    error: initial.error ?? '',
    shareUrl: initial.shareUrl ?? '',
  })

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'useId', 'watch',
    'AlertTriangle', 'Check', 'Copy', 'Lock', 'Share2', 'Users', 'middleTruncateUrl',
    'defineProps', 'withDefaults', 'defineEmits',
    `${compiledControl}
    return { open, confirmingShare, isShared, triggerLabel, triggerTitle, displayShareUrl, copiedLink, copyLinkError, copyShareUrl, toggle, close, chooseDraft, startShareConfirm, confirmShare }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, () => 'vis-1', watch,
    {}, {}, {}, {}, {}, {}, middleTruncateUrl,
    () => props,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  )

  return { ...state, props, emitted }
}

describe('ThreadVisibilityControl', () => {
  it('allows toggling draft visibility between private and shared before first send', () => {
    const view = mountVisibilityControl({ visibility: 'private', persisted: false })
    expect(view.triggerLabel.value).toBe('Private')
    view.toggle()
    expect(view.open.value).toBe(true)

    view.chooseDraft('shared')
    expect(view.emitted).toEqual([{ event: 'select-draft', args: ['shared'] }])
    expect(view.open.value).toBe(false)
  })

  it('requires confirmation before sharing a persisted private thread and discloses side effects', () => {
    expect(controlSource).toContain('Everyone in this workspace will be able to read and reply. Sharing cannot be undone.')
    expect(controlSource).toContain('attached Side Question')
    expect(controlSource).toContain('Uploaded file attachments remain accessible only to whoever uploaded them.')

    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      canShare: true,
      sideQuestionCount: 2,
      hasAttachments: true,
    })

    view.chooseDraft('shared')
    expect(view.emitted).toEqual([])

    view.toggle()
    view.startShareConfirm()
    expect(view.confirmingShare.value).toBe(true)

    view.confirmShare()
    expect(view.emitted).toEqual([{ event: 'share', args: [] }])
  })

  it('prevents non-creators from initiating share on persisted private threads', () => {
    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      canShare: false,
    })
    view.toggle()
    view.startShareConfirm()
    expect(view.confirmingShare.value).toBe(false)
    view.confirmShare()
    expect(view.emitted).toEqual([])
  })

  it('presents persisted shared threads as read-only and closes confirmation on promotion', async () => {
    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      canShare: true,
      createdBy: 'alice@example.com',
    })
    view.toggle()
    view.startShareConfirm()
    expect(view.confirmingShare.value).toBe(true)

    view.props.visibility = 'shared'
    await nextTick()
    expect(view.isShared.value).toBe(true)
    expect(view.triggerLabel.value).toBe('Shared')
    expect(view.open.value).toBe(false)
    expect(view.confirmingShare.value).toBe(false)
  })

  it('closes open popover and resets confirmation when switching threads (sessionKey change)', async () => {
    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      sessionKey: 'thread-1',
      canShare: true,
    })
    view.toggle()
    view.startShareConfirm()
    expect(view.open.value).toBe(true)
    expect(view.confirmingShare.value).toBe(true)

    view.props.sessionKey = 'thread-2'
    await nextTick()
    expect(view.open.value).toBe(false)
    expect(view.confirmingShare.value).toBe(false)
  })

  it('middle-truncates shared thread URL and reports clipboard failures honestly', async () => {
    const shareUrl = 'https://app.railgrid.ai/services/portal/org/ws/addons/agents/agents/assistant/chat/thr-82e1b49'
    const view = mountVisibilityControl({
      visibility: 'shared',
      persisted: true,
      sessionKey: 'thr-82e1b49',
      canShare: false,
      shareUrl,
    })

    expect(view.displayShareUrl.value).toContain('…')
    expect(view.displayShareUrl.value.endsWith('thr-82e1b49')).toBe(true)

    const original = globalThis.navigator
    Object.defineProperty(globalThis, 'navigator', {
      configurable: true,
      value: { clipboard: { writeText: async () => { throw new Error('blocked') } } },
    })
    try {
      await view.copyShareUrl()
      expect(view.copiedLink.value).toBe(false)
      expect(view.copyLinkError.value).toContain('Automatic copy is unavailable')
    } finally {
      Object.defineProperty(globalThis, 'navigator', { configurable: true, value: original })
    }
  })
})
