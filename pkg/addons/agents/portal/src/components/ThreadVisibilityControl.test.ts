import ts from 'typescript'
import { computed, effectScope, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { describe, expect, it } from 'vitest'
import { middleTruncateUrl } from '@portal/portalkit/share'
import { useClipboardFeedback } from '@portal/portalkit/useClipboardFeedback'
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

  const scope = effectScope()
  const state = scope.run(() => new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'useId', 'watch',
    'AlertTriangle', 'Check', 'Copy', 'Lock', 'Share2', 'Users', 'middleTruncateUrl', 'useClipboardFeedback',
    'defineProps', 'withDefaults', 'defineEmits',
    `${compiledControl}
    return { open, confirmingShare, isShared, triggerLabel, triggerTitle, displayShareUrl, copiedLink, copyLinkError, pendingField, onShareInputFocus, onShareInputBlur, copyShareUrl, toggle, close, chooseDraft, startShareConfirm, confirmShare }`,
  )(
    computed, nextTick, onBeforeUnmount, onMounted, ref, () => 'vis-1', watch,
    {}, {}, {}, {}, {}, {}, middleTruncateUrl, useClipboardFeedback,
    () => props,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  ))

  return { ...state, props, emitted, stop: () => scope.stop() }
}

describe('ThreadVisibilityControl', () => {
  it('allows toggling draft visibility between private and shared before first send', () => {
    const view = mountVisibilityControl({ visibility: 'private', persisted: false })
    try {
      expect(view.triggerLabel.value).toBe('Private')
      view.toggle()
      expect(view.open.value).toBe(true)

      view.chooseDraft('shared')
      expect(view.emitted).toEqual([{ event: 'select-draft', args: ['shared'] }])
      expect(view.open.value).toBe(false)
    } finally {
      view.stop()
    }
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
    try {
      view.chooseDraft('shared')
      expect(view.emitted).toEqual([])

      view.toggle()
      view.startShareConfirm()
      expect(view.confirmingShare.value).toBe(true)

      view.confirmShare()
      expect(view.emitted).toEqual([{ event: 'share', args: [] }])
    } finally {
      view.stop()
    }
  })

  it('prevents non-creators from initiating share on persisted private threads', () => {
    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      canShare: false,
    })
    try {
      view.toggle()
      view.startShareConfirm()
      expect(view.confirmingShare.value).toBe(false)
      view.confirmShare()
      expect(view.emitted).toEqual([])
    } finally {
      view.stop()
    }
  })

  it('presents persisted shared threads as read-only and closes confirmation on promotion', async () => {
    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      canShare: true,
      createdBy: 'alice@example.com',
    })
    try {
      view.toggle()
      view.startShareConfirm()
      expect(view.confirmingShare.value).toBe(true)

      view.props.visibility = 'shared'
      await nextTick()
      expect(view.isShared.value).toBe(true)
      expect(view.triggerLabel.value).toBe('Shared')
      expect(view.open.value).toBe(false)
      expect(view.confirmingShare.value).toBe(false)
    } finally {
      view.stop()
    }
  })

  it('lowercases "you" in Started by metadata while preserving other names', () => {
    expect(controlSource).toContain("Started by {{ createdBy === 'You' ? 'you' : createdBy }}")
  })

  it('closes open popover and resets confirmation when switching threads (sessionKey change)', async () => {
    const view = mountVisibilityControl({
      visibility: 'private',
      persisted: true,
      sessionKey: 'thread-1',
      canShare: true,
    })
    try {
      view.toggle()
      view.startShareConfirm()
      expect(view.open.value).toBe(true)
      expect(view.confirmingShare.value).toBe(true)

      view.props.sessionKey = 'thread-2'
      await nextTick()
      expect(view.open.value).toBe(false)
      expect(view.confirmingShare.value).toBe(false)
    } finally {
      view.stop()
    }
  })

  it('middle-truncates shared URL at rest, exposes full URL on focus/error, and ignores stale copy after thread switch', async () => {
    const shareUrl = 'https://app.railgrid.ai/services/portal/org/ws/addons/agents/agents/assistant/chat/thr-82e1b49'
    const view = mountVisibilityControl({
      visibility: 'shared',
      persisted: true,
      sessionKey: 'thr-82e1b49',
      canShare: false,
      shareUrl,
    })
    try {
      view.toggle()
      expect(view.displayShareUrl.value).toContain('…')
      expect(view.displayShareUrl.value.endsWith('thr-82e1b49')).toBe(true)

      view.onShareInputFocus({ target: null })
      expect(view.displayShareUrl.value).toBe(shareUrl)
      view.onShareInputBlur()
      expect(view.displayShareUrl.value).toContain('…')

      const original = globalThis.navigator
      Object.defineProperty(globalThis, 'navigator', {
        configurable: true,
        value: { clipboard: { writeText: async () => { throw new Error('blocked') } } },
      })
      try {
        await view.copyShareUrl()
        expect(view.copiedLink.value).toBe(false)
        expect(view.copyLinkError.value).toContain('Automatic copy is unavailable')
        expect(view.displayShareUrl.value).toBe(shareUrl)

        let resolveWrite!: () => void
        Object.defineProperty(globalThis, 'navigator', {
          configurable: true,
          value: { clipboard: { writeText: () => new Promise<void>(r => { resolveWrite = r }) } },
        })
        const pending = view.copyShareUrl()
        expect(view.pendingField.value).toBe('thread-link')
        view.props.sessionKey = 'thr-other'
        await nextTick()
        resolveWrite()
        await pending
        expect(view.copiedLink.value).toBe(false)
      } finally {
        Object.defineProperty(globalThis, 'navigator', { configurable: true, value: original })
      }
    } finally {
      view.stop()
    }
  })
})
