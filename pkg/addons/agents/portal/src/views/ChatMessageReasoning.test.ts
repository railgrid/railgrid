import ts from 'typescript'
import { computed, effectScope, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { aiTurnProgressLifecycleOverride, isAITurnProgressActive, isAITurnProgressFocusActive } from '@portal/agentkit/conversation'
import { presentToolActivity } from '../toolExecution'
import { isSyntheticSubagentWaitFocus, subagentWaitingFocus } from '../subagentPresentation'
import chatMessageSource from './ChatMessage.vue?raw'
import { pendingIsQuestion, type ChatMessage } from '../types'

function extractSlice(pattern: RegExp, label: string): string {
  const match = chatMessageSource.match(pattern)?.[0]
  if (!match) throw new Error(`Could not locate ${label} in ChatMessage.vue`)
  return match
}

function setupReasoningRuntime(initialMessage: ChatMessage, options: {
  showThinkingProp?: boolean
  initialPref?: boolean
  stopping?: boolean
  reconnecting?: boolean
  waitingOn?: 'approval' | 'question'
} = {}) {
  const pref = ref(options.initialPref ?? false)
  const sanitizedMarkdown = vi.fn((text: string) => `<p>${text}</p>`)
  const props = reactive<{
    message: ChatMessage
    showThinking?: boolean
    stopping?: boolean
    reconnecting?: boolean
    waitingOn?: 'approval' | 'question'
  }>({
    message: initialMessage,
    showThinking: options.showThinkingProp,
    stopping: options.stopping ?? false,
    reconnecting: options.reconnecting ?? false,
    waitingOn: options.waitingOn,
  })

  const stateSlice = extractSlice(
    /const \{ showThinking: showThinkingPref \} = useShowThinking\(\)[\s\S]*?(?=\nconst expanded = ref)/,
    'showThinking and expandedReasoning setup',
  )
  const reasoningRenderedSlice = extractSlice(
    /const reasoningRendered = computed\([\s\S]*?\n\}\)/,
    'reasoningRendered computed',
  )
  const progressSlice = extractSlice(
    /const progressVisible = computed\([\s\S]*?(?=\nfunction toggle\(id: string\))/,
    'progress visibility and label computeds',
  )
  const reasoningHelpersSlice = extractSlice(
    /function isReasoningExpanded\(id: string\)[\s\S]*?(?=\ntype TracePresentation =)/,
    'reasoning disclosure helpers',
  )
  const traceBlocksSlice = extractSlice(
    /const traceBlocks = computed<TracePresentation\[\]>\([\s\S]*?\n\}\)/,
    'traceBlocks computed',
  )

  const compiled = ts.transpileModule(
    [
      stateSlice,
      reasoningRenderedSlice,
      progressSlice,
      reasoningHelpersSlice,
      traceBlocksSlice,
    ].join('\n\n'),
    { compilerOptions: { target: ts.ScriptTarget.ES2022 } },
  ).outputText

  const scope = effectScope()
  const result = scope.run(() => new Function(
    'computed', 'ref', 'watch', 'props',
    'useShowThinking', 'inlineHover', 'sanitizedMarkdown',
    'stoppedTurn', 'stoppedLabel', 'runFailurePresentation',
    'sanitizeTechnicalDiagnostic', 'useTurnWorkDuration',
    'formatAIWorkedDuration', 'aiTurnProgressLabel', 'aiTurnProgressLifecycleOverride', 'isAITurnProgressActive', 'isAITurnProgressFocusActive', 'presentToolActivity', 'isSyntheticSubagentWaitFocus', 'subagentWaitingFocus', 'pendingIsQuestion', 'toolsByID', 'expanded', 'progressChoice',
    `${compiled}
    return {
      showThinking,
      expandedReasoning,
      isReasoningExpanded,
      toggleReasoning,
      reasoningPreview,
      reasoningLivePreview,
      traceBlocks,
      reasoningRendered,
      progressVisible,
      progressStatus,
      activeThinkingHidden,
      progressLabel,
      progressFocus,
      progressStatusAnnouncement,
      showTrailingFocus,
      trailingTimerLabel,
      editedDiffSummary,
    }`,
  )(
    computed,
    ref,
    watch,
    props,
    () => ({
      showThinking: pref,
      setShowThinking: (next: boolean) => { pref.value = next },
      toggleShowThinking: () => { pref.value = !pref.value; return pref.value },
    }),
    { close: vi.fn() },
    sanitizedMarkdown,
    computed(() => false),
    computed(() => 'Turn stopped'),
    () => undefined,
    (msg?: string) => msg ?? '',
    (get: () => { measuredMs?: number }) => computed(() => get().measuredMs),
    (ms: number) => `${Math.max(1, Math.round(ms / 1000))}s`,
    (status: string, duration?: string) => duration ? `${status} for ${duration}` : status,
    aiTurnProgressLifecycleOverride,
    isAITurnProgressActive,
    isAITurnProgressFocusActive,
    presentToolActivity,
    isSyntheticSubagentWaitFocus,
    subagentWaitingFocus,
    pendingIsQuestion,
    computed(() => {
      const m = new Map<string, ChatMessage['tools'][number]>()
      for (const b of props.message.progress?.trace || []) {
        if (b.kind === 'tool') m.set(b.tool.id, b.tool)
      }
      for (const t of props.message.tools || []) m.set(t.id, t)
      return m
    }),
    ref(new Set<string>()),
    ref<boolean | undefined>(undefined),
  )) as {
    showThinking: { value: boolean }
    expandedReasoning: { value: Set<string> }
    isReasoningExpanded: (id: string) => boolean
    toggleReasoning: (id: string) => void
    reasoningPreview: (content: string) => string
    reasoningLivePreview: (content: string) => string
    traceBlocks: { value: Array<Record<string, unknown>> }
    reasoningRendered: { value: Map<string, string> }
    progressVisible: { value: boolean }
    progressStatus: { value: string }
    activeThinkingHidden: { value: boolean }
    progressLabel: { value: string | undefined }
    progressFocus: { value: string }
    progressStatusAnnouncement: { value: string }
    showTrailingFocus: { value: boolean }
    trailingTimerLabel: { value: string }
    editedDiffSummary: { value: { files: number; additions: number; deletions: number } | null }
  }

  return {
    ...result,
    props,
    pref,
    sanitizedMarkdown,
    stop: () => scope.stop(),
  }
}

