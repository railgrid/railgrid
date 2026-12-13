import { authFetch } from '@/auth/session'
import {
  APP_BUILDER_ROLE,
  DEFAULT_WORKSPACE_AGENT,
  DEFAULT_WORKSPACE_AGENT_MAX_TOOL_TURNS,
  agentAppBuilderGrantName,
  agentServiceAccountName,
} from '../portalkit/agentIdentity'

export {
  APP_BUILDER_ROLE,
  DEFAULT_WORKSPACE_AGENT,
  DEFAULT_WORKSPACE_AGENT_MAX_TOOL_TURNS,
  agentServiceAccountName,
}
export const agentAppBuilderBindingName = agentAppBuilderGrantName

const AGENTS_API = 'apis/agents.ai.railgrid.ai/v1alpha1/agents'
const MODELS_API = 'apis/ai.railgrid.ai/v1alpha1/models'
const CLUSTER_ROLE_BINDINGS_API = 'apis/rbac.authorization.k8s.io/v1/clusterrolebindings'

interface KubeList<T> {
  items?: T[]
}

interface ModelItem {
  metadata?: { name?: string }
  spec?: { default?: boolean }
  status?: { default?: boolean; conditions?: { type?: string; status?: string }[] }
}

interface AgentItem {
  metadata?: { name?: string; uid?: string }
  spec?: { runtime?: { type?: string; model?: { modelRef?: { name?: string } } } }
  status?: {
    serviceAccount?: { namespace?: string; name?: string }
    conditions?: { type?: string; status?: string }[]
  }
}

interface RbacSubject {
  kind: string
  namespace?: string
  name: string
}

interface ClusterRoleBindingItem {
  apiVersion?: string
  kind?: string
  metadata?: { name?: string; resourceVersion?: string; labels?: Record<string, string>; ownerReferences?: unknown[] }
  roleRef?: { apiGroup: string; kind: string; name: string }
  subjects?: RbacSubject[]
}

function sameSubject(a: RbacSubject, b: RbacSubject): boolean {
  return a.kind === b.kind && a.name === b.name && (a.namespace ?? '') === (b.namespace ?? '')
}

/**
 * Binds `railgrid:app-builder` to the agent's ServiceAccount using the
 * signed-in user's credentials so kcp's RBAC escalation check applies.
 */
export async function grantAppBuilderRole(
  cluster: string,
  agent: { name: string; uid?: string; serviceAccount?: { namespace?: string; name?: string } },
): Promise<boolean> {
  if (!cluster || !agent.name) return false
  const saNamespace = agent.serviceAccount?.namespace || 'default'
  const saName = agent.serviceAccount?.name || (agent.uid ? await agentServiceAccountName(agent.name, agent.uid) : '')
  if (!saName) return false

  const bindingName = agentAppBuilderBindingName(agent.name)
  const bindingsURL = `/clusters/${encodeURIComponent(cluster)}/${CLUSTER_ROLE_BINDINGS_API}`
  const subject: RbacSubject = { kind: 'ServiceAccount', namespace: saNamespace, name: saName }
  const ownerReferences = agent.uid
    ? [{ apiVersion: 'agents.ai.railgrid.ai/v1alpha1', kind: 'Agent', name: agent.name, uid: agent.uid }]
    : undefined
  const agentLabel = agent.name.slice(0, 63).replace(/[-_.]+$/, '')

  try {
    const createResp = await authFetch(bindingsURL, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        metadata: {
          name: bindingName,
          ...(agentLabel ? { labels: { 'agents.ai.railgrid.ai/agent': agentLabel } } : {}),
          ...(ownerReferences ? { ownerReferences } : {}),
        },
        roleRef: {
          apiGroup: 'rbac.authorization.k8s.io',
          kind: 'ClusterRole',
          name: APP_BUILDER_ROLE,
        },
        subjects: [subject],
      }),
    })
    if (createResp.ok) return true
    if (createResp.status !== 409) return false

    const itemURL = `${bindingsURL}/${encodeURIComponent(bindingName)}`
    const getResp = await authFetch(itemURL)
    if (!getResp.ok) return false
    const existing = (await getResp.json()) as ClusterRoleBindingItem
    if (existing.roleRef?.kind !== 'ClusterRole' || existing.roleRef?.name !== APP_BUILDER_ROLE) {
      return false
    }
    const existingOwners = existing.metadata?.ownerReferences ?? []
    const hasStalePredecessorOwner = Boolean(agent.uid) && existingOwners.some(ref => {
      const owner = ref as { kind?: string; name?: string; uid?: string }
      return owner.kind === 'Agent' && owner.name === agent.name && Boolean(owner.uid) && owner.uid !== agent.uid
    })
    const existingSubjects = existing.subjects ?? []
    const nextSubjects = hasStalePredecessorOwner
      ? [subject]
      : existingSubjects.some(s => sameSubject(s, subject))
        ? existingSubjects
        : [...existingSubjects, subject]
    const nextOwnerRefs = hasStalePredecessorOwner
      ? ownerReferences
      : existingOwners.length
        ? existingOwners
        : ownerReferences
    const putResp = await authFetch(itemURL, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        ...existing,
        apiVersion: 'rbac.authorization.k8s.io/v1',
        kind: 'ClusterRoleBinding',
        metadata: {
          ...existing.metadata,
          ...(nextOwnerRefs ? { ownerReferences: nextOwnerRefs } : {}),
        },
        subjects: nextSubjects,
      }),
    })
    return putResp.ok
  } catch {
    return false
  }
}

