import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AITypingIndicator from '@portal/agentkit/AITypingIndicator.vue'
import {
  TYPING_DEBOUNCE_MS,
  TYPING_EXPIRY_MS,
  TYPING_REFRESH_MS,
  createRemoteTypingTracker,
  createTypingBroadcastController,
  type TypingFocusPayload,
} from './typingPresence'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }

describe('AITypingIndicator', () => {
  async function renderIndicator(names: readonly string[]): Promise<string> {
    const app = createSSRApp(AITypingIndicator, { names })
    return renderToString(app)
  }

  it('keeps the sr-only live region mounted without an article when no typists are active', async () => {
    const html = await renderIndicator([])
    expect(html).not.toContain('<article')
    expect(html).toContain('class="k-ai-sr-only" role="status" aria-live="polite" aria-atomic="true"')
  })

  it('renders exact neutral bubble with 3 dots and plain name metadata', async () => {
    const single = await renderIndicator(['Alex Chen'])
    expect(single).toContain('class="k-ai-sr-only" role="status" aria-live="polite" aria-atomic="true">Alex Chen is typing</span>')
    expect(single).toContain('class="k-ai-message k-ai-message--user k-ai-typing-entry" aria-hidden="true"')
    expect((single.match(/<span><\/span>/g) ?? [])).toHaveLength(3)
    expect(single).toContain('class="k-ai-message-metadata k-ai-message-author">Alex Chen</span>')

    const two = await renderIndicator(['Alex Chen', 'Sam Rivera'])
    expect(two).toContain('>Alex Chen and Sam Rivera are typing</span>')
    expect(two).toContain('>Alex Chen, Sam Rivera</span>')

    const three = await renderIndicator(['Alex Chen', 'Sam Rivera', 'Jordan Lee'])
    expect(three).toContain('>Alex Chen, Sam Rivera and 1 more are typing</span>')
    expect(three).toContain('>Alex Chen, Sam Rivera +1</span>')
  })
})

describe('createTypingBroadcastController', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-30T18:00:00.000Z'))
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('applies a 200ms leading debounce, refreshes every 3.5s while editing, and clears on empty/blur/send', () => {
    const events: Array<TypingFocusPayload | null> = []
    let active = true
    const ctrl = createTypingBroadcastController({
      isActive: () => active,
      pushFocus: (focus) => events.push(focus),
    })

    // First keystroke starts the 200ms leading debounce; subsequent edits do not push it back.
    ctrl.onDraftChange('h')
    vi.advanceTimersByTime(100)
    ctrl.onDraftChange('he')
    expect(events).toHaveLength(0)

    vi.advanceTimersByTime(TYPING_DEBOUNCE_MS - 100)
    expect(events).toHaveLength(1)
    expect(events[0]?.typing).toBe(true)
    const firstAt = events[0]?.at ?? 0

    // Continued editing triggers a periodic refresh at 3.5s with a strictly newer `at`.
    vi.advanceTimersByTime(2_000)
    ctrl.onDraftChange('hello')
    vi.advanceTimersByTime(TYPING_REFRESH_MS - 2_000)
    expect(events).toHaveLength(2)
    expect(events[1]?.typing).toBe(true)
    expect((events[1]?.at ?? 0)).toBeGreaterThan(firstAt)

    // Clearing the draft immediately pushes null.
    ctrl.onDraftChange('   ')
    expect(events).toHaveLength(3)
    expect(events[2]).toBeNull()

    // clearNow immediately clears active typing (blur / send / session change).
    ctrl.onDraftChange('again')
    vi.advanceTimersByTime(TYPING_DEBOUNCE_MS)
    expect(events).toHaveLength(4)
    ctrl.clearNow()
    expect(events).toHaveLength(5)
    expect(events[4]).toBeNull()

    // Idle draft stops refreshing once idleStopMs (6s) passes without edits.
    ctrl.onDraftChange('paused')
    vi.advanceTimersByTime(TYPING_DEBOUNCE_MS)
    expect(events).toHaveLength(6)
    vi.advanceTimersByTime(TYPING_REFRESH_MS)
    expect(events).toHaveLength(7)
    expect(events[6]?.typing).toBe(true)
    vi.advanceTimersByTime(TYPING_REFRESH_MS)
    expect(events).toHaveLength(8)
    expect(events[7]).toBeNull()

    // Private thread suppresses typing broadcasts.
    active = false
    ctrl.onDraftChange('private message')
    vi.advanceTimersByTime(TYPING_DEBOUNCE_MS)
    expect(events).toHaveLength(8)

    ctrl.dispose()
  })

  it('tracks 6s remote expiry cleanly across ±30s clock skew without leaving stuck typists', () => {
    const tracker = createRemoteTypingTracker({ expiryMs: TYPING_EXPIRY_MS })
    const t0 = Date.now()
    const peer = {
      peerId: 'remote-1',
      actor: 'sam@example.com',
      displayName: 'Sam Rivera',
      focus: { typing: true },
      updatedAt: new Date(t0 - 30_000).toISOString(),
      isLive: true,
    }

    expect(tracker.compute([peer]).names).toEqual(['Sam Rivera'])
    vi.advanceTimersByTime(TYPING_EXPIRY_MS - 1)
    expect(tracker.compute([peer]).names).toEqual(['Sam Rivera'])
    vi.advanceTimersByTime(1)
    expect(tracker.compute([peer]).names).toEqual([])

    const offsetTracker = createRemoteTypingTracker({
      expiryMs: TYPING_EXPIRY_MS,
      getClockOffsetMs: () => 30_000,
    })
    const now = Date.now()
    const behindPeer = {
      peerId: 'remote-2',
      actor: 'jordan@example.com',
      displayName: 'Jordan Lee',
      focus: { typing: true },
      updatedAt: new Date(now + 30_000).toISOString(),
    }
    expect(offsetTracker.compute([behindPeer]).names).toEqual(['Jordan Lee'])
    vi.advanceTimersByTime(TYPING_EXPIRY_MS)
    expect(offsetTracker.compute([behindPeer]).names).toEqual([])
  })
})

