// Shared agent readiness and default-selection rules used by both the host
// portal (Home, AppLayout, AgentsOverlay store) and the agents add-on so every
// surface picks the same default agent.

export interface AgentConditionLike {
  type?: string
  status?: string
  observedGeneration?: number
}

/**
 * Return true when both Ready and PermissionsReady are True for the current
 * generation (ignoring conditions whose observedGeneration lags metadata.generation).
 */
export function isAgentConditionsReady(
  conditions?: readonly AgentConditionLike[],
  generation?: number,
): boolean {
  if (!conditions?.length) return false
  const isCurrentTrue = (type: string) => {
    const c = conditions.find(cond => cond.type === type)
    if (c?.status !== 'True') return false
    return !(c.observedGeneration && generation && c.observedGeneration < generation)
  }
  return isCurrentTrue('Ready') && isCurrentTrue('PermissionsReady')
}

/** Preferred ordering rule: assistant → workspace-assistant → first item. */
export function preferredAgentNameByRule<T extends { name: string }>(agents: readonly T[]): string {
  return agents.find(a => a.name === 'assistant')?.name
    || agents.find(a => a.name === 'workspace-assistant')?.name
    || agents[0]?.name
    || ''
}

/** Pick the default agent name, preferring ready agents before falling back to any agent. */
export function pickPreferredAgentName<T extends { name: string; ready?: boolean }>(agents: readonly T[]): string {
  return preferredAgentNameByRule(agents.filter(a => a.ready === true)) || preferredAgentNameByRule(agents)
}
