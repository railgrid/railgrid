import type { DevelopmentTemplate, ProjectSummary } from './projectsApi'

export type ProjectThumbnailArchetype =
  | 'addon-console'
  | 'addon-database'
  | 'addon-backend'
  | 'worker'
  | 'cron'
  | 'api'
  | 'service'
  | 'sandbox'
  | 'webapp'
  | 'unconfigured'

export type ProjectThumbnailTint = 'violet' | 'sky' | 'amber' | 'indigo' | 'emerald' | 'muted'

export interface ProjectThumbnailDescriptor {
  archetype: ProjectThumbnailArchetype
  supportsScreenshot: boolean
  badgeLabel: string | null
  tint: ProjectThumbnailTint
  storageChips: string[]
  hasDatabase: boolean
  hasCache: boolean
  hasReconciler: boolean
  hasEndpoints: boolean
}

const TINT_TOKEN_STYLES: Record<ProjectThumbnailTint, { color: string; background: string }> = {
  violet: {
    color: 'var(--addon-tint-violet, #8b6bff)',
    background: 'var(--addon-tint-violet-bg, rgba(139, 107, 255, 0.16))',
  },
  indigo: {
    color: 'var(--addon-tint-indigo, #818cf8)',
    background: 'var(--addon-tint-indigo-bg, rgba(129, 140, 248, 0.16))',
  },
  sky: {
    color: 'var(--addon-tint-sky, #38bdf8)',
    background: 'var(--addon-tint-sky-bg, rgba(56, 189, 248, 0.15))',
  },
  emerald: {
    color: 'var(--addon-tint-emerald, #2fd6a0)',
    background: 'var(--addon-tint-emerald-bg, rgba(47, 214, 160, 0.14))',
  },
  amber: {
    color: 'var(--addon-tint-amber, #f0a63a)',
    background: 'var(--addon-tint-amber-bg, rgba(240, 166, 58, 0.14))',
  },
  muted: {
    color: 'var(--color-text-secondary, #8a8ca6)',
    background: 'var(--color-surface-overlay, #171927)',
  },
}

/** Map a thumbnail archetype tint to the host console's theme tokens. */
export function tintTokenStyles(tint: ProjectThumbnailTint): { color: string; background: string } {
  return TINT_TOKEN_STYLES[tint]
}

/**
 * Classify a project card's visual archetype and screenshot eligibility strictly
 * from its template's declared `spec.provides` capabilities (never by template name).
 */
export function classifyProjectThumbnail(
  project: Pick<ProjectSummary, 'template'>,
  template?: DevelopmentTemplate | null,
  options?: { isAddon?: boolean },
): ProjectThumbnailDescriptor {
  const provides = template?.provides
  const compute = new Set(provides?.compute ?? [])
  const persistence = new Set(provides?.persistence ?? [])
  const ui = new Set(provides?.userInterface ?? [])

  const hasDatabase = persistence.has('RelationalDatabase') || persistence.has('DatabaseConnection')
  const hasCache = persistence.has('Cache') || persistence.has('CacheConnection')
  const storageChips: string[] = []
  if (hasDatabase) storageChips.push('Postgres')
  if (hasCache) storageChips.push('Redis')
  if (persistence.has('Files') && storageChips.length < 2) storageChips.push('Files')

  const hasReconciler = compute.has('BackgroundReconciler')
  const hasEndpoints = compute.has('AddonEndpoints')

  if (!project.template?.trim() && !options?.isAddon) {
    return {
      archetype: 'unconfigured',
      supportsScreenshot: false,
      badgeLabel: null,
      tint: 'muted',
      storageChips,
      hasDatabase,
      hasCache,
      hasReconciler,
      hasEndpoints,
    }
  }

  if (options?.isAddon || compute.has('AddonServer') || ui.has('ConsolePages')) {
    const archetype: ProjectThumbnailArchetype =
      hasReconciler || hasEndpoints
        ? 'addon-backend'
        : hasDatabase
          ? 'addon-database'
          : 'addon-console'

    return {
      archetype,
      supportsScreenshot: false,
      badgeLabel: 'Add-on',
      tint: 'violet',
      storageChips,
      hasDatabase,
      hasCache,
      hasReconciler,
      hasEndpoints,
    }
  }

  if (ui.has('Website')) {
    return {
      archetype: 'webapp',
      supportsScreenshot: true,
      badgeLabel: null,
      tint: 'emerald',
      storageChips,
      hasDatabase,
      hasCache,
      hasReconciler,
      hasEndpoints,
    }
  }

  if (ui.has('None') || (template != null && template.browserPreview === false && !ui.has('Website'))) {
    let archetype: ProjectThumbnailArchetype = 'api'
    let badgeLabel = 'Headless API'
    let tint: ProjectThumbnailTint = 'indigo'

    if (compute.has('Worker')) {
      archetype = 'worker'
      badgeLabel = 'Worker'
      tint = 'sky'
    } else if (compute.has('ScheduledJob')) {
      archetype = 'cron'
      badgeLabel = 'Scheduled Job'
      tint = 'amber'
    } else if (compute.has('Sandbox')) {
      archetype = 'sandbox'
      badgeLabel = 'Sandbox'
      tint = 'indigo'
    } else if (compute.has('PackagedService')) {
      archetype = 'service'
      badgeLabel = 'Service'
      tint = 'emerald'
    }

    return {
      archetype,
      supportsScreenshot: false,
      badgeLabel,
      tint,
      storageChips,
      hasDatabase,
      hasCache,
      hasReconciler,
      hasEndpoints,
    }
  }

  return {
    archetype: 'webapp',
    supportsScreenshot: true,
    badgeLabel: null,
    tint: 'muted',
    storageChips,
    hasDatabase,
    hasCache,
    hasReconciler,
    hasEndpoints,
  }
}
