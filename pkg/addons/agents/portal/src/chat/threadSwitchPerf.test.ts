import ts from 'typescript'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const { sanitizeSpy } = vi.hoisted(() => ({
  sanitizeSpy: vi.fn((html: string) => html),
}))
vi.mock('dompurify', () => ({ default: { addHook: () => {}, sanitize: sanitizeSpy } }))

import { clearSanitizedMarkdownCacheForTest, renderAssistantReply, sanitizedMarkdown } from '@portal/agentkit/markdown'
import aiTurnProgressSource from '@portal/agentkit/AITurnProgress.vue?raw'
import aiTranscriptActivitySource from '@portal/agentkit/AITranscriptActivity.vue?raw'
import aiConversationTurnSource from '@portal/agentkit/AIConversationTurn.vue?raw'
import chatMessageSource from '../views/ChatMessage.vue?raw'
import agentChatSource from '../views/AgentChat.vue?raw'
import threadRailItemSource from '../components/ThreadRailItem.vue?raw'
import threadsWorkspaceSource from '../views/ThreadsWorkspace.vue?raw'

const resolveDetailsSlice = aiTurnProgressSource.match(
  /function resolveDetailsSlotState\(\)[\s\S]*?(?=\nconst generatedProgressRegionID)/,
)?.[0] ?? ''
const compiledResolveDetails = ts.transpileModule(resolveDetailsSlice, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

describe('thread switch performance optimizations', () => {
  beforeEach(() => {
    clearSanitizedMarkdownCacheForTest()
    sanitizeSpy.mockClear()
  })

  it('hits the markdown LRU cache when DOMParser is available and isolates subagentTargets', () => {
    const prevDOMParser = (globalThis as { DOMParser?: unknown }).DOMParser
    ;(globalThis as { DOMParser?: unknown }).DOMParser = class MockDOMParser {
      parseFromString(html: string) {
        return {
          body: {
            innerHTML: html.replace(/^<body>|<\/body>$/g, ''),
            querySelectorAll: () => [],
          },
        }
      }
    }
    try {
      const sample = 'Hello **world**'
      const first = sanitizedMarkdown(sample)
      const second = sanitizedMarkdown(sample)
      expect(second).toBe(first)
      expect(first).toContain('<strong>world</strong>')
      expect(sanitizeSpy).toHaveBeenCalledTimes(1)

      sanitizeSpy.mockClear()
      const withTarget = renderAssistantReply(
        'See [sub](conversation://worker-1)',
        undefined,
        new Map([['worker-1', 'subagent-1']]),
      )
      const withTargetAgain = renderAssistantReply(
        'See [sub](conversation://worker-1)',
        undefined,
        new Map([['worker-1', 'subagent-1']]),
      )
      const withoutTarget = renderAssistantReply(
        'See [sub](conversation://worker-1)',
        undefined,
        new Map(),
      )
      expect(withTargetAgain.html).toBe(withTarget.html)
      expect(withTarget.html).not.toBe(withoutTarget.html)
      expect(sanitizeSpy).toHaveBeenCalledTimes(2)
    } finally {
      if (prevDOMParser === undefined) delete (globalThis as { DOMParser?: unknown }).DOMParser
      else (globalThis as { DOMParser?: unknown }).DOMParser = prevDOMParser
    }
  })

  it('skips calling details slot inside AITurnProgress when hasDetails hint is provided', () => {
    const detailsSlot = vi.fn(() => [{ type: 'div' }])
    const evalState = (hasDetails: boolean | undefined, expanded: boolean) =>
      new Function(
        'props', 'slots', 'hasRenderableSlot',
        `${compiledResolveDetails}\nreturn resolveDetailsSlotState()`,
      )(
        { hasDetails, expanded },
        { details: detailsSlot },
        (name: string) => Boolean(name === 'details' && detailsSlot()),
      ) as { hasDetails: boolean; slotName: 'details' | 'default' | undefined }

    expect(evalState(true, false)).toEqual({ hasDetails: true, slotName: undefined })
    expect(detailsSlot).toHaveBeenCalledTimes(0)

    expect(evalState(false, true)).toEqual({ hasDetails: false, slotName: undefined })
    expect(detailsSlot).toHaveBeenCalledTimes(0)

    expect(evalState(true, true)).toEqual({ hasDetails: true, slotName: 'details' })
    expect(detailsSlot).toHaveBeenCalledTimes(0)

    expect(evalState(undefined, false)).toEqual({ hasDetails: true, slotName: 'details' })
    expect(detailsSlot).toHaveBeenCalledTimes(1)
  })

  it('lazily mounts collapsed turn traces, deduplicates slots, and wires cache/prefetch/optimistic highlight', () => {
    expect(aiTurnProgressSource).toContain('v-if="expanded && slotState.hasDetails"')
    expect(aiTurnProgressSource).not.toContain('v-show="expanded"')
    expect(aiTranscriptActivitySource).toContain('v-if="single || open"')
    expect(aiTranscriptActivitySource).not.toContain('v-show="single || open"')
    expect(aiConversationTurnSource).toContain('renderableSlot(name: string)')
    expect(chatMessageSource).toContain(':has-details="hasProgressDetails"')
    expect(chatMessageSource).not.toContain('agents-trace-plan')
    expect(chatMessageSource).toContain("{ flush: 'post' }")
    expect(chatMessageSource).not.toContain('onUpdated(wireCopyActions)')

    expect(agentChatSource).toContain('const COLD_SKELETON_DELAY_MS = 120')
    expect(agentChatSource).toContain('const SNAPSHOT_LIMIT = THREAD_SNAPSHOT_LIMIT')
    expect(agentChatSource).toContain('syncThreadCacheUser(next)')
    expect(agentChatSource).toContain('takeOrJoinPrefetch(api.cluster, name, id, controller.signal)')
    expect(agentChatSource).toContain('cached.prefetchedSnapshot')
    expect(agentChatSource).toContain('hydrateSnapshotMetadata(api, name, id, pendingSnapshot, { prefetched: true, resolvedSession: cached.state.session })')
    expect(agentChatSource).toContain('seedSeenSetsFromState(state, opts)')
    expect(agentChatSource).not.toContain('eagerState = cached.state')
    expect(agentChatSource).toContain('behindBy <= MAX_SSE_CATCHUP_EVENTS')
    expect(agentChatSource).toContain('watch([() => props.name, usageProviderNamesKey]')
    expect(agentChatSource).toContain('authority.api.listAttachments(name, scope, controller.signal)')

    expect(threadRailItemSource).toContain('PREFETCH_HOVER_DWELL_MS = 120')
    expect(threadRailItemSource).toContain('@pointerdown="onSelectPointerDown"')
    expect(threadsWorkspaceSource).toContain('syncThreadCacheUser(next)')
    expect(threadsWorkspaceSource).toContain('cancelPendingPrefetchesForCluster(')
    expect(threadsWorkspaceSource).toContain('const railActiveAgent = computed(() => optimisticSelection.value?.agent ?? activeAgent.value)')
    expect(threadsWorkspaceSource).toContain('return railActiveSessionID.value === entry.session.id && railActiveAgent.value === entry.agentName')
    expect(threadsWorkspaceSource).toContain('prefetchThreadSnapshot(props.api, entry.agentName, entry.session.id, THREAD_SNAPSHOT_LIMIT)')
    expect(threadsWorkspaceSource).toContain('const rawGroupedActive = computed')
  })
})