describe('ChatMessage reasoning trace rendering', () => {
  it('wires thinking preference, collapsed disclosure, and preserves gallery-exclusion classes', () => {
    expect(chatMessageSource).toContain("import { ChevronRight, CircleHelp, FileText, Info, Lock, MapPin, Terminal } from 'lucide-vue-next'")
    expect(chatMessageSource).toContain("import { sanitizedMarkdown } from '@portal/agentkit/markdown'")
    expect(chatMessageSource).toContain("import { useShowThinking } from '@portal/agentkit/thinkingPreference'")
    expect(chatMessageSource).toContain('showThinking?: boolean')
    expect(chatMessageSource).toContain("{ kind: 'reasoning'; id: string; content: string; preview: string; pending?: boolean; durationMS?: number }")
    expect(chatMessageSource).toContain('data-testid="trace-reasoning-disclosure"')
    expect(chatMessageSource).toContain('data-testid="trace-reasoning-toggle"')
    expect(chatMessageSource).toContain('class="agents-trace-reasoning__sep" aria-hidden="true"')
    expect(chatMessageSource).toContain(':aria-expanded="isReasoningExpanded(block.id)"')
    expect(chatMessageSource).toContain(':aria-controls="`agents-reasoning-${message.id}-${block.id}`"')
    expect(chatMessageSource).toContain('class="agents-body agents-trace-commentary agents-trace-reasoning k-ai-prose"')
    expect(chatMessageSource).toContain('data-testid="trace-reasoning"')
    expect(chatMessageSource).toContain('v-html="reasoningRendered.get(block.id) ?? \'\'"')
  })

  it('hides reasoning by default, merges adjacent tools, and hides empty completed reasoning drawers', () => {
    const toolA = { id: 'call-a', name: 'read_file', pending: false }
    const toolB = { id: 'call-b', name: 'edit_file', pending: false }
    const message: ChatMessage = {
      id: 'm-1',
      role: 'assistant',
      content: 'Done.',
      tools: [toolA, toolB],
      progress: {
        status: 'completed',
        trace: [
          { id: 't-1', kind: 'tool', tool: toolA },
          { id: 'r-1', kind: 'reasoning', content: 'Checking the next edit carefully.' },
          { id: 't-2', kind: 'tool', tool: toolB },
        ],
      },
    }

    const r = setupReasoningRuntime(message)
    try {
      expect(r.showThinking.value).toBe(false)
      expect(r.traceBlocks.value).toHaveLength(1)
      expect(r.traceBlocks.value[0]).toMatchObject({ kind: 'tools', tools: [toolA, toolB] })
      expect(r.reasoningRendered.value.size).toBe(0)
      expect(r.sanitizedMarkdown).not.toHaveBeenCalled()
    } finally {
      r.stop()
    }

    const reasoningOnly = setupReasoningRuntime({
      id: 'm-only-r',
      role: 'assistant',
      content: 'Short answer.',
      tools: [],
      progress: {
        status: 'completed',
        trace: [{ id: 'r-only', kind: 'reasoning', content: 'Internal thought.' }],
      },
    })
    try {
      expect(reasoningOnly.traceBlocks.value).toHaveLength(0)
      expect(reasoningOnly.progressVisible.value).toBe(false)
    } finally {
      reasoningOnly.stop()
    }
  })

  it('shows a live Thinking label only when hidden reasoning is the active work', () => {
    const base: ChatMessage = {
      id: 'm-live',
      role: 'assistant',
      content: '',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        durationMS: 4000,
        trace: [{ id: 'r-live', kind: 'reasoning', content: 'Working through edge cases', pending: true }],
      },
    }

    const withDuration = setupReasoningRuntime(base)
    try {
      expect(withDuration.activeThinkingHidden.value).toBe(true)
      expect(withDuration.progressLabel.value).toBeUndefined()
      expect(withDuration.progressFocus.value).toBe('Thinking…')
      expect(withDuration.progressVisible.value).toBe(true)
    } finally {
      withDuration.stop()
    }

    const withoutDuration = setupReasoningRuntime({
      ...base,
      progress: { ...base.progress!, durationMS: undefined },
    })
    try {
      expect(withoutDuration.activeThinkingHidden.value).toBe(true)
      expect(withoutDuration.progressLabel.value).toBeUndefined()
      expect(withoutDuration.progressFocus.value).toBe('Thinking…')
    } finally {
      withoutDuration.stop()
    }

    const withPendingTool = setupReasoningRuntime({
      ...base,
      progress: {
        ...base.progress!,
        trace: [
          { id: 'r-live', kind: 'reasoning', content: 'Running grep', pending: true },
          { id: 't-live', kind: 'tool', tool: { id: 'tc-1', name: 'git grep', pending: true } },
        ],
      },
    })
    try {
      expect(withPendingTool.activeThinkingHidden.value).toBe(false)
      expect(withPendingTool.progressLabel.value).toBeUndefined()
    } finally {
      withPendingTool.stop()
    }

    const withStreamingAnswer = setupReasoningRuntime({
      ...base,
      content: 'Here is what I found',
    })
    try {
      expect(withStreamingAnswer.activeThinkingHidden.value).toBe(false)
      expect(withStreamingAnswer.progressLabel.value).toBeUndefined()
    } finally {
      withStreamingAnswer.stop()
    }
  })

  it('collapses reasoning blocks when enabled, lazily sanitizes on expand, and resets on message change or hide', async () => {
    const message: ChatMessage = {
      id: 'm-show',
      role: 'assistant',
      content: 'Done.',
      tools: [],
      progress: {
        status: 'completed',
        trace: [{ id: 'r-1', kind: 'reasoning', content: '## **Inspecting** `state.ts`\nMore details.' }],
      },
    }

    const r = setupReasoningRuntime(message)
    try {
      r.pref.value = true
      await nextTick()
      expect(r.showThinking.value).toBe(true)
      expect(r.traceBlocks.value).toHaveLength(1)
      expect(r.traceBlocks.value[0]).toMatchObject({ kind: 'reasoning', id: 'r-1', preview: 'Inspecting state.ts' })
      expect(r.isReasoningExpanded('r-1')).toBe(false)
      expect(r.reasoningRendered.value.size).toBe(0)
      expect(r.sanitizedMarkdown).not.toHaveBeenCalled()

      r.toggleReasoning('r-1')
      expect(r.isReasoningExpanded('r-1')).toBe(true)
      expect(r.reasoningRendered.value.get('r-1')).toBe('<p>## **Inspecting** `state.ts`\nMore details.</p>')
      expect(r.sanitizedMarkdown).toHaveBeenCalledTimes(1)

      // Hiding thinking clears any previously expanded reasoning state.
      r.pref.value = false
      await nextTick()
      expect(r.isReasoningExpanded('r-1')).toBe(false)
      r.pref.value = true
      await nextTick()
      expect(r.isReasoningExpanded('r-1')).toBe(false)

      r.toggleReasoning('r-1')
      expect(r.isReasoningExpanded('r-1')).toBe(true)
      r.props.message = { ...message, id: 'm-other' }
      await nextTick()
      expect(r.isReasoningExpanded('r-1')).toBe(false)
      expect(r.reasoningRendered.value.size).toBe(0)

      r.toggleReasoning('r-1')
      expect(r.isReasoningExpanded('r-1')).toBe(true)
      r.toggleReasoning('r-1')
      expect(r.isReasoningExpanded('r-1')).toBe(false)
    } finally {
      r.stop()
    }
  })

  it('formats single-line reasoning previews while preserving identifiers and skipping non-prose lines', () => {
    const r = setupReasoningRuntime({
      id: 'm-preview',
      role: 'assistant',
      content: '',
      tools: [],
    })
    try {
      expect(r.reasoningPreview('\n  ## **Inspecting** `state.ts`\nSecond line')).toBe('Inspecting state.ts')
      expect(r.reasoningPreview('> _Checking_ *watchers*,   now')).toBe('Checking watchers, now')
      expect(r.reasoningPreview('> ## Nested heading')).toBe('Nested heading')
      expect(r.reasoningPreview('1. First   step\n2. Second')).toBe('First step')
      expect(r.reasoningPreview('Inspecting agent_thought_chunk and _meta payloads')).toBe('Inspecting agent_thought_chunk and _meta payloads')
      expect(r.reasoningPreview('See [overlay docs](https://example.com/docs) for details')).toBe('See overlay docs for details')
      expect(r.reasoningPreview('---\n```\nconst x = 1\n```\nActual thought line')).toBe('const x = 1')
      expect(r.reasoningPreview('***\n---\nReal summary here')).toBe('Real summary here')
      expect(r.reasoningPreview('**Streaming unclosed heading')).toBe('Streaming unclosed heading')
      const longLine = 'a'.repeat(160)
      expect(r.reasoningPreview(longLine)).toBe(`${'a'.repeat(140)}…`)
      expect(r.reasoningPreview('   \n\t  ')).toBe('')
    } finally {
      r.stop()
    }
  })

  it('respects explicit showThinking prop override over preference', () => {
    const message: ChatMessage = {
      id: 'm-override',
      role: 'assistant',
      content: '',
      tools: [],
      progress: {
        status: 'running',
        trace: [{ id: 'r-1', kind: 'reasoning', content: 'Thinking now', pending: true }],
      },
    }

    const forcedOn = setupReasoningRuntime(message, { showThinkingProp: true, initialPref: false })
    try {
      expect(forcedOn.showThinking.value).toBe(true)
      expect(forcedOn.traceBlocks.value).toHaveLength(1)
      expect(forcedOn.activeThinkingHidden.value).toBe(false)
      expect(forcedOn.progressLabel.value).toBeUndefined()
    } finally {
      forcedOn.stop()
    }

    const forcedOff = setupReasoningRuntime(message, { showThinkingProp: false, initialPref: true })
    try {
      expect(forcedOff.showThinking.value).toBe(false)
      expect(forcedOff.traceBlocks.value).toHaveLength(0)
      expect(forcedOff.activeThinkingHidden.value).toBe(true)
      expect(forcedOff.progressLabel.value).toBeUndefined()
      expect(forcedOff.progressFocus.value).toBe('Thinking…')
    } finally {
      forcedOff.stop()
    }
  })

  it('prefers explicit focus in the subtitle without overriding the timer header and keeps reasoning durationMS', () => {
    const message: ChatMessage = {
      id: 'm-focus',
      role: 'assistant',
      content: '',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        durationMS: 12_000,
        focus: 'Inspecting AI portal harness options',
        plan: {
          steps: [
            { content: 'Read files', status: 'completed' },
            { content: 'Tracing ACP events', status: 'in_progress' },
          ],
        },
        trace: [
          { id: 'r-1', kind: 'reasoning', content: 'Checking payloads', durationMS: 6_000 },
        ],
      },
    }

    const r = setupReasoningRuntime(message, { showThinkingProp: true })
    try {
      expect(r.progressLabel.value).toBeUndefined()
      expect(r.progressFocus.value).toBe('Inspecting AI portal harness options')
      expect(r.traceBlocks.value[0]).toMatchObject({ kind: 'reasoning', id: 'r-1', durationMS: 6_000 })
    } finally {
      r.stop()
    }
  })

  it('bounds live streaming reasoning preview to the last 4 non-empty lines and 400 chars', () => {
    const r = setupReasoningRuntime({
      id: 'm-live-preview',
      role: 'assistant',
      content: '',
      tools: [],
    })
    try {
      const sample = [
        '## Line one',
        '',
        'Line two',
        'Line **three**',
        '> Line `four`',
        'Line five',
      ].join('\n')
      expect(r.reasoningLivePreview(sample)).toBe('Line two\nLine three\nLine four\nLine five')
      const long = `start ${'x'.repeat(500)} end`
      const trimmed = r.reasoningLivePreview(long)
      expect(trimmed.startsWith('…')).toBe(true)
      expect(trimmed.length).toBeLessThanOrEqual(401)
      expect(trimmed.endsWith('end')).toBe(true)
    } finally {
      r.stop()
    }
  })

  it('does not render the ACP mode pill widget and keeps progressVisible false for settled mode-only messages', () => {
    expect(chatMessageSource).not.toContain('agents-trace-mode')
    expect(chatMessageSource).not.toMatch(/progress\??\.mode/)

    const settledModeOnly = setupReasoningRuntime({
      id: 'm-mode-settled',
      role: 'assistant',
      content: 'Done.',
      tools: [],
      progress: {
        status: 'completed',
        mode: 'accept-edits',
        trace: [],
      },
    })
    try {
      expect(settledModeOnly.traceBlocks.value).toHaveLength(0)
      expect(settledModeOnly.progressVisible.value).toBe(false)
    } finally {
      settledModeOnly.stop()
    }

    const runningModeOnly = setupReasoningRuntime({
      id: 'm-mode-running',
      role: 'assistant',
      content: '',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        mode: 'accept-edits',
        trace: [],
      },
    })
    try {
      expect(runningModeOnly.traceBlocks.value).toHaveLength(0)
      expect(runningModeOnly.progressVisible.value).toBe(true)
    } finally {
      runningModeOnly.stop()
    }
  })

  it('hides focus once a turn finishes while keeping it visible and sticky during active runs', () => {
    const running = setupReasoningRuntime({
      id: 'm-running-focus',
      role: 'assistant',
      content: '',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Verifying portal views',
        trace: [],
      },
    })
    try {
      expect(running.progressFocus.value).toBe('Verifying portal views')
      expect(running.progressVisible.value).toBe(true)
    } finally {
      running.stop()
    }

    const gapAfterFastTool = setupReasoningRuntime({
      id: 'm-gap',
      role: 'assistant',
      content: '',
      tools: [{ id: 'tc-1', name: 'File events.go', pending: false }],
      streaming: true,
      progress: {
        status: 'running',
        trace: [
          { id: 't-1', kind: 'tool', tool: { id: 'tc-1', name: 'File events.go', pending: false } },
          { id: 'r-2', kind: 'reasoning', content: 'Reading next file', pending: true },
        ],
      },
    })
    try {
      expect(gapAfterFastTool.progressFocus.value).toBe('File events.go')
    } finally {
      gapAfterFastTool.stop()
    }

    const waiting = setupReasoningRuntime({
      id: 'm-wait',
      role: 'assistant',
      content: '',
      tools: [],
      streaming: true,
      progress: {
        status: 'waiting',
        focus: 'Inspecting files',
        trace: [],
      },
    })
    try {
      expect(waiting.progressFocus.value).toBe('')
    } finally {
      waiting.stop()
    }

    const completedNoTrace = setupReasoningRuntime({
      id: 'm-done-no-trace',
      role: 'assistant',
      content: 'All set.',
      tools: [],
      streaming: false,
      progress: {
        status: 'completed',
        durationMS: 150_000,
        focus: 'Verifying portal views',
        trace: [],
      },
    })
    try {
      expect(completedNoTrace.progressFocus.value).toBe('')
      expect(completedNoTrace.progressVisible.value).toBe(false)
    } finally {
      completedNoTrace.stop()
    }

    const multiEdit = setupReasoningRuntime({
      id: 'm-diff',
      role: 'assistant',
      content: 'Edited.',
      tools: [
        { id: 't1', name: 'edit_file', pending: false, diffs: [{ path: 'src/a.ts', additions: 4, deletions: 1 }] },
        { id: 't2', name: 'edit_file', pending: false, diffs: [{ path: 'src/a.ts', additions: 3, deletions: 2 }] },
      ],
      progress: {
        status: 'completed',
        durationMS: 150_000,
        focus: 'Verifying portal views',
        trace: [
          { id: 't-1', kind: 'tool', tool: { id: 't1', name: 'edit_file', pending: false, diffs: [{ path: 'src/a.ts', additions: 4, deletions: 1 }] } },
        ],
      },
    })
    try {
      expect(multiEdit.progressFocus.value).toBe('')
      expect(multiEdit.progressVisible.value).toBe(true)
      expect(multiEdit.editedDiffSummary.value).toEqual({ files: 1, additions: 7, deletions: 3 })
    } finally {
      multiEdit.stop()
    }
  })

  it('expands failed turns by default, marks location/diff tools expandable, and omits plan steps UI', () => {
    expect(chatMessageSource).toContain('const progressExpanded = computed(() => progressChoice.value ?? (stoppedTurn.value || Boolean(failurePhase.value)))')
    expect(chatMessageSource).toContain('expandable: Boolean(outcome || tool.args || tool.result || tool.error || tool.locations?.length || tool.diffs?.length),')
    expect(chatMessageSource).not.toContain('agents-trace-plan')
  })

  it('keeps settled pre-steer segments quiet and preserves pending tools while turnActive is true', () => {
    const settledPreSteer = setupReasoningRuntime({
      id: 'm-pre-steer',
      role: 'assistant',
      content: '',
      tools: [{ id: 'tc-1', name: 'Read ChatMessage', pending: false }],
      streaming: false,
      progress: {
        status: 'completed',
        turnActive: true,
        trace: [
          { id: 't-1', kind: 'tool', tool: { id: 'tc-1', name: 'Read ChatMessage', pending: false } },
          { id: 'r-1', kind: 'reasoning', content: 'Comparing API and harness', pending: true },
        ],
      },
    })
    try {
      expect(settledPreSteer.progressStatus.value).toBe('completed')
      expect(settledPreSteer.progressFocus.value).toBe('')
    } finally {
      settledPreSteer.stop()
    }

    const displayToolSlice = extractSlice(
      /function displayTool\(tool: ToolCall\): ToolCall \{[\s\S]*?\n\}/,
      'displayTool helper',
    )
    const compiled = ts.transpileModule(displayToolSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2022 },
    }).outputText
    const makeDisplayTool = (progress?: ChatMessage['progress']) => new Function(
      'props',
      `${compiled}\nreturn displayTool`,
    )({ message: { progress } }) as (tool: ChatMessage['tools'][number]) => ChatMessage['tools'][number]

    const pendingTool = { id: 'p1', name: 'slow_scan', pending: true }
    expect(makeDisplayTool({ status: 'completed', turnActive: true, trace: [] })(pendingTool)).toBe(pendingTool)
    expect(makeDisplayTool({ status: 'completed', trace: [] })(pendingTool)).toEqual({
      ...pendingTool,
      pending: false,
      outcomeUnknown: true,
    })
  })

  it('folds stopping, reconnecting, and waiting states into progressStatus, progressLabel, progressFocus, and announcements', () => {
    const runningWithFocus: ChatMessage = {
      id: 'm-active',
      role: 'assistant',
      content: '',
      tools: [{ id: 'tc-1', name: 'read_file', title: 'Read ResourceTable.vue', pending: true }],
      streaming: true,
      progress: {
        status: 'running',
        durationMS: 17_000,
        focus: 'Inspecting ResourceTable and worksuite Documents',
        trace: [
          { id: 't-1', kind: 'tool', tool: { id: 'tc-1', name: 'read_file', title: 'Read ResourceTable.vue', pending: true } },
        ],
      },
    }

    // Normal running keeps explicit focus and emits no discrete statusAnnouncement on 1s ticks.
    const normal = setupReasoningRuntime(runningWithFocus)
    try {
      expect(normal.progressStatus.value).toBe('running')
      expect(normal.progressLabel.value).toBeUndefined()
      expect(normal.progressFocus.value).toBe('Inspecting ResourceTable and worksuite Documents')
      expect(normal.progressStatusAnnouncement.value).toBe('')
    } finally {
      normal.stop()
    }

    // Local stopping immediately overrides status, focus (above explicit update_focus/tools), and announcement.
    const localStopping = setupReasoningRuntime(runningWithFocus, { stopping: true, reconnecting: true })
    try {
      expect(localStopping.progressStatus.value).toBe('stopping')
      expect(localStopping.progressLabel.value).toBeUndefined()
      expect(localStopping.progressFocus.value).toBe('Stopping…')
      expect(localStopping.progressStatusAnnouncement.value).toBe('Stopping…')
    } finally {
      localStopping.stop()
    }

    // Server cancelRequested (status === 'stopping') also overrides explicit focus.
    const serverStopping = setupReasoningRuntime({
      ...runningWithFocus,
      progress: { ...runningWithFocus.progress!, status: 'stopping' },
    })
    try {
      expect(serverStopping.progressStatus.value).toBe('stopping')
      expect(serverStopping.progressFocus.value).toBe('Stopping…')
      expect(serverStopping.progressStatusAnnouncement.value).toBe('Stopping…')
    } finally {
      serverStopping.stop()
    }

    // Mid-turn SSE reconnecting keeps running header while overriding focus to Reconnecting….
    const reconnecting = setupReasoningRuntime(runningWithFocus, { reconnecting: true })
    try {
      expect(reconnecting.progressStatus.value).toBe('running')
      expect(reconnecting.progressLabel.value).toBeUndefined()
      expect(reconnecting.progressFocus.value).toBe('Reconnecting…')
      expect(reconnecting.progressStatusAnnouncement.value).toBe('Reconnecting…')
    } finally {
      reconnecting.stop()
    }

    // Waiting turns surface the waiting reason in progressLabel with empty focus line.
    const waitingApproval = setupReasoningRuntime({
      ...runningWithFocus,
      progress: { ...runningWithFocus.progress!, status: 'waiting' },
    }, { waitingOn: 'approval', reconnecting: true })
    try {
      expect(waitingApproval.progressStatus.value).toBe('waiting')
      expect(waitingApproval.progressLabel.value).toBe('Waiting for approval')
      expect(waitingApproval.progressFocus.value).toBe('')
      expect(waitingApproval.progressStatusAnnouncement.value).toBe('Waiting for approval')
    } finally {
      waitingApproval.stop()
    }

    const waitingQuestionProp = setupReasoningRuntime({
      ...runningWithFocus,
      progress: { ...runningWithFocus.progress!, status: 'waiting' },
    }, { waitingOn: 'question' })
    try {
      expect(waitingQuestionProp.progressLabel.value).toBe('Waiting for your answer')
      expect(waitingQuestionProp.progressFocus.value).toBe('')
      expect(waitingQuestionProp.progressStatusAnnouncement.value).toBe('Waiting for your answer')
    } finally {
      waitingQuestionProp.stop()
    }

    // Question reason is also inferred from message.approval when waitingOn prop is omitted.
    const waitingQuestionInferred = setupReasoningRuntime({
      ...runningWithFocus,
      approval: { turnID: 't-1', inboxID: 'req-1', kind: 'question', question: 'Proceed?', tool: '', args: '' },
      progress: { ...runningWithFocus.progress!, status: 'waiting' },
    })
    try {
      expect(waitingQuestionInferred.progressLabel.value).toBe('Waiting for your answer')
      expect(waitingQuestionInferred.progressFocus.value).toBe('')
      expect(waitingQuestionInferred.progressStatusAnnouncement.value).toBe('Waiting for your answer')
    } finally {
      waitingQuestionInferred.stop()
    }

    // Completed historical messages are unaffected by stopping/reconnecting/waitingOn overrides.
    const completed = setupReasoningRuntime({
      id: 'm-old',
      role: 'assistant',
      content: 'Done.',
      tools: [],
      streaming: false,
      progress: { status: 'completed', durationMS: 5_000, trace: [] },
    }, { stopping: true, reconnecting: true, waitingOn: 'question' })
    try {
      expect(completed.progressStatus.value).toBe('completed')
      expect(completed.progressLabel.value).toBeUndefined()
      expect(completed.progressFocus.value).toBe('')
      expect(completed.progressStatusAnnouncement.value).toBe('')
    } finally {
      completed.stop()
    }

    // Avoid nested polite status-announcement inside an already-live message root.
    expect(chatMessageSource).toContain(':status-announcement="announce ? \'\' : progressStatusAnnouncement"')
  })

  it('derives subagent-aware waiting focus and moves active focus to the trailing line when body or subagents exist', () => {
    const singleSub = setupReasoningRuntime({
      id: 'm-sub-single',
      role: 'assistant',
      content: 'Waiting on Wave 1 now.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        durationMS: 167_000,
        focus: 'Scaffolding addons/notebook',
        focusBeforeSubagents: true,
        trace: [
          {
            id: 'sa-1',
            kind: 'subagent',
            subagent: {
              itemID: 'sa-1',
              seq: 2,
              id: 'sub-1',
              role: 'Vue 3 Portal Engineer',
              status: 'running',
              steps: [
                { id: 't1', kind: 'tool', name: 'edit_file', args: JSON.stringify({ path: 'src/NotebookView.vue' }), status: 'in_progress' },
              ],
            },
          },
        ],
      },
    })
    try {
      expect(singleSub.progressFocus.value).toBe('Waiting on Vue 3 Portal Engineer · Editing NotebookView.vue')
      expect(singleSub.showTrailingFocus.value).toBe(true)
      expect(singleSub.trailingTimerLabel.value).toBe('running for 167s')
    } finally {
      singleSub.stop()
    }

    const multiSub = setupReasoningRuntime({
      id: 'm-sub-multi',
      role: 'assistant',
      content: 'Wave 1 progress update.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Waiting on 2 subagents',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'DAG Engineer', status: 'running', steps: [] } },
          { id: 'sa-2', kind: 'subagent', subagent: { itemID: 'sa-2', seq: 3, id: 'sub-2', role: 'Portal Engineer', status: 'running', steps: [] } },
          { id: 'sa-3', kind: 'subagent', subagent: { itemID: 'sa-3', seq: 4, id: 'sub-3', role: 'Sandbox Engineer', status: 'completed', steps: [] } },
        ],
      },
    })
    try {
      expect(multiSub.progressFocus.value).toBe('Waiting on 2 subagents · DAG Engineer, Portal Engineer')
      expect(multiSub.showTrailingFocus.value).toBe(true)
    } finally {
      multiSub.stop()
    }

    // Explicit post-subagent focus is preserved verbatim.
    const explicitFresh = setupReasoningRuntime({
      id: 'm-sub-fresh',
      role: 'assistant',
      content: 'Still watching.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Reviewing Wave 1 outputs',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] } },
        ],
      },
    })
    try {
      expect(explicitFresh.progressFocus.value).toBe('Reviewing Wave 1 outputs')
      expect(explicitFresh.showTrailingFocus.value).toBe(true)
    } finally {
      explicitFresh.stop()
    }

    // Active turn with no body/subagents keeps focus at the top header.
    const noBody = setupReasoningRuntime({
      id: 'm-no-body',
      role: 'assistant',
      content: '',
      tools: [],
      streaming: true,
      progress: { status: 'running', focus: 'Inspecting files', trace: [] },
    })
    try {
      expect(noBody.showTrailingFocus.value).toBe(false)
    } finally {
      noBody.stop()
    }

    // Waiting and completed turns never show trailing focus.
    const waiting = setupReasoningRuntime({
      id: 'm-sub-wait',
      role: 'assistant',
      content: 'Need approval.',
      tools: [],
      streaming: true,
      progress: { status: 'waiting', focus: 'Waiting on Portal Engineer', trace: [] },
    }, { waitingOn: 'approval' })
    try {
      expect(waiting.showTrailingFocus.value).toBe(false)
    } finally {
      waiting.stop()
    }

    const done = setupReasoningRuntime({
      id: 'm-sub-done',
      role: 'assistant',
      content: 'All done.',
      tools: [],
      streaming: false,
      progress: { status: 'completed', durationMS: 5_000, trace: [] },
    })
    try {
      expect(done.showTrailingFocus.value).toBe(false)
    } finally {
      done.stop()
    }

    // Stopping and reconnecting overrides win and move to the trailing line when body exists.
    const stopping = setupReasoningRuntime({
      id: 'm-sub-stop',
      role: 'assistant',
      content: 'Wave 1 launched.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] } },
        ],
      },
    }, { stopping: true })
    try {
      expect(stopping.progressFocus.value).toBe('Stopping…')
      expect(stopping.showTrailingFocus.value).toBe(true)
    } finally {
      stopping.stop()
    }

    const reconnecting = setupReasoningRuntime({
      id: 'm-sub-recon',
      role: 'assistant',
      content: 'Wave 1 launched.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] } },
        ],
      },
    }, { reconnecting: true })
    try {
      expect(reconnecting.progressFocus.value).toBe('Reconnecting…')
      expect(reconnecting.showTrailingFocus.value).toBe(true)
    } finally {
      reconnecting.stop()
    }

    // Stale focusBeforeSubagents never flickers back when a parent tool runs.
    const staleWithTool = setupReasoningRuntime({
      id: 'm-sub-stale-tool',
      role: 'assistant',
      content: 'Wave 1 running.',
      tools: [{ id: 'tc-1', name: 'read_file', kind: 'read', args: JSON.stringify({ path: 'pkg/foo.go' }), pending: true }],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Scaffolding addons/notebook',
        focusBeforeSubagents: true,
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] } },
          { id: 't-1', kind: 'tool', tool: { id: 'tc-1', name: 'read_file', kind: 'read', args: JSON.stringify({ path: 'pkg/foo.go' }), pending: true } },
        ],
      },
    })
    try {
      expect(staleWithTool.progressFocus.value).toBe('Reading foo.go')
    } finally {
      staleWithTool.stop()
    }

    // Active visible parent reasoning takes priority over subagent focus when showThinking is on.
    const thinkingWithSub = setupReasoningRuntime({
      id: 'm-sub-reasoning',
      role: 'assistant',
      content: 'Wave 1 running.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Scaffolding addons/notebook',
        focusBeforeSubagents: true,
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] } },
          { id: 'r-1', kind: 'reasoning', content: 'Reviewing subagent output shape', pending: true },
        ],
      },
    }, { showThinkingProp: true })
    try {
      expect(thinkingWithSub.progressFocus.value).toBe('Reviewing subagent output shape')
    } finally {
      thinkingWithSub.stop()
    }

    // After all subagents finish, leftover synthetic "Waiting on …" focus is suppressed.
    const settledSingleSynthetic = setupReasoningRuntime({
      id: 'm-sub-settled-single',
      role: 'assistant',
      content: 'All subagents completed; summarizing results.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Waiting on Vue 3 Portal Engineer',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Vue 3 Portal Engineer', status: 'completed', steps: [] } },
        ],
      },
    })
    try {
      expect(settledSingleSynthetic.progressFocus.value).toBe('')
      expect(settledSingleSynthetic.showTrailingFocus.value).toBe(false)
    } finally {
      settledSingleSynthetic.stop()
    }

    const settledPluralSyntheticWithTool = setupReasoningRuntime({
      id: 'm-sub-settled-plural',
      role: 'assistant',
      content: 'All subagents completed; running final check.',
      tools: [{ id: 'tc-final', name: 'read_file', kind: 'read', args: JSON.stringify({ path: 'pkg/final.go' }), pending: true }],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Waiting on 2 subagents · DAG Engineer, Portal Engineer',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'DAG Engineer', status: 'completed', steps: [] } },
          { id: 'sa-2', kind: 'subagent', subagent: { itemID: 'sa-2', seq: 3, id: 'sub-2', role: 'Portal Engineer', status: 'completed', steps: [] } },
          { id: 't-final', kind: 'tool', tool: { id: 'tc-final', name: 'read_file', kind: 'read', args: JSON.stringify({ path: 'pkg/final.go' }), pending: true } },
        ],
      },
    })
    try {
      expect(settledPluralSyntheticWithTool.progressFocus.value).toBe('Reading final.go')
    } finally {
      settledPluralSyntheticWithTool.stop()
    }

    // Legitimate post-subagent explicit focus like "Waiting on CI approval" is preserved.
    const settledLegitWait = setupReasoningRuntime({
      id: 'm-sub-settled-legit',
      role: 'assistant',
      content: 'Subagents done; opened PR.',
      tools: [],
      streaming: true,
      progress: {
        status: 'running',
        focus: 'Waiting on CI approval',
        trace: [
          { id: 'sa-1', kind: 'subagent', subagent: { itemID: 'sa-1', seq: 2, id: 'sub-1', role: 'Vue 3 Portal Engineer', status: 'completed', steps: [] } },
        ],
      },
    })
    try {
      expect(settledLegitWait.progressFocus.value).toBe('Waiting on CI approval')
    } finally {
      settledLegitWait.stop()
    }

    expect(chatMessageSource).toContain('data-testid="trailing-turn-focus"')
    expect(chatMessageSource).toContain(':quiet="showTrailingFocus"')
    expect(chatMessageSource).toContain(":focus=\"showTrailingFocus ? '' : progressFocus\"")
    expect(chatMessageSource).toContain("anchor.querySelector('.k-ai-turn-progress__header') ?? anchor")
    expect(chatMessageSource).toContain('entry.boundingClientRect.height > 0')
  })
})
