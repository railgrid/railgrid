// The Publishing tab's reading of promotion status, v1's (promotionState.ts,
// useProductionSettings.ts) without its access step: who can open production
// is the Share dialog's (ProjectShare.vue), set apart from the deployment.

import { releasePipelineView, type ReleasePipelineOptions, type ReleasePipelineView } from './promotionState'
import type { ProjectPromotionReadiness } from './types'

export interface ProductionStatusPresentation {
  label: string
  tone: 'success' | 'warning' | 'danger' | 'muted'
  description: string
}

// releasePipelineForV2 is v1's pipeline without the access step: a release
// observed running in production is the pipeline's end.
export function releasePipelineForV2(readiness: ProjectPromotionReadiness | null | undefined, options: ReleasePipelineOptions = {}): ReleasePipelineView {
  const view = releasePipelineView(readiness, {}, options)
  const steps = view.steps.filter((step) => step.key !== 'access')
  if (view.state === 'production_ready') {
    return {
      ...view,
      steps,
      message: 'Your production app is running.',
      detail: 'Features inside the app may still require sign-in.',
    }
  }
  return { ...view, steps }
}

export function productionOverviewFor(
  readiness: ProjectPromotionReadiness | null | undefined,
  pipeline: ReleasePipelineView,
  state: { loading: boolean; error: string | null },
): ProductionStatusPresentation {
  if (state.loading && !readiness) return { label: 'Loading', tone: 'muted', description: 'Checking the build, deployment, and release status for this project…' }
  if (state.error) {
    return readiness
      ? { label: 'Status unavailable', tone: 'warning', description: 'Production status could not be refreshed. Previously loaded details may be stale.' }
      : { label: 'Status unavailable', tone: 'warning', description: 'Production status could not be loaded. Refresh to try again.' }
  }
  if (!readiness) return { label: 'Awaiting status', tone: 'muted', description: 'Production status will appear here once the project responds.' }
  if (!readiness.production) return { label: 'Not deployed', tone: 'muted', description: 'No production deployment yet. Build every component before deploying this app.' }
  const phase = (readiness.production.phase ?? '').toLowerCase()
  if (['failed', 'error', 'degraded'].includes(phase)) return { label: 'Failed', tone: 'danger', description: pipeline.detail }
  if (pipeline.requestedRevision && pipeline.requestedRevision !== pipeline.observedRevision) return { label: 'Deploying', tone: 'warning', description: pipeline.detail }
  if (phase === 'ready') return { label: readiness.production.url ? 'Live' : 'Deployed', tone: 'success', description: pipeline.detail }
  return { label: readiness.production.phase || 'Deploying', tone: 'warning', description: pipeline.detail }
}
