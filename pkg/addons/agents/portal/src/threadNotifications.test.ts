import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  isNotificationAudioSupported,
  notificationChimeNotes,
  playThreadNotificationSound,
  primeNotificationAudio,
  readNotificationSoundEnabled,
  resetNotificationAudioContextForTest,
  shouldPlayThreadNotificationSound,
  threadNotificationDedupeKey,
  writeNotificationSoundEnabled,
  type ThreadNotificationEvent,
} from './threadNotifications'

interface MockAudioRecorder {
  frequencies: number[]
  linearTargets: number[]
  expTargets: number[]
  started: number
  stopped: number
  resumed: number
  oscDisconnected: number
  gainDisconnected: number
  triggerAllEnded: () => void
}

function makeMockAudioContext(state: AudioContextState = 'running'): {
  ctx: AudioContext
  rec: MockAudioRecorder
} {
  const onEndedCallbacks: Array<(() => void) | null | undefined> = []
  const rec: MockAudioRecorder = {
    frequencies: [],
    linearTargets: [],
    expTargets: [],
    started: 0,
    stopped: 0,
    resumed: 0,
    oscDisconnected: 0,
    gainDisconnected: 0,
    triggerAllEnded: () => {
      for (const cb of onEndedCallbacks) {
        cb?.()
      }
    },
  }
  const ctx = {
    state,
    currentTime: 10,
    destination: {},
    resume: vi.fn(async () => {
      rec.resumed += 1
      ;(ctx as { state: AudioContextState }).state = 'running'
    }),
    createOscillator: vi.fn(() => {
      const osc = {
        type: 'sine',
        onended: null as (() => void) | null,
        frequency: {
          setValueAtTime: (freq: number) => {
            rec.frequencies.push(freq)
          },
        },
        connect: vi.fn(),
        disconnect: vi.fn(() => { rec.oscDisconnected += 1 }),
        start: vi.fn(() => {
          rec.started += 1
          onEndedCallbacks.push(osc.onended)
        }),
        stop: vi.fn(() => { rec.stopped += 1 }),
      }
      return osc
    }),
    createGain: vi.fn(() => ({
      gain: {
        setValueAtTime: vi.fn(),
        linearRampToValueAtTime: (val: number) => { rec.linearTargets.push(val) },
        exponentialRampToValueAtTime: (val: number) => { rec.expTargets.push(val) },
      },
      connect: vi.fn(),
      disconnect: vi.fn(() => { rec.gainDisconnected += 1 }),
    })),
  }
  return { ctx: ctx as unknown as AudioContext, rec }
}

