// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, shallowRef, watch } from 'vue'
import { useReactiveNow } from './clock'
import type { AITurnProgressStatus } from './conversation'

interface TurnWorkDuration {
  id: string
  status: AITurnProgressStatus
  measuredMs?: number
  runningSince?: string
  startedAt?: string
}

interface WorkEstimate {
  baseMs: number
  runningSinceMs?: number
}

function estimateAt(estimate: WorkEstimate, nowMs: number): number {
  return estimate.baseMs + Math.max(0, nowMs - (estimate.runningSinceMs ?? nowMs))
}

function parseTimestampMs(value?: string): number | undefined {
  if (!value) return undefined
  const parsed = Date.parse(value)
  return Number.isFinite(parsed) ? parsed : undefined
}

function serverElapsedMs(
  status: AITurnProgressStatus,
  measuredMs: number | undefined,
  runningSinceMs: number | undefined,
  startedAtMs: number | undefined,
  nowMs: number,
): number {
  const base = measuredMs ?? 0
  if (status !== 'running' && status !== 'stopping') return base
  if (runningSinceMs !== undefined) {
    return base + Math.max(0, nowMs - Math.min(runningSinceMs, nowMs))
  }
  // Fallback for pre-migration turns or subagents without runningSince:
  // only infer from startedAt when no prior work was measured, so a
  // turn that waited on input/approval never double-counts or adds wait time.
  if (base === 0 && startedAtMs !== undefined) {
    return Math.max(0, nowMs - Math.min(startedAtMs, nowMs))
  }
  return base
}

/** Estimate active work between measurements. Terminal durations come from the server. */
export function useTurnWorkDuration(readTurn: () => TurnWorkDuration | undefined) {
  const turn = computed(readTurn)
  const measured = computed(() => {
    const value = turn.value?.measuredMs
    return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : undefined
  })
  const runningSince = computed(() => parseTimestampMs(turn.value?.runningSince))
  const startedAt = computed(() => parseTimestampMs(turn.value?.startedAt))
  const now = useReactiveNow(() => turn.value?.status === 'running')
  const estimate = shallowRef<WorkEstimate>()

  watch([() => turn.value?.id, () => turn.value?.status, measured, runningSince, startedAt], ([id, status, measuredMs, runningSinceMs, startedAtMs], previousValues) => {
    if (!id || (status !== 'running' && status !== 'waiting' && status !== 'stopping')) {
      estimate.value = undefined
      return
    }
    const nowMs = Date.now()
    const sameTurn = id === previousValues?.[0]
    const previous = sameTurn ? estimate.value : undefined
    const previousMs = previous ? estimateAt(previous, nowMs) : 0
    // Only seed from server runningSince/startedAt on initial mount or turn switch
    // (e.g. reload onto an already-running turn). Live transitions on the same turn
    // stay purely client-monotonic so browser/server clock skew never inflates or
    // clamps the running timer.
    const serverMs = sameTurn
      ? (measuredMs ?? 0)
      : serverElapsedMs(status, measuredMs, runningSinceMs, startedAtMs, nowMs)
    // New measurements may include work already counted by the live estimate.
    estimate.value = {
      baseMs: Math.max(previousMs, serverMs),
      runningSinceMs: status === 'running' ? nowMs : undefined,
    }
  }, { immediate: true })

  return computed(() => {
    const status = turn.value?.status
    switch (status) {
      case 'pending':
      case 'waiting':
        return undefined
      case 'running':
      case 'stopping': {
        if (!estimate.value) return measured.value
        const liveMs = status === 'running' ? estimateAt(estimate.value, now.value) : estimate.value.baseMs
        return (measured.value ?? 0) === 0 && liveMs < 1_000 ? undefined : liveMs
      }
      default:
        return measured.value
    }
  })
}
