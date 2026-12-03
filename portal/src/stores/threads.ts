import { computed, ref, watch } from 'vue'
import { defineStore } from 'pinia'
import { authFetch } from '@/auth/session'
import { authSessionRevision } from '@/auth/token'
import { normalizeThreadsResponse, type ThreadEntry, type ThreadQuickAction } from '@/portalkit/threads'
import { useAuthStore } from './auth'
import { useProvidersStore } from './providers'
import { useTenantStore } from './tenant'

export interface HostThreadEntry extends ThreadEntry {
  providerName: string
  providerDisplayName: string
  apiVersion: string
  resource: string
  objectName: string
  resolveVerb?: string
  readVerb?: string
  actionError?: string
}

interface ThreadSourceSpec {
  providerName: string
  providerDisplayName: string
  apiVersion: string
  resource: string
  sourceVerb: string
  resolveVerb?: string
  readVerb?: string
}

const MAX_OBJECTS = 100
const MAX_CONCURRENCY = 6
const CALL_TIMEOUT_MS = 5000
const RECENT_DAYS_MS = 14 * 24 * 60 * 60 * 1000
const REFRESH_INTERVAL_MS = 120_000
const FOCUS_REFRESH_COOLDOWN_MS = 15_000

async function mapWithConcurrency<T, R>(items: T[], limit: number, fn: (item: T) => Promise<R>): Promise<R[]> {
  const results: R[] = new Array(items.length)
  let next = 0
  async function worker() {
    while (next < items.length) {
      const idx = next++
      results[idx] = await fn(items[idx]!)
    }
  }
  const workers = Array.from({ length: Math.min(limit, items.length) }, () => worker())
  await Promise.all(workers)
  return results
}

