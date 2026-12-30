/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

import { getCurrentInstance, onBeforeUnmount, ref, watch } from 'vue'
import { authFetch } from '@/auth/session'
import { authSessionRevision } from '@/auth/token'
import { countUnreachableAddons, readWorkspaceAddons } from '@/lib/mcpApi'

export const MCP_HEALTH_POLL_MS = 30_000

export interface VisibilityTargetLike {
  readonly visibilityState: string
  addEventListener: (type: 'visibilitychange', listener: () => void) => void
  removeEventListener: (type: 'visibilitychange', listener: () => void) => void
}

export interface WorkspaceMcpHealthOptions {
  orgUUID: () => string | null
  workspaceUUID: () => string | null
  hasWorkspace: () => boolean
  clusterName: () => string
  workspaceType: () => string | undefined
  authToken: () => string | null
  isMcpActive: () => boolean
  fetchImpl?: (input: string, init?: RequestInit) => Promise<Response>
  getSessionRevision?: () => number
  pollMs?: number
  timeoutMs?: number
  setIntervalImpl?: (cb: () => void, ms: number) => ReturnType<typeof setInterval>
  clearIntervalImpl?: (id: ReturnType<typeof setInterval>) => void
  visibilityTarget?: VisibilityTargetLike | null
}

/**
 * Tracks the unreachable add-on count for the Settings sidebar alert dot.
 * Probes on workspace/session changes and when leaving the MCP section with an
 * active alert, polling only while unreachableCount > 0 and never on routine
 * transitions between non-MCP settings sections.
 */
export function useWorkspaceMcpHealth(options: WorkspaceMcpHealthOptions) {
  const fetchImpl = options.fetchImpl ?? authFetch
  const getSessionRevision = options.getSessionRevision ?? authSessionRevision
  const pollMs = options.pollMs ?? MCP_HEALTH_POLL_MS
  const timeoutMs = options.timeoutMs ?? 10_000
  const setIntervalImpl = options.setIntervalImpl ?? ((cb, ms) => setInterval(cb, ms))
  const clearIntervalImpl = options.clearIntervalImpl ?? ((id) => clearInterval(id))
  const visibilityTarget = options.visibilityTarget === undefined
    ? (typeof document !== 'undefined' ? document : null)
    : options.visibilityTarget

  const unreachableCount = ref(0)
  let lastScopeKey = ''
  let probeID = 0
  let abortController: AbortController | undefined
  let pollTimer: ReturnType<typeof setInterval> | undefined
  let disposed = false
  let wasMcpActive = false

  function scopeKey(): string {
    if (!options.hasWorkspace()) return ''
    const org = options.orgUUID()
    const ws = options.workspaceUUID()
    const cluster = options.clusterName()
    const wsType = options.workspaceType()
    if (!org || !ws || !cluster || wsType === 'Addon') return ''
    return `${getSessionRevision()}:${org}:${ws}:${cluster}:${wsType ?? ''}`
  }

  function stopProbe(): void {
    probeID++
    abortController?.abort()
    abortController = undefined
  }

  function stopPolling(): void {
    if (pollTimer !== undefined) {
      clearIntervalImpl(pollTimer)
      pollTimer = undefined
    }
  }

  function syncPolling(): void {
    if (!disposed && unreachableCount.value > 0 && !options.isMcpActive() && Boolean(scopeKey())) {
      if (pollTimer === undefined) {
        pollTimer = setIntervalImpl(() => { void probe() }, pollMs)
      }
      return
    }
    stopPolling()
  }

  function setUnreachableCount(count: number): void {
    if (disposed) return
    unreachableCount.value = Math.max(0, count)
    syncPolling()
  }

  async function probe(): Promise<void> {
    if (disposed || options.isMcpActive()) return
    const key = scopeKey()
    const cluster = options.clusterName()
    if (!key || !cluster) {
      unreachableCount.value = 0
      stopPolling()
      return
    }
    const id = ++probeID
    abortController?.abort()
    const controller = new AbortController()
    abortController = controller
    try {
      const addons = await readWorkspaceAddons(cluster, fetchImpl, {
        signal: AbortSignal.any([controller.signal, AbortSignal.timeout(timeoutMs)]),
      })
      const nextCount = countUnreachableAddons(addons)
      if (!disposed && id === probeID && !controller.signal.aborted && !options.isMcpActive() && scopeKey() === key) {
        unreachableCount.value = nextCount
        syncPolling()
      }
    } catch {
      // Preserve the current badge state on transient errors.
    } finally {
      if (abortController === controller) abortController = undefined
    }
  }

  function onVisibilityChange(): void {
    if (
      !disposed &&
      visibilityTarget?.visibilityState === 'visible' &&
      unreachableCount.value > 0 &&
      !options.isMcpActive() &&
      Boolean(scopeKey())
    ) {
      void probe()
    }
  }

  watch(
    [options.orgUUID, options.workspaceUUID],
    () => {
      stopProbe()
      stopPolling()
      unreachableCount.value = 0
      lastScopeKey = ''
    },
    { flush: 'sync' },
  )

  watch(
    [
      options.orgUUID,
      options.workspaceUUID,
      options.hasWorkspace,
      options.clusterName,
      options.workspaceType,
      options.authToken,
      options.isMcpActive,
    ],
    () => {
      const key = scopeKey()
      const mcpActive = options.isMcpActive()
      const leftMcp = wasMcpActive && !mcpActive
      wasMcpActive = mcpActive

      if (mcpActive) {
        stopProbe()
        stopPolling()
        lastScopeKey = key
        if (!key) unreachableCount.value = 0
        return
      }
      if (!key) {
        stopProbe()
        stopPolling()
        unreachableCount.value = 0
        lastScopeKey = ''
        return
      }
      if (key !== lastScopeKey) {
        lastScopeKey = key
        void probe()
        syncPolling()
        return
      }
      if (leftMcp && unreachableCount.value > 0) {
        void probe()
      }
      syncPolling()
    },
    { immediate: true },
  )

  watch(unreachableCount, syncPolling)

  visibilityTarget?.addEventListener('visibilitychange', onVisibilityChange)

  function dispose(): void {
    if (disposed) return
    disposed = true
    stopProbe()
    stopPolling()
    visibilityTarget?.removeEventListener('visibilitychange', onVisibilityChange)
  }

  if (getCurrentInstance()) {
    onBeforeUnmount(dispose)
  }

  return {
    unreachableCount,
    setUnreachableCount,
    probe,
    dispose,
  }
}
