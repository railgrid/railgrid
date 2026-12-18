// Human-readable context for the platform's meters. A meter that is not
// listed here, such as one a custom add-on reports, is labelled from its ID
// in the same sentence case ("documents" reads "Documents") and stays
// editable by its ID, without guessing units.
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
export function meterLabel(id: string): string { return meterDefinition(id)?.label || humanizeMeterID(id) }

// humanizeMeterID turns a meter ID into a label: separators become spaces
// and the first letter is upper case.
export function humanizeMeterID(id: string): string {
  const words = id.replace(/[_-]+/g, ' ').trim()
  return words.charAt(0).toUpperCase() + words.slice(1)
}