export const useThreadsStore = defineStore('threads', () => {
  const auth = useAuthStore()
  const tenant = useTenantStore()
  const providers = useProvidersStore()

  const entries = ref<HostThreadEntry[]>([])
  const providerErrors = ref<Array<{ providerName: string; displayName: string; message: string }>>([])
  const loading = ref(false)
  const loaded = ref(false)
  const busyActionIds = ref<Set<string>>(new Set())

  let requestGeneration = 0
  let pollingTimer: ReturnType<typeof setInterval> | null = null
  let focusBound = false
  let inFlightRefresh: Promise<void> | null = null
  let lastRefreshAt = 0

  const sources = computed<ThreadSourceSpec[]>(() => {
    const out: ThreadSourceSpec[] = []
    for (const provider of providers.items) {
      if (!providers.isEnabled(provider.name)) continue
      const resources = provider.export?.resources ?? []
      for (const res of resources) {
        const sourceVerb = (res.verbs ?? []).find(v => v.threads?.source === true && v.readOnly)
        if (!sourceVerb) continue
        out.push({
          providerName: provider.name,
          providerDisplayName: provider.displayName || provider.name,
          apiVersion: res.apiVersion,
          resource: res.name,
          sourceVerb: sourceVerb.name,
          resolveVerb: sourceVerb.threads?.resolveVerb,
          readVerb: sourceVerb.threads?.readVerb,
        })
      }
    }
    return out
  })

  const needsYou = computed(() =>
    entries.value
      .filter(e => e.kind === 'decision')
      .sort((a, b) => Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt)),
  )

  const unread = computed(() =>
    entries.value
      .filter(e => e.kind === 'conversation' && e.unread === true)
      .sort((a, b) => Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt)),
  )

  const recent = computed(() => {
    const cutoff = Date.now() - RECENT_DAYS_MS
    return entries.value
      .filter(e => e.kind === 'conversation' && !e.unread && Date.parse(e.lastActivityAt) >= cutoff)
      .sort((a, b) => Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt))
      .slice(0, 20)
  })

  const badgeCount = computed(() => needsYou.value.length + unread.value.length)
  const badgeText = computed(() => {
    if (badgeCount.value <= 0) return ''
    return badgeCount.value > 99 ? '99+' : String(badgeCount.value)
  })

  async function refresh(): Promise<void> {
    if (inFlightRefresh) return inFlightRefresh
    const cluster = auth.clusterName
    const sessionRev = authSessionRevision()
    if (!auth.token || !cluster || !tenant.activeWorkspaceUsable) {
      entries.value = []
      providerErrors.value = []
      loaded.value = false
      return
    }
    const activeSources = sources.value
    if (activeSources.length === 0) {
      entries.value = []
      providerErrors.value = []
      loaded.value = true
      return
    }
    const gen = ++requestGeneration
    loading.value = true
    const nextEntries: HostThreadEntry[] = []
    const nextErrors: Array<{ providerName: string; displayName: string; message: string }> = []

    const run = (async () => {
      try {
        for (const src of activeSources) {
          const providerEntry = providers.workspaceProvider(src.providerName)
          if (!providerEntry?.ready) {
            nextErrors.push({
              providerName: src.providerName,
              displayName: src.providerDisplayName,
              message: `Couldn't load threads from ${src.providerDisplayName}. Try again`,
            })
            continue
          }
          try {
            const listPath = `/clusters/${encodeURIComponent(cluster)}/apis/${src.apiVersion}/${encodeURIComponent(src.resource)}?limit=${MAX_OBJECTS}`
            const listRes = await authFetch(listPath, { signal: AbortSignal.timeout(CALL_TIMEOUT_MS) })
            if (!listRes.ok) throw new Error(`HTTP ${listRes.status}`)
            const listJson = await listRes.json() as { items?: Array<{ metadata?: { name?: string } }> }
            const names = (listJson.items ?? [])
              .map(obj => obj?.metadata?.name)
              .filter((n): n is string => typeof n === 'string' && n.length > 0)
              .slice(0, MAX_OBJECTS)

            let anyFailed = false
            const fetched = await mapWithConcurrency(names, MAX_CONCURRENCY, async (objectName) => {
              try {
                const verbPath = `/clusters/${encodeURIComponent(cluster)}/apis/${src.apiVersion}/${encodeURIComponent(src.resource)}/${encodeURIComponent(objectName)}/${encodeURIComponent(src.sourceVerb)}`
                const res = await authFetch(verbPath, { signal: AbortSignal.timeout(CALL_TIMEOUT_MS) })
                if (!res.ok) {
                  anyFailed = true
                  return [] as HostThreadEntry[]
                }
                const payload = await res.json()
                const { items } = normalizeThreadsResponse(payload)
                return items.map((item): HostThreadEntry => ({
                  ...item,
                  providerName: src.providerName,
                  providerDisplayName: src.providerDisplayName,
                  apiVersion: src.apiVersion,
                  resource: src.resource,
                  objectName,
                  resolveVerb: src.resolveVerb,
                  readVerb: src.readVerb,
                }))
              } catch {
                anyFailed = true
                return [] as HostThreadEntry[]
              }
            })
            for (const chunk of fetched) nextEntries.push(...chunk)
            if (anyFailed) {
              nextErrors.push({
                providerName: src.providerName,
                displayName: src.providerDisplayName,
                message: `Couldn't load threads from ${src.providerDisplayName}. Try again`,
              })
            }
          } catch {
            nextErrors.push({
              providerName: src.providerName,
              displayName: src.providerDisplayName,
              message: `Couldn't load threads from ${src.providerDisplayName}. Try again`,
            })
          }
        }
        if (gen !== requestGeneration || sessionRev !== authSessionRevision() || auth.clusterName !== cluster) return
        entries.value = nextEntries
        providerErrors.value = nextErrors
        loaded.value = true
        lastRefreshAt = Date.now()
      } finally {
        if (gen === requestGeneration) {
          loading.value = false
          inFlightRefresh = null
        }
      }
    })()
    inFlightRefresh = run
    return run
  }

  async function resolveQuickAction(entry: HostThreadEntry, action: ThreadQuickAction): Promise<boolean> {
    if (!entry.resolveVerb || !auth.clusterName) return false
    const key = `${entry.providerName}:${entry.objectName}:${entry.id}`
    if (busyActionIds.value.has(key)) return false

    const nextBusy = new Set(busyActionIds.value)
    nextBusy.add(key)
    busyActionIds.value = nextBusy

    const previous = entries.value
    entries.value = previous.filter(item => !(item.providerName === entry.providerName && item.objectName === entry.objectName && item.id === entry.id))

    try {
      const path = `/clusters/${encodeURIComponent(auth.clusterName)}/apis/${entry.apiVersion}/${encodeURIComponent(entry.resource)}/${encodeURIComponent(entry.objectName)}/${encodeURIComponent(entry.resolveVerb)}/${encodeURIComponent(entry.id)}`
      const res = await authFetch(path, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(action.body),
      })
      if (!res.ok) {
        let detail = `Action failed (${res.status})`
        try {
          const body = await res.json() as { message?: string }
          if (body?.message) detail = body.message
        } catch { /* ignore */ }
        throw new Error(detail)
      }
      void refresh()
      return true
    } catch (err) {
      const message = err instanceof Error ? err.message : 'Action failed'
      entries.value = previous.map(item =>
        item.providerName === entry.providerName && item.objectName === entry.objectName && item.id === entry.id
          ? { ...item, actionError: message }
          : item,
      )
      return false
    } finally {
      const done = new Set(busyActionIds.value)
      done.delete(key)
      busyActionIds.value = done
    }
  }

  function ensureStarted(): void {
    if (typeof window === 'undefined') return
    if (!focusBound) {
      focusBound = true
      window.addEventListener('focus', () => {
        if (document.visibilityState === 'visible' && !loading.value && Date.now() - lastRefreshAt >= FOCUS_REFRESH_COOLDOWN_MS) {
          void refresh()
        }
      })
    }
    if (!pollingTimer) {
      pollingTimer = setInterval(() => {
        if (document.visibilityState === 'visible') void refresh()
      }, REFRESH_INTERVAL_MS)
    }
  }

  watch(
    [() => auth.clusterName, () => tenant.workspaceUUID, () => tenant.activeWorkspaceUsable, () => providers.bindingsLoadState, () => sources.value.length],
    () => {
      if (auth.clusterName && tenant.activeWorkspaceUsable && providers.bindingsLoadState === 'ready') {
        ensureStarted()
        void refresh()
      } else {
        entries.value = []
        providerErrors.value = []
      }
    },
    { immediate: true },
  )

  return {
    entries,
    needsYou,
    unread,
    recent,
    badgeCount,
    badgeText,
    providerErrors,
    loading,
    loaded,
    busyActionIds,
    refresh,
    resolveQuickAction,
  }
})
