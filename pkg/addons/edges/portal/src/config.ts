// Connecting an edge's agent: the credential it runs with, and the command
// that starts it.

import type { EdgesContext } from './types'

// MASKED stands for the agent credential wherever a command is shown: it is
// a credential, and only the copy carries it.
export const MASKED = '••••••••••••'

// agentCommand is the command that starts an edge's agent on the edge. The
// credential says where kcp is and which edge the agent is.
export function agentCommand(credential: string): string {
  return `railgrid-agent --credential ${credential}`
}

// agentCredential asks kcp for what an edge's agent runs with: the edge's
// agent-credential verb, answered by the add-on as the signed-in user is
// allowed. null means the edge's identity is not ready yet; ask again.
export async function agentCredential(ctx: EdgesContext, resource: string, name: string): Promise<string | null> {
  const response = await ctx.fetch(`/clusters/${encodeURIComponent(ctx.cluster)}/${verbPath(resource, name, 'agent-credential')}`)
  if (response.status === 503 || response.status === 404) return null
  if (!response.ok) throw new Error(`Reading the agent credential failed (HTTP ${response.status}).`)
  const body = (await response.json()) as { credential?: string }
  return body.credential || null
}

// verbPath is a verb of an edge, below the workspace's cluster: what the
// console's terminal and kubeconfig are pointed at.
export function verbPath(resource: string, name: string, verb: string): string {
  return `apis/edges.railgrid.ai/v1alpha1/${resource}/${encodeURIComponent(name)}/${verb}`
}
