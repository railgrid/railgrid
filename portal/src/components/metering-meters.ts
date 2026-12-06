// Human-readable context for the platform's meters. A meter that is not
// listed here stays readable and editable by its ID, without guessing units.
export const meteringMeters = [
  { id: 'workspaces', label: 'Workspaces', unit: 'workspaces', description: 'Current number of workspaces.' },
  { id: 'request_cost_rpm', label: 'API request cost', unit: 'cost units / min', description: 'Weighted API request cost per minute.' },
  { id: 'agents', label: 'Agents', unit: 'agents', description: 'Current number of agents.' },
  { id: 'edges', label: 'Edges', unit: 'edges', description: 'Current number of edges.' },
  { id: 'projects', label: 'Projects', unit: 'projects', description: 'Current number of projects.' },
  { id: 'repositories', label: 'Repositories', unit: 'repositories', description: 'Current number of repositories.' },
  { id: 'instances', label: 'Instances', unit: 'instances', description: 'Current number of instances.' },
] as const

export function meterDefinition(id: string) { return meteringMeters.find(meter => meter.id === id) }
export function meterLabel(id: string): string { return meterDefinition(id)?.label || id }
