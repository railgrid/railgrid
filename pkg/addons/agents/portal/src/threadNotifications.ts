export type ThreadNotificationKind = 'completed' | 'failed' | 'approval' | 'question'

export interface ThreadNotificationEvent {
  agentName: string
  agentDisplayName?: string
  sessionId: string
  sessionTitle?: string
  turnId?: string
  requestId?: string
  kind: ThreadNotificationKind
  sideQuestion?: boolean
  detail?: string
}

export interface ChimeNote {
  frequency: number
  delaySec: number
  durationSec: number
  gain: number
}

const NOTIFICATION_SOUND_KEY = 'railgrid:agents:threads:notification-sound'

export function readNotificationSoundEnabled(): boolean {
  try {
    if (typeof localStorage === 'undefined') return false
    const raw = localStorage.getItem(NOTIFICATION_SOUND_KEY)
    return raw === '1' || raw === 'true'
  } catch {
    return false
  }
}

export function writeNotificationSoundEnabled(enabled: boolean): void {
  try {
    if (typeof localStorage === 'undefined') return
    localStorage.setItem(NOTIFICATION_SOUND_KEY, enabled ? '1' : '0')
  } catch {
    // Storage may be unavailable.
  }
}

interface AudioGlobal {
  AudioContext?: typeof AudioContext
  webkitAudioContext?: typeof AudioContext
}

function resolveAudioContextCtor(globalObj: AudioGlobal = globalThis as AudioGlobal): typeof AudioContext | undefined {
  if (!globalObj) return undefined
  if (typeof globalObj.AudioContext === 'function') return globalObj.AudioContext
  if (typeof globalObj.webkitAudioContext === 'function') return globalObj.webkitAudioContext
  return undefined
}

export function isNotificationAudioSupported(globalObj: AudioGlobal = globalThis as AudioGlobal): boolean {
  return Boolean(resolveAudioContextCtor(globalObj))
}

let sharedAudioContext: AudioContext | null = null

export function resetNotificationAudioContextForTest(): void {
  sharedAudioContext = null
}

function getOrCreateAudioContext(globalObj: AudioGlobal = globalThis as AudioGlobal): AudioContext | null {
  if (sharedAudioContext && sharedAudioContext.state !== 'closed') {
    return sharedAudioContext
  }
  const Ctor = resolveAudioContextCtor(globalObj)
  if (!Ctor) return null
  try {
    sharedAudioContext = new Ctor()
    return sharedAudioContext
  } catch {
    return null
  }
}

export function primeNotificationAudio(globalObj: AudioGlobal = globalThis as AudioGlobal): boolean {
  const ctx = getOrCreateAudioContext(globalObj)
  if (!ctx) return false
  try {
    if (ctx.state === 'suspended' && typeof ctx.resume === 'function') {
      void ctx.resume().catch(() => {})
    }
    return true
  } catch {
    return false
  }
}

export function notificationChimeNotes(kind: ThreadNotificationKind): readonly ChimeNote[] {
  switch (kind) {
    case 'completed':
      // Gentle ascending C5 -> G5 chime.
      return [
        { frequency: 523.25, delaySec: 0, durationSec: 0.22, gain: 0.14 },
        { frequency: 783.99, delaySec: 0.095, durationSec: 0.30, gain: 0.15 },
      ]
    case 'approval':
    case 'question':
      // Brighter E5 -> A5 attention ping.
      return [
        { frequency: 659.25, delaySec: 0, durationSec: 0.18, gain: 0.14 },
        { frequency: 880.0, delaySec: 0.11, durationSec: 0.26, gain: 0.15 },
      ]
    case 'failed':
      // Soft muted descending E4 -> C4 tone.
      return [
        { frequency: 329.63, delaySec: 0, durationSec: 0.20, gain: 0.13 },
        { frequency: 261.63, delaySec: 0.11, durationSec: 0.28, gain: 0.12 },
      ]
  }
}

function scheduleNote(ctx: AudioContext, freq: number, start: number, durationSec: number, peakGain: number): void {
  const osc = ctx.createOscillator()
  const gainNode = ctx.createGain()
  osc.type = 'sine'
  osc.frequency.setValueAtTime(freq, start)

  const attackEnd = start + 0.008
  const end = start + durationSec
  gainNode.gain.setValueAtTime(0.0001, start)
  gainNode.gain.linearRampToValueAtTime(peakGain, attackEnd)
  gainNode.gain.exponentialRampToValueAtTime(0.0001, end)

  osc.connect(gainNode)
  gainNode.connect(ctx.destination)
  osc.onended = () => {
    try {
      if (typeof osc.disconnect === 'function') osc.disconnect()
      if (typeof gainNode.disconnect === 'function') gainNode.disconnect()
    } catch {
      // Ignore disconnect errors on already-detached nodes.
    }
  }
  osc.start(start)
  osc.stop(end + 0.02)
}

function scheduleChime(ctx: AudioContext, notes: readonly ChimeNote[]): void {
  const now = ctx.currentTime
  for (const note of notes) {
    const start = now + note.delaySec
    scheduleNote(ctx, note.frequency, start, note.durationSec, note.gain)
    // Soft 2nd harmonic for a warm bell-like timbre.
    scheduleNote(ctx, note.frequency * 2, start, note.durationSec * 0.85, note.gain * 0.15)
  }
}

const STALE_RESUME_THRESHOLD_MS = 1500

export function playThreadNotificationSound(
  kind: ThreadNotificationKind,
  audioCtx?: AudioContext | null,
): boolean {
  const ctx = audioCtx ?? getOrCreateAudioContext()
  if (!ctx || ctx.state === 'closed') return false
  const notes = notificationChimeNotes(kind)
  try {
    if (ctx.state === 'suspended' && typeof ctx.resume === 'function') {
      const requestedAt = Date.now()
      void ctx.resume().then(() => {
        if (ctx.state !== 'running' || Date.now() - requestedAt > STALE_RESUME_THRESHOLD_MS) {
          return
        }
        try {
          scheduleChime(ctx, notes)
        } catch {
          // Ignore playback errors after resume.
        }
      }).catch(() => {})
      return true
    }
    scheduleChime(ctx, notes)
    return true
  } catch {
    return false
  }
}

export function threadNotificationDedupeKey(event: ThreadNotificationEvent): string {
  const suffix = event.kind === 'approval' || event.kind === 'question'
    ? (event.requestId || event.turnId || 'latest')
    : (event.turnId || 'latest')
  return `${event.agentName}:${event.sessionId}:${event.kind}:${suffix}`
}

export function shouldPlayThreadNotificationSound(opts: {
  enabled: boolean
  documentHidden: boolean
  documentHasFocus: boolean
  activeAgent: string
  activeSessionId: string
  activeSideQuestionOpen?: boolean
  event: ThreadNotificationEvent
}): boolean {
  if (!opts.enabled) {
    return false
  }
  const pageVisibleAndFocused = !opts.documentHidden && opts.documentHasFocus
  if (!pageVisibleAndFocused) {
    return true
  }
  if (opts.event.sideQuestion) {
    return !opts.activeSideQuestionOpen
  }
  return opts.event.sessionId !== opts.activeSessionId || opts.event.agentName !== opts.activeAgent
}
