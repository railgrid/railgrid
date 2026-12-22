import { normalizeReasoningEffortMap } from './modelReasoning'

export interface AgentModelPreference {
  model?: string
  reasoningEffortByModel?: Record<string, string>
}

const STORAGE_PREFIX = 'railgrid:agent-model-pref:v1:'

function storageKey(cluster: string, agentName: string, userKey = ''): string {
  const parts = [encodeURIComponent(cluster)]
  if (userKey) parts.push(encodeURIComponent(userKey))
  parts.push(encodeURIComponent(agentName))
  return `${STORAGE_PREFIX}${parts.join(':')}`
}

function defaultStorage(): Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> | undefined {
  try {
    return typeof localStorage === 'undefined' ? undefined : localStorage
  } catch {
    return undefined
  }
}

export function loadAgentModelPreference(
  cluster: string,
  agentName: string,
  storage: Pick<Storage, 'getItem'> | undefined = defaultStorage(),
  userKey = '',
): AgentModelPreference {
  const cleanCluster = cluster.trim()
  const cleanAgent = agentName.trim()
  const cleanUser = userKey.trim()
  if (!storage || !cleanCluster || !cleanAgent) return {}
  try {
    const raw = storage.getItem(storageKey(cleanCluster, cleanAgent, cleanUser))
    if (!raw) return {}
    const parsed = JSON.parse(raw) as unknown
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const record = parsed as Record<string, unknown>
    const model = typeof record.model === 'string' ? record.model.trim() : ''
    const reasoningEffortByModel = normalizeReasoningEffortMap(record.reasoningEffortByModel)
    const out: AgentModelPreference = {}
    if (model) out.model = model
    if (Object.keys(reasoningEffortByModel).length) out.reasoningEffortByModel = reasoningEffortByModel
    return out
  } catch {
    return {}
  }
}

export function saveAgentModelPreference(
  cluster: string,
  agentName: string,
  pref: AgentModelPreference,
  storage: Pick<Storage, 'setItem' | 'removeItem'> | undefined = defaultStorage(),
  userKey = '',
): void {
  const cleanCluster = cluster.trim()
  const cleanAgent = agentName.trim()
  const cleanUser = userKey.trim()
  if (!storage || !cleanCluster || !cleanAgent) return
  const model = typeof pref.model === 'string' ? pref.model.trim() : ''
  const reasoningEffortByModel = normalizeReasoningEffortMap(pref.reasoningEffortByModel)
  const payload: AgentModelPreference = {}
  if (model) payload.model = model
  if (Object.keys(reasoningEffortByModel).length) payload.reasoningEffortByModel = reasoningEffortByModel
  try {
    if (!payload.model && !payload.reasoningEffortByModel) {
      storage.removeItem(storageKey(cleanCluster, cleanAgent, cleanUser))
      return
    }
    storage.setItem(storageKey(cleanCluster, cleanAgent, cleanUser), JSON.stringify(payload))
  } catch {
    // Ignore storage quota or privacy-mode failures.
  }
}