function pickModelName(items: ModelItem[]): string | null {
  const ready = items.filter(m =>
    m.status?.conditions?.some(c => c.type === 'Ready' && c.status === 'True'),
  )
  const pool = ready.length ? ready : items
  const def = pool.find(m => m.status?.default || m.spec?.default)
  return def?.metadata?.name || pool[0]?.metadata?.name || null
}

export async function findDefaultWorkspaceModel(cluster: string): Promise<string | null> {
  if (!cluster) return null
  try {
    const modelsResp = await authFetch(`/clusters/${encodeURIComponent(cluster)}/${MODELS_API}`)
    if (!modelsResp.ok) return null
    const data = (await modelsResp.json()) as KubeList<ModelItem>
    return data.items?.length ? pickModelName(data.items) : null
  } catch {
    return null
  }
}

export async function syncWorkspaceAssistantModel(cluster: string): Promise<boolean> {
  if (!cluster) return false
  const agentURL = `/clusters/${encodeURIComponent(cluster)}/${AGENTS_API}/${DEFAULT_WORKSPACE_AGENT}`
  try {
    const resp = await authFetch(agentURL)
    if (!resp.ok) return false
    const agent = (await resp.json()) as AgentItem
    const currentRef = agent.spec?.runtime?.model?.modelRef?.name ?? ''
    const modelUsableFalse = agent.status?.conditions?.some(
      c => c.type === 'ModelUsable' && c.status === 'False',
    )
    if (currentRef !== 'default' && !modelUsableFalse) return false

    const realModel = await findDefaultWorkspaceModel(cluster)
    if (!realModel || realModel === 'default' || realModel === currentRef) return false

    const patchResp = await authFetch(agentURL, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/merge-patch+json' },
      body: JSON.stringify({
        spec: {
          runtime: {
            model: {
              modelRef: { name: realModel },
            },
          },
        },
      }),
    })
    return patchResp.ok
  } catch {
    return false
  }
}

export async function ensureWorkspaceAgent(
  cluster: string,
  existingAgents: readonly { name: string }[],
  preferred?: string,
): Promise<string> {
  if (preferred && existingAgents.some(a => a.name === preferred)) {
    if (preferred === DEFAULT_WORKSPACE_AGENT) {
      await syncWorkspaceAssistantModel(cluster)
    }
    return preferred
  }
  if (existingAgents.length > 0 && existingAgents[0].name) {
    if (existingAgents[0].name === DEFAULT_WORKSPACE_AGENT) {
      await syncWorkspaceAssistantModel(cluster)
    }
    return existingAgents[0].name
  }

  const agentsURL = `/clusters/${encodeURIComponent(cluster)}/${AGENTS_API}`
  const listResp = await authFetch(agentsURL)
  if (listResp.ok) {
    const data = (await listResp.json()) as KubeList<{ metadata?: { name?: string } }>
    const found = data.items?.find(item => !!item.metadata?.name)?.metadata?.name
    if (found) {
      if (found === DEFAULT_WORKSPACE_AGENT) {
        await syncWorkspaceAssistantModel(cluster)
      }
      return found
    }
  }

  const modelName = (await findDefaultWorkspaceModel(cluster)) || 'default'

  const createResp = await authFetch(agentsURL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      apiVersion: 'agents.ai.railgrid.ai/v1alpha1',
      kind: 'Agent',
      metadata: { name: DEFAULT_WORKSPACE_AGENT },
      spec: {
        displayName: 'Workspace Assistant',
        description: 'Default conversational assistant for this workspace.',
        runtime: {
          type: 'Model',
          model: { modelRef: { name: modelName } },
        },
        limits: { maxToolTurns: DEFAULT_WORKSPACE_AGENT_MAX_TOOL_TURNS },
      },
    }),
  })

  if (createResp.ok) {
    try {
      const created = (await createResp.json()) as AgentItem
      await grantAppBuilderRole(cluster, {
        name: created.metadata?.name || DEFAULT_WORKSPACE_AGENT,
        uid: created.metadata?.uid,
        serviceAccount: created.status?.serviceAccount,
      })
    } catch {
      // Best-effort: workspace-assistant still exists even if role grant fails or response is non-JSON.
    }
    return DEFAULT_WORKSPACE_AGENT
  }
  if (createResp.status === 409) {
    await syncWorkspaceAssistantModel(cluster)
    return DEFAULT_WORKSPACE_AGENT
  }

  let detail = `HTTP ${createResp.status}`
  try {
    const errBody = (await createResp.json()) as { message?: string }
    if (errBody.message) detail = errBody.message
  } catch {
    // Keep status fallback.
  }
  throw new Error(`Could not create Workspace Assistant (${detail}).`)
}
