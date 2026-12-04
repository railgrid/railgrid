// What this installation of the add-on tells its pages: config.json, which
// the add-on's server answers next to the bundle. It is read once.

import type { EdgesContext } from './types'

export interface Config {
  // agentServer is the address agents dial. Empty when the installation did
  // not say (RAILGRID_EDGES_AGENT_URL on the server).
  agentServer: string
  agentVersion: string
}

let loaded: Promise<Config> | null = null

export function loadConfig(ctx: EdgesContext): Promise<Config> {
  loaded ??= ctx.fetch(`/services/portal/addons/${encodeURIComponent(ctx.addon)}/config.json`)
    .then(response => (response.ok ? response.json() : {}))
    .catch(() => ({}))
    .then((raw: Partial<Config>) => ({ agentServer: raw.agentServer ?? '', agentVersion: raw.agentVersion ?? '' }))
  return loaded
}

// MASKED stands for the join token wherever a command is shown: the token
// is a credential, and only the copy carries it.
export const MASKED = '••••••••••••'

// agentCommand is the command that starts an edge's agent on the edge.
export function agentCommand(config: Config | null, ctx: EdgesContext, kind: string, name: string, token: string): string {
  return `railgrid-agent \\
  --server ${config?.agentServer || '<address of the edges add-on>'} \\
  --cluster ${ctx.cluster} \\
  --kind ${kind} \\
  --name ${name} \\
  --token ${token}`
}

// verbPath is a verb of an edge, below the workspace's cluster: what the
// console's terminal and kubeconfig are pointed at.
export function verbPath(resource: string, name: string, verb: string): string {
  return `apis/edges.railgrid.ai/v1alpha1/${resource}/${encodeURIComponent(name)}/${verb}`
}
