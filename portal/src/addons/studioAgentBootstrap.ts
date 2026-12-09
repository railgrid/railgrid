import { authFetch } from '@/auth/session'

export const DEFAULT_WORKSPACE_AGENT = 'workspace-assistant'

const AGENTS_API = 'apis/agents.ai.railgrid.ai/v1alpha1/agents'
const MODELS_API = 'apis/ai.railgrid.ai/v1alpha1/models'

interface KubeList<T> {
  items?: T[]
}

interface ModelItem {
  metadata?: { name?: string }
  spec?: { default?: boolean }
  status?: { default?: boolean; conditions?: { type?: string; status?: string }[] }
}

interface AgentItem {
  metadata?: { name?: string }
  spec?: { runtime?: { type?: string; model?: { modelRef?: { name?: string } } } }
  status?: { conditions?: { type?: string; status?: string }[] }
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
      },
    }),
  })

  if (createResp.ok || createResp.status === 409) {
    if (createResp.status === 409) {
      await syncWorkspaceAssistantModel(cluster)
    }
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
