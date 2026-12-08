// What a development template declares a project of it has, in words a
// person reads. The values are the infrastructure API's closed vocabularies
// (spec.provides); App Studio passes nothing else, and a value this list does
// not know yet is shown as it is.
import type { TemplateProvides } from './types'

const persistenceLabels: Record<string, string> = {
  WorkspaceObjects: 'Objects in the workspace',
  RelationalDatabase: 'Its own Postgres database',
  DatabaseConnection: 'Connects to a separate database',
  Cache: 'Its own Redis cache',
  CacheConnection: 'Connects to a separate cache',
  Files: 'Files on a volume',
  None: 'Keeps nothing',
}

const computeLabels: Record<string, string> = {
  WebServer: 'Web server',
  BackendTier: 'Separate backend',
  AddonServer: 'Add-on server: verbs and assistant tools',
  AddonEndpoints: 'Backend endpoints',
  BackgroundReconciler: 'Background reconciler',
  Worker: 'Background worker',
  ScheduledJob: 'Scheduled job',
  PackagedService: 'Packaged service',
  Sandbox: 'Coding sandbox',
}

const userInterfaceLabels: Record<string, string> = {
  ConsolePages: 'Pages in the console',
  Website: 'Its own website',
  None: 'No pages',
}

export interface TemplateProvidesRow {
  key: 'persistence' | 'compute' | 'userInterface'
  label: string
  values: string[]
}

// templateProvidesRows is the template's declaration as rows of a list:
// where data is kept, what runs, what a person opens. Empty when the template
// declares nothing.
export function templateProvidesRows(provides: TemplateProvides | undefined | null): TemplateProvidesRow[] {
  if (!provides) return []
  const rows: TemplateProvidesRow[] = [
    { key: 'persistence', label: 'Data', values: (provides.persistence ?? []).map((v) => persistenceLabels[v] ?? v) },
    { key: 'compute', label: 'Runs', values: (provides.compute ?? []).map((v) => computeLabels[v] ?? v) },
    { key: 'userInterface', label: 'Opens as', values: (provides.userInterface ?? []).map((v) => userInterfaceLabels[v] ?? v) },
  ]
  return rows.filter((row) => row.values.length > 0)
}