describe('threadNotifications', () => {
  const storeMap = new Map<string, string>()
  const hadStorage = 'localStorage' in globalThis
  const origStorage = (globalThis as { localStorage?: unknown }).localStorage

  beforeEach(() => {
    storeMap.clear()
    resetNotificationAudioContextForTest()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: (k: string) => storeMap.get(k) ?? null,
        setItem: (k: string, v: string) => { storeMap.set(k, v) },
        removeItem: (k: string) => { storeMap.delete(k) },
      },
      configurable: true,
    })
  })

  afterEach(() => {
    resetNotificationAudioContextForTest()
    if (!hadStorage) {
      delete (globalThis as { localStorage?: unknown }).localStorage
    } else {
      Object.defineProperty(globalThis, 'localStorage', { value: origStorage, configurable: true })
    }
  })

  it('defaults to muted and persists notification sound preference to localStorage', () => {
    expect(readNotificationSoundEnabled()).toBe(false)
    writeNotificationSoundEnabled(true)
    expect(readNotificationSoundEnabled()).toBe(true)
    writeNotificationSoundEnabled(false)
    expect(readNotificationSoundEnabled()).toBe(false)
  })

  it('detects Web Audio API support and primes suspended audio contexts', () => {
    expect(isNotificationAudioSupported({})).toBe(false)
    expect(isNotificationAudioSupported({ AudioContext: function Fake() {} as unknown as typeof AudioContext })).toBe(true)
    expect(isNotificationAudioSupported({ webkitAudioContext: function Fake() {} as unknown as typeof AudioContext })).toBe(true)

    const { ctx, rec } = makeMockAudioContext('suspended')
    const FakeCtor = vi.fn(() => ctx) as unknown as typeof AudioContext
    expect(primeNotificationAudio({ AudioContext: FakeCtor })).toBe(true)
    expect(rec.resumed).toBe(1)
  })

  it('suppresses sound on active focused thread and plays when unfocused or backgrounded', () => {
    const activeEvent: ThreadNotificationEvent = {
      agentName: 'workspace-assistant',
      sessionId: 's-1',
      turnId: 't-1',
      kind: 'completed',
    }
    const backgroundEvent: ThreadNotificationEvent = {
      agentName: 'workspace-assistant',
      sessionId: 's-2',
      turnId: 't-2',
      kind: 'completed',
    }
    const sideEvent: ThreadNotificationEvent = {
      agentName: 'workspace-assistant',
      sessionId: 'sq-1',
      turnId: 't-3',
      kind: 'completed',
      sideQuestion: true,
    }

    expect(shouldPlayThreadNotificationSound({
      enabled: false,
      documentHidden: true,
      documentHasFocus: false,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      event: activeEvent,
    })).toBe(false)

    // Suppressed when focused directly on the active thread.
    expect(shouldPlayThreadNotificationSound({
      enabled: true,
      documentHidden: false,
      documentHasFocus: true,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      event: activeEvent,
    })).toBe(false)

    // Plays when tab is hidden or window lacks focus.
    expect(shouldPlayThreadNotificationSound({
      enabled: true,
      documentHidden: true,
      documentHasFocus: true,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      event: activeEvent,
    })).toBe(true)
    expect(shouldPlayThreadNotificationSound({
      enabled: true,
      documentHidden: false,
      documentHasFocus: false,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      event: activeEvent,
    })).toBe(true)

    // Plays when another background thread finishes while viewing s-1.
    expect(shouldPlayThreadNotificationSound({
      enabled: true,
      documentHidden: false,
      documentHasFocus: true,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      event: backgroundEvent,
    })).toBe(true)

    // Side questions suppress only while that side-question tab is open & focused.
    expect(shouldPlayThreadNotificationSound({
      enabled: true,
      documentHidden: false,
      documentHasFocus: true,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      activeSideQuestionOpen: true,
      event: sideEvent,
    })).toBe(false)
    expect(shouldPlayThreadNotificationSound({
      enabled: true,
      documentHidden: false,
      documentHasFocus: true,
      activeAgent: 'workspace-assistant',
      activeSessionId: 's-1',
      activeSideQuestionOpen: false,
      event: sideEvent,
    })).toBe(true)
  })

  it('synthesizes distinct chimes for completed, approval/question, and failed, including suspended resume', async () => {
    expect(notificationChimeNotes('completed').map(n => n.frequency)).toEqual([523.25, 783.99])
    expect(notificationChimeNotes('approval').map(n => n.frequency)).toEqual([659.25, 880.0])
    expect(notificationChimeNotes('question').map(n => n.frequency)).toEqual([659.25, 880.0])
    expect(notificationChimeNotes('failed').map(n => n.frequency)).toEqual([329.63, 261.63])

    expect(threadNotificationDedupeKey({
      agentName: 'a',
      sessionId: 's',
      turnId: 't',
      requestId: 'r',
      kind: 'approval',
    })).toBe('a:s:approval:r')

    const { ctx: runningCtx, rec: runningRec } = makeMockAudioContext('running')
    expect(playThreadNotificationSound('completed', runningCtx)).toBe(true)
    // 2 notes * (fundamental + 2nd harmonic) = 4 oscillators
    expect(runningRec.frequencies).toEqual([523.25, 1046.5, 783.99, 1567.98])
    expect(runningRec.started).toBe(4)
    expect(runningRec.stopped).toBe(4)
    expect(runningRec.expTargets.every(v => v > 0)).toBe(true)

    const { ctx: suspendedCtx, rec: suspendedRec } = makeMockAudioContext('suspended')
    expect(playThreadNotificationSound('approval', suspendedCtx)).toBe(true)
    expect(suspendedRec.resumed).toBe(1)
    await Promise.resolve()
    expect(suspendedRec.frequencies).toEqual([659.25, 1318.5, 880, 1760])
    expect(suspendedRec.started).toBe(4)

    // Disconnecting nodes on ended avoids leaking Web Audio nodes.
    runningRec.triggerAllEnded()
    expect(runningRec.oscDisconnected).toBe(4)
    expect(runningRec.gainDisconnected).toBe(4)

    // Closed contexts are rejected upfront without scheduling oscillators.
    const { ctx: closedCtx, rec: closedRec } = makeMockAudioContext('closed')
    expect(playThreadNotificationSound('completed', closedCtx)).toBe(false)
    expect(closedRec.started).toBe(0)

    // Suspended resume that resolves after the 1500ms staleness window drops the stale chime.
    const nowSpy = vi.spyOn(Date, 'now')
    try {
      let resolveResume!: () => void
      const { ctx: staleCtx, rec: staleRec } = makeMockAudioContext('suspended')
      staleCtx.resume = vi.fn(() => new Promise<void>(resolve => {
        resolveResume = () => {
          ;(staleCtx as { state: AudioContextState }).state = 'running'
          resolve()
        }
      }))
      nowSpy.mockReturnValue(10_000)
      expect(playThreadNotificationSound('completed', staleCtx)).toBe(true)
      nowSpy.mockReturnValue(12_000)
      resolveResume()
      await Promise.resolve()
      await Promise.resolve()
      expect(staleRec.started).toBe(0)
    } finally {
      nowSpy.mockRestore()
    }
  })
})