describe('Agents Portal presence wiring', () => {

  it('wires PresenceStack and AITypingIndicator with zero-slop discipline', () => {
    const api = readFileSync(new URL('../api.ts', import.meta.url), 'utf8')
    expect(api).toContain("presenceStreamUrl = (agent: string): string =>")
    expect(api).toContain("this.kube.verbPath(R.agents, agent, 'presence-stream')")
    expect(api).toContain("presenceUrl = (agent: string): string =>")
    expect(api).toContain("this.kube.verbPath(R.agents, agent, 'presence')")

    const chat = readFileSync(new URL('../views/AgentChat.vue', import.meta.url), 'utf8')
    expect(chat).toContain("activeSessionVisibility.value !== 'shared'")
    expect(chat).toContain('useResourcePresence<TypingFocusPayload>')
    expect(chat).toContain('heading="Also viewing"')
    expect(chat).toContain('hide-when-empty')
    expect(chat).toContain(':max-visible="mobileViewport ? 2 : 3"')
    expect(chat).toContain(':touch-target="mobileViewport"')
    expect(chat).toContain('<AITypingIndicator :names="activeTypistNames" />')
    expect(chat).toContain('@focusout="onComposerFocusOut"')
    expect(chat).toContain("emit('presence-state', payload)")
    expect(chat).toContain('rbacIdentity: current.rbacIdentity')
    expect(chat).toContain('directory.displayNameFor(actor, fallback)')
    expect(chat).toContain('@update:model-value="onComposerDraftUpdate"')
    expect(chat).not.toMatch(/watch\(draft,\s*\(?nextDraft\)?\s*=>\s*\{[\s\S]*?typingController\.onDraftChange/)
    expect(chat).toContain('if (!props.presenceActive) return \'\'')
    expect(chat).toContain("if (props.sideQuestion && props.sideQuestionVisibility === 'shared') return 'shared'")
    expect(chat).toContain("document.addEventListener('visibilitychange', onDocumentVisibilityChange)")
    expect(chat).toContain("window.addEventListener('offline', clearTypingNow)")
    expect(chat).toContain("window.addEventListener('pagehide', clearTypingNow)")
    expect(chat).toContain('activeTypistState.value.activeActorKeys.has(normalizeActorKey(peer.actor) || peer.peerId)')

    const overlay = readFileSync(new URL('../views/AgentOverlay.vue', import.meta.url), 'utf8')
    expect(overlay).toContain('@presence-state="overlayPresence = $event"')
    expect(overlay).toContain(':presence-active="overlay?.open !== false && !chatsOpen"')
    expect(overlay).toContain('heading="Also viewing"')
    expect(overlay).toContain(':max-visible="2"')

    const workspace = readFileSync(new URL('../views/ThreadsWorkspace.vue', import.meta.url), 'utf8')
    expect(workspace).toContain('@presence-state="setSideQuestionPresence(tab.id, $event)"')
    expect(workspace).toContain('if (!workbench.value.tabs.some(t => t.id === tabID)) return')
    expect(workspace).toContain('applyExternalSessionUpdate?.(promoted)')
    expect(workspace).toContain(':presence-active="workbenchVisible && workbenchTab === tab.id"')
    expect(workspace).toContain('heading="Also viewing"')
    expect(workspace).toContain(':max-visible="2"')
  })
})
