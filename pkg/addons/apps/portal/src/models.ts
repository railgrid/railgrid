// How the pages name an ai.railgrid.ai Model.

import type { ModelCR } from './api'

export function modelLabel(model: ModelCR): string {
  const display = typeof model.spec?.displayName === 'string' ? model.spec.displayName.trim() : ''
  const id = typeof model.spec?.model === 'string' ? model.spec.model.trim() : ''
  const name = model.metadata.name
  if (display && display !== name) return id ? `${display} (${id})` : display
  return id && id !== name ? `${name} (${id})` : name
}

export function modelReady(model: ModelCR): boolean {
  const phase = (model.status?.phase ?? '').toLowerCase()
  if (phase) return phase === 'ready'
  const ready = model.status?.conditions?.find((condition) => condition.type === 'Ready')
  return !ready || ready.status === 'True'
}
