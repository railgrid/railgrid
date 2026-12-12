// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { computed, onScopeDispose, ref, toValue, watch, type ComputedRef, type MaybeRefOrGetter, type Ref } from 'vue'
import type { AddonContext } from '../../addons/addonContext'
import { createKubeClient, type KubeObject, type KubeResourceRef } from '../../portalkit/kube'

const AGENTS_REF: KubeResourceRef = {
  group: 'agents.ai.railgrid.ai',
  version: 'v1alpha1',
  resource: 'agents',
}

export interface WorkspaceAgentInfo {
  name: string
  displayName: string
  description: string
  ready?: boolean
  raw: KubeObject
}

export interface UseWorkspaceAgentsOptions {
  /** Preferred agent metadata.name when choosing an initial selection. */
  preferred?: MaybeRefOrGetter<string | undefined>
  /** Automatically select a default agent when loaded (default true). */
  autoSelect?: boolean
  /** Optional fieldManager passed to createKubeClient. */
  fieldManager?: string
}

export interface WorkspaceAgentsController {
  agents: Ref<WorkspaceAgentInfo[]>
  selectedName: Ref<string>
  selected: ComputedRef<WorkspaceAgentInfo | undefined>
  loading: Ref<boolean>
  error: Ref<string>
  refresh: () => Promise<WorkspaceAgentInfo[]>
  select: (name: string) => void
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isAbortError(err: unknown): boolean {
  return err instanceof Error && err.name === 'AbortError'
}

function parseAgentReady(raw: KubeObject): boolean | undefined {
  if (!isRecord(raw.status) || !Array.isArray(raw.status.conditions)) return undefined
  const cond = raw.status.conditions.find(
    (item): item is Record<string, unknown> => isRecord(item) && item.type === 'Ready',
  )
  if (!cond) return undefined
  return cond.status === 'True'
}

function toWorkspaceAgentInfo(raw: KubeObject): WorkspaceAgentInfo {
  const name = typeof raw.metadata?.name === 'string' ? raw.metadata.name : ''
  const spec = isRecord(raw.spec) ? raw.spec : {}
  const displayName =
    typeof spec.displayName === 'string' && spec.displayName.trim() ? spec.displayName.trim() : name
  const description = typeof spec.description === 'string' ? spec.description.trim() : ''
  return {
    name,
    displayName,
    description,
    ready: parseAgentReady(raw),
    raw,
  }
}

export function useWorkspaceAgents(
  context: MaybeRefOrGetter<Pick<AddonContext, 'fetch' | 'cluster'> | null | undefined>,
  options: UseWorkspaceAgentsOptions = {},
): WorkspaceAgentsController {
  const ctx = computed(() => toValue(context))
  const autoSelect = options.autoSelect !== false
  const initialPreferred = (toValue(options.preferred) || '').trim()

  const agents = ref<WorkspaceAgentInfo[]>([])
  const selectedName = ref(autoSelect ? initialPreferred : '')
  const loading = ref(false)
  const error = ref('')

  const selected = computed(() => agents.value.find((item) => item.name === selectedName.value))

  let disposed = false
  let loadEpoch = 0
  let loadAbort: AbortController | null = null
  let hasLoaded = false
  let manuallySelected = false

  function abortLoad(): void {
    loadAbort?.abort()
    loadAbort = null
  }

  function pickDefault(list: WorkspaceAgentInfo[]): string {
    if (list.length === 0) return ''
    const pref = (toValue(options.preferred) || '').trim()
    if (pref) {
      const exact = list.find((item) => item.name === pref)
      if (exact) return exact.name
    }
    const ready = list.find((item) => item.ready === true)
    return ready?.name ?? list[0]?.name ?? ''
  }

  async function refresh(): Promise<WorkspaceAgentInfo[]> {
    if (disposed) return []
    const current = ctx.value
    const cluster = (current?.cluster || '').trim()
    if (!current || typeof current.fetch !== 'function' || !cluster) {
      loadEpoch++
      abortLoad()
      agents.value = []
      selectedName.value = ''
      loading.value = false
      error.value = ''
      hasLoaded = false
      return []
    }

    const epoch = ++loadEpoch
    abortLoad()
    const ac = new AbortController()
    loadAbort = ac
    loading.value = true
    error.value = ''
    try {
      const kube = createKubeClient({
        fetch: (input, init) => current.fetch(input, { ...init, signal: ac.signal }),
        cluster,
        fieldManager: options.fieldManager || 'agentkit-workspace-agents',
        onResponse: () => {
          if (disposed || epoch !== loadEpoch || ac.signal.aborted) {
            throw new DOMException('Aborted', 'AbortError')
          }
        },
      })
      const items = await kube.listAll<KubeObject>(AGENTS_REF)
      if (disposed || epoch !== loadEpoch || ac.signal.aborted) return []
      const mapped = items
        .map(toWorkspaceAgentInfo)
        .filter((item) => item.name.length > 0)
        .sort((a, b) => a.displayName.localeCompare(b.displayName) || a.name.localeCompare(b.name))
      hasLoaded = true
      agents.value = mapped
      const stillValid = mapped.some((item) => item.name === selectedName.value)
      if (autoSelect) {
        if (!selectedName.value || !stillValid) {
          selectedName.value = pickDefault(mapped)
        }
      } else if (selectedName.value && !stillValid) {
        selectedName.value = ''
      }
      return mapped
    } catch (err) {
      if (!disposed && epoch === loadEpoch && !ac.signal.aborted && !isAbortError(err)) {
        error.value = err instanceof Error ? err.message : String(err)
      }
      return []
    } finally {
      if (loadAbort === ac) loadAbort = null
      if (!disposed && epoch === loadEpoch) {
        loading.value = false
      }
    }
  }

  function select(name: string): void {
    manuallySelected = true
    selectedName.value = name.trim()
  }

  watch(
    () => [(ctx.value?.cluster || '').trim(), ctx.value?.fetch] as const,
    ([cluster, fetchFn], prev) => {
      if (disposed) return
      if (!cluster || typeof fetchFn !== 'function') {
        loadEpoch++
        abortLoad()
        agents.value = []
        selectedName.value = ''
        loading.value = false
        error.value = ''
        hasLoaded = false
        manuallySelected = false
        return
      }
      if (prev && prev[0] !== cluster) {
        agents.value = []
        error.value = ''
        hasLoaded = false
        manuallySelected = false
        selectedName.value = autoSelect ? (toValue(options.preferred) || '').trim() : ''
      }
      void refresh()
    },
    { immediate: true },
  )

  watch(
    () => (toValue(options.preferred) || '').trim(),
    (nextPref) => {
      if (disposed || !autoSelect || manuallySelected || !nextPref) return
      if (!hasLoaded && !selectedName.value) {
        selectedName.value = nextPref
        return
      }
      if (agents.value.some((item) => item.name === nextPref)) {
        selectedName.value = nextPref
      }
    },
  )

  onScopeDispose(() => {
    disposed = true
    loadEpoch++
    abortLoad()
  })

  return {
    agents,
    selectedName,
    selected,
    loading,
    error,
    refresh,
    select,
  }
}
