import ts from 'typescript'
import { computed, effectScope, nextTick, onBeforeUnmount, reactive, ref, shallowRef, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import railItemSource from './ThreadRailItem.vue?raw'
import titleControlSource from './ChatTitleControl.vue?raw'
import chatSource from '../views/AgentChat.vue?raw'
import { splitSearchHighlights } from '@portal/agentkit/ai'
import { mergeSessionMonotonic, pickFresherSession } from '@portal/agentkit/thread/sessionFreshness'
import { sessionLabel } from '../types'

function extractScript(source: string): string {
  const raw = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  return raw.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
}

function mountThreadRailItem(initial: { title?: string; renaming?: boolean; busy?: boolean } = {}) {
  const compiled = ts.transpileModule(extractScript(railItemSource), {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
  const emitted: Array<{ event: string; args: unknown[] }> = []
  const props = reactive({
    entry: { agentName: 'assistant', agentDisplayName: 'Assistant', session: { id: 's-1', title: initial.title ?? 'Original thread' } },
    active: false,
    running: false,
    pinned: false,
    unread: false,
    menuOpen: false,
    renaming: initial.renaming ?? false,
    busy: initial.busy ?? false,
    providerBrand: null,
    relativeTime: '2m',
    title: initial.title ?? 'Original thread',
    subtitleMode: 'agent' as const,
    subtitleLabel: '',
    showProviderIcon: true,
    showTimestamp: true,
  })
  const scope = effectScope()
  const state = scope.run(() => new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'ref', 'watch',
    'Archive', 'ArchiveRestore', 'Loader2', 'MoreVertical', 'Pin', 'AIProviderBrandIcon', 'splitSearchHighlights',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiled}
    return {
      selectBtnRef, renameInputRef, renameDraft, composing, snippetSegments,
      startRename, onSelectClick, commitRename, cancelRename, onRenameKeydown,
    }`,
  )(
    computed, nextTick, onBeforeUnmount, ref, watch,
    {}, {}, {}, {}, {}, {}, splitSearchHighlights,
    (d: unknown) => d,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  )) as {
    selectBtnRef: { value: HTMLButtonElement | null }
    renameInputRef: { value: HTMLInputElement | null }
    renameDraft: { value: string }
    composing: { value: boolean }
    startRename: () => void
    onSelectClick: (event: MouseEvent) => void
    commitRename: (restoreFocus?: boolean) => void
    cancelRename: (restoreFocus?: boolean) => void
    onRenameKeydown: (event: KeyboardEvent) => void
  }
  return { ...state, props, emitted, scope }
}

function mountChatTitleControl(initial: { title?: string; disabled?: boolean; busy?: boolean; editing?: boolean } = {}) {
  const compiled = ts.transpileModule(extractScript(titleControlSource), {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
  const emitted: Array<{ event: string; args: unknown[] }> = []
  const props = reactive({
    title: initial.title ?? 'Original chat',
    disabled: initial.disabled ?? false,
    busy: initial.busy ?? false,
    editing: initial.editing ?? false,
  })
  const scope = effectScope()
  const state = scope.run(() => new Function(
    'nextTick', 'ref', 'watch',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiled}
    return {
      buttonRef, inputRef, draft, composing,
      startEditing, commit, cancel, onInputKeydown, onButtonKeydown,
    }`,
  )(
    nextTick, ref, watch,
    (d: unknown) => d,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  )) as {
    buttonRef: { value: HTMLButtonElement | null }
    inputRef: { value: HTMLInputElement | null }
    draft: { value: string }
    composing: { value: boolean }
    startEditing: () => void
    commit: (restoreFocus?: boolean) => void
    cancel: (restoreFocus?: boolean) => void
    onInputKeydown: (event: KeyboardEvent) => void
    onButtonKeydown: (event: KeyboardEvent) => void
  }
  return { ...state, props, emitted, scope }
}

function mountAgentChatInlineRename(options: {
  sessionID?: string
  sessions?: Array<{ id: string; title?: string; updatedAt?: string }>
  chatSession?: { id: string; title?: string } | null
  editSessionImpl?: (agent: string, req: { sessionID: string; title?: string }) => Promise<unknown>
} = {}) {
  const labelSlice = chatSource.match(/const activeSession = computed[\s\S]*?(?=\nconst followStatus)/)?.[0] ?? ''
  const renameSlice = chatSource.match(/const renameTarget = ref[\s\S]*?(?=\nasync function archiveSession)/)?.[0] ?? ''
  const applySlice = chatSource.match(/function applyUpdatedSessionRecord\(updated: Session\): void \{[\s\S]*?\n\}/)?.[0] ?? ''
  expect(labelSlice).toBeTruthy()
  expect(renameSlice).toBeTruthy()
  expect(applySlice).toBeTruthy()

  const compiled = ts.transpileModule(`${labelSlice}\n${renameSlice}\n${applySlice}`, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const props = reactive({ name: 'helper' })
  const sessions = ref(options.sessions ?? [{ id: 's-1', title: 'Initial thread' }])
  const sessionID = ref(options.sessionID ?? 's-1')
  const pendingTitles = ref<Record<string, string>>({})
  const clearPendingTitle = (id: string) => {
    if (!(id in pendingTitles.value)) return
    const next = { ...pendingTitles.value }
    delete next[id]
    pendingTitles.value = next
  }
  const sessionDisplayTitle = (s: { id: string; title?: string }) =>
    s.title?.trim() || pendingTitles.value[s.id] || sessionLabel(s)
  const emit = vi.fn()
  const toast = vi.fn()
  const editSession = vi.fn(options.editSessionImpl ?? (async (_agent: string, req: { sessionID: string; title?: string }) => ({
    id: req.sessionID,
    title: req.title,
  })))
  const authority = { api: { editSession } }

  const scope = effectScope()
  const state = scope.run(() => new Function(
    'computed', 'ref', 'shallowRef', 'watch',
    'props', 'sessions', 'sessionID', 'pendingTitles', 'clearPendingTitle', 'sessionLabel', 'sessionDisplayTitle', 'emit', 'toast',
    'emptyChatState', 'captureAuthority', 'authorityIsCurrent', 'pickFresherSession', 'mergeSessionMonotonic',
    `${compiled}
    return {
      chat, chatVersion, activeSession, activeSessionLabel,
      renameTarget, inlineTitleEditing, renameBusy, renameError, canRenameActive,
      titleControl, startRename, startInlineTitleRename, cancelInlineTitleRename, saveInlineTitleRename,
    }`,
  )(
    computed, ref, shallowRef, watch,
    props, sessions, sessionID, pendingTitles, clearPendingTitle, sessionLabel, sessionDisplayTitle, emit, toast,
    () => ({ sessionID: sessionID.value, session: undefined }),
    () => authority,
    () => true,
    pickFresherSession,
    mergeSessionMonotonic,
  ))!
  if (options.chatSession) {
    state.chat.value = { sessionID: options.chatSession.id, session: options.chatSession }
    state.chatVersion.value += 1
  }
  return { ...state, props, sessions, sessionID, emit, toast, editSession, scope }
}

describe('ThreadRailItem inline double-click rename', () => {
  it('emits rename-start on title double-click and ignores double-click select clicks', async () => {
    expect(railItemSource).toContain('@dblclick.stop.prevent="startRename"')
    expect(railItemSource).toContain('@click="onSelectClick"')
    expect(railItemSource).toContain('@dblclick.stop')
    expect(railItemSource).toContain('maxlength="253"')

    const item = mountThreadRailItem({ title: 'Original thread' })
    try {
      item.onSelectClick({ detail: 1 } as MouseEvent)
      item.onSelectClick({ detail: 2 } as MouseEvent)
      expect(item.emitted.filter(e => e.event === 'select')).toHaveLength(1)

      item.startRename()
      expect(item.emitted.filter(e => e.event === 'rename-start')).toHaveLength(1)

      item.props.busy = true
      item.startRename()
      expect(item.emitted.filter(e => e.event === 'rename-start')).toHaveLength(1)
      item.props.busy = false

      const focus = vi.fn()
      const select = vi.fn()
      const selectBtnFocus = vi.fn()
      item.renameInputRef.value = { focus, select } as unknown as HTMLInputElement
      item.selectBtnRef.value = { focus: selectBtnFocus } as unknown as HTMLButtonElement
      item.props.renaming = true
      await nextTick()
      await nextTick()
      expect(item.renameDraft.value).toBe('Original thread')
      expect(focus).toHaveBeenCalledTimes(1)
      expect(select).toHaveBeenCalledTimes(1)

      // IME composition ignores Enter and Escape.
      item.composing.value = true
      item.renameDraft.value = 'Edited thread'
      item.onRenameKeydown({ key: 'Enter', isComposing: false, preventDefault: vi.fn() } as unknown as KeyboardEvent)
      expect(item.emitted.filter(e => e.event === 'rename-save')).toHaveLength(0)

      item.composing.value = false
      const preventDefault = vi.fn()
      item.onRenameKeydown({ key: 'Enter', isComposing: false, preventDefault } as unknown as KeyboardEvent)
      expect(preventDefault).toHaveBeenCalledTimes(1)
      // Subsequent blur must not double-emit.
      item.commitRename(false)
      await nextTick()
      expect(selectBtnFocus).toHaveBeenCalledTimes(1)
      expect(item.emitted.filter(e => e.event === 'rename-save')).toEqual([
        { event: 'rename-save', args: ['Edited thread'] },
      ])
    } finally {
      item.scope.stop()
    }
  })

  it('cancels on Escape, empty input, or unchanged title', async () => {
    const item = mountThreadRailItem({ title: 'Original thread', renaming: true })
    try {
      const selectBtnFocus = vi.fn()
      item.selectBtnRef.value = { focus: selectBtnFocus } as unknown as HTMLButtonElement
      await nextTick()
      const preventDefault = vi.fn()
      const stopPropagation = vi.fn()
      item.onRenameKeydown({ key: 'Escape', isComposing: false, preventDefault, stopPropagation } as unknown as KeyboardEvent)
      await nextTick()
      expect(preventDefault).toHaveBeenCalledTimes(1)
      expect(stopPropagation).toHaveBeenCalledTimes(1)
      expect(selectBtnFocus).toHaveBeenCalledTimes(1)
      expect(item.emitted).toEqual([{ event: 'rename-cancel', args: [] }])

      // Reset via prop toggle and verify empty / unchanged cancel on blur without stealing focus.
      item.emitted.length = 0
      item.props.renaming = false
      await nextTick()
      item.props.renaming = true
      await nextTick()
      item.renameDraft.value = '   '
      item.commitRename(false)
      await nextTick()
      expect(selectBtnFocus).toHaveBeenCalledTimes(1)
      expect(item.emitted).toEqual([{ event: 'rename-cancel', args: [] }])
    } finally {
      item.scope.stop()
    }
  })
})

describe('ChatTitleControl inline double-click rename', () => {
  it('starts only on double-click or Enter/Space/F2, focuses and selects, and commits once on Enter/blur', async () => {
    expect(titleControlSource).not.toContain('@click=')
    expect(titleControlSource).toContain('@dblclick.stop.prevent="startEditing"')
    expect(titleControlSource).toContain('aria-label="Rename chat"')
    expect(titleControlSource).toContain(':aria-label="disabled ? title : `${title} — Rename chat`"')
    expect(titleControlSource).toContain('isCoarsePointer')
    expect(titleControlSource).toContain('maxlength="253"')

    const ctrl = mountChatTitleControl({ title: 'Thread Alpha' })
    try {
      ctrl.startEditing()
      expect(ctrl.emitted).toEqual([{ event: 'start', args: [] }])

      ctrl.props.disabled = true
      ctrl.startEditing()
      ctrl.props.disabled = false
      ctrl.props.busy = true
      ctrl.startEditing()
      ctrl.props.busy = false
      expect(ctrl.emitted).toHaveLength(1)

      const unrelatedPrevent = vi.fn()
      ctrl.onButtonKeydown({ key: 'Tab', preventDefault: unrelatedPrevent } as unknown as KeyboardEvent)
      ctrl.onButtonKeydown({ key: 'a', preventDefault: unrelatedPrevent } as unknown as KeyboardEvent)
      expect(unrelatedPrevent).not.toHaveBeenCalled()
      expect(ctrl.emitted).toHaveLength(1)

      for (const key of ['Enter', ' ', 'F2']) {
        const preventDefault = vi.fn()
        ctrl.onButtonKeydown({ key, preventDefault } as unknown as KeyboardEvent)
        expect(preventDefault).toHaveBeenCalledTimes(1)
      }
      expect(ctrl.emitted).toHaveLength(4)

      const inputFocus = vi.fn()
      const inputSelect = vi.fn()
      const btnFocus = vi.fn()
      ctrl.inputRef.value = { focus: inputFocus, select: inputSelect } as unknown as HTMLInputElement
      ctrl.buttonRef.value = { focus: btnFocus } as unknown as HTMLButtonElement
      ctrl.props.editing = true
      await nextTick()
      await nextTick()
      expect(ctrl.draft.value).toBe('Thread Alpha')
      expect(inputFocus).toHaveBeenCalledTimes(1)
      expect(inputSelect).toHaveBeenCalledTimes(1)

      ctrl.draft.value = '  Thread Beta  '
      ctrl.onInputKeydown({ key: 'Enter', isComposing: false, preventDefault: vi.fn() } as unknown as KeyboardEvent)
      ctrl.commit(false)
      await nextTick()
      expect(ctrl.emitted.slice(4)).toEqual([{ event: 'save', args: ['Thread Beta'] }])
      expect(btnFocus).toHaveBeenCalledTimes(1)
    } finally {
      ctrl.scope.stop()
    }
  })

  it('ignores IME composition keys and cancels on Escape or unchanged value', async () => {
    const ctrl = mountChatTitleControl({ title: 'Thread Alpha', editing: true })
    try {
      const btnFocus = vi.fn()
      ctrl.buttonRef.value = { focus: btnFocus } as unknown as HTMLButtonElement
      await nextTick()

      ctrl.composing.value = true
      ctrl.onInputKeydown({ key: 'Escape', isComposing: false, preventDefault: vi.fn(), stopPropagation: vi.fn() } as unknown as KeyboardEvent)
      expect(ctrl.emitted).toEqual([])

      ctrl.composing.value = false
      const stopPropagation = vi.fn()
      ctrl.onInputKeydown({ key: 'Escape', isComposing: false, preventDefault: vi.fn(), stopPropagation } as unknown as KeyboardEvent)
      await nextTick()
      expect(stopPropagation).toHaveBeenCalledTimes(1)
      expect(ctrl.emitted).toEqual([{ event: 'cancel', args: [] }])
      expect(btnFocus).toHaveBeenCalledTimes(1)

      ctrl.emitted.length = 0
      ctrl.props.editing = false
      await nextTick()
      ctrl.props.editing = true
      await nextTick()
      ctrl.draft.value = '  Thread Alpha  '
      ctrl.commit(false)
      expect(ctrl.emitted).toEqual([{ event: 'cancel', args: [] }])
    } finally {
      ctrl.scope.stop()
    }
  })
})

describe('AgentChat inline navbar title rename', () => {
  it('allows renaming active or snapshot-loaded archived threads, updates optimistically, and rolls back on failure', async () => {
    let rejectRename!: (err: Error) => void
    const view = mountAgentChatInlineRename({
      sessionID: 's-1',
      sessions: [{ id: 's-1', title: 'Initial thread' }],
      chatSession: { id: 's-1', title: 'Initial thread' },
      editSessionImpl: () => new Promise((_, reject) => { rejectRename = reject }),
    })
    try {
      expect(view.canRenameActive.value).toBe(true)
      view.titleControl.value.onStart()
      expect(view.inlineTitleEditing.value).toBe(true)
      expect(view.renameTarget.value).toBeNull()

      const pending = view.saveInlineTitleRename('Optimistic Name')
      expect(view.inlineTitleEditing.value).toBe(false)
      expect(view.activeSessionLabel.value).toBe('Optimistic Name')
      expect(view.sessions.value[0].title).toBe('Optimistic Name')

      rejectRename(new Error('network error'))
      await pending
      expect(view.activeSessionLabel.value).toBe('Initial thread')
      expect(view.sessions.value[0].title).toBe('Initial thread')
      expect(view.toast).toHaveBeenCalledWith('error', 'Could not rename thread: network error')
    } finally {
      view.scope.stop()
    }
  })

  it('supports snapshot-only archived sessions and resets editing when switching threads', async () => {
    const view = mountAgentChatInlineRename({
      sessionID: 'arch-1',
      sessions: [],
      chatSession: { id: 'arch-1', title: 'Archived thread' },
    })
    try {
      expect(view.canRenameActive.value).toBe(true)
      view.startInlineTitleRename()
      expect(view.inlineTitleEditing.value).toBe(true)

      await view.saveInlineTitleRename('Renamed Archived')
      expect(view.editSession).toHaveBeenCalledWith('helper', { sessionID: 'arch-1', title: 'Renamed Archived' })
      expect(view.activeSessionLabel.value).toBe('Renamed Archived')

      view.startInlineTitleRename()
      expect(view.inlineTitleEditing.value).toBe(true)
      view.sessionID.value = ''
      await nextTick()
      expect(view.inlineTitleEditing.value).toBe(false)
      expect(view.canRenameActive.value).toBe(false)
    } finally {
      view.scope.stop()
    }
  })
})
