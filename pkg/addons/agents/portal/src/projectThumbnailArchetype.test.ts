import { describe, expect, it } from 'vitest'
import { classifyProjectThumbnail, tintTokenStyles } from './projectThumbnailArchetype'
import type { DevelopmentTemplate } from './projectsApi'

function makeTemplate(
  name: string,
  provides?: DevelopmentTemplate['provides'],
  browserPreview = true,
): DevelopmentTemplate {
  return {
    name,
    browserPreview,
    provides,
  }
}

describe('classifyProjectThumbnail', () => {
  it('classifies unconfigured projects without a template', () => {
    expect(classifyProjectThumbnail({ template: '' }, null)).toEqual({
      archetype: 'unconfigured',
      supportsScreenshot: false,
      badgeLabel: null,
      tint: 'muted',
      storageChips: [],
      hasDatabase: false,
      hasCache: false,
      hasReconciler: false,
      hasEndpoints: false,
    })
    expect(classifyProjectThumbnail({}, undefined).archetype).toBe('unconfigured')
  })

  it('classifies Add-on flavours from spec.provides or developmentAddon fallback regardless of template name', () => {
    const basic = classifyProjectThumbnail(
      { template: 'in-house-extension' },
      makeTemplate('in-house-extension', {
        persistence: ['WorkspaceObjects'],
        compute: ['AddonServer'],
        userInterface: ['ConsolePages'],
      }),
    )
    expect(basic.archetype).toBe('addon-console')
    expect(basic.supportsScreenshot).toBe(false)
    expect(basic.badgeLabel).toBe('Add-on')
    expect(basic.tint).toBe('violet')

    const withDb = classifyProjectThumbnail(
      { template: 'custom-ops' },
      makeTemplate('custom-ops', {
        persistence: ['WorkspaceObjects', 'RelationalDatabase'],
        compute: ['AddonServer'],
        userInterface: ['ConsolePages'],
      }),
    )
    expect(withDb.archetype).toBe('addon-database')
    expect(withDb.hasDatabase).toBe(true)
    expect(withDb.storageChips).toEqual(['Postgres'])
    expect(withDb.supportsScreenshot).toBe(false)

    const withBackend = classifyProjectThumbnail(
      { template: 'custom-ledger' },
      makeTemplate('custom-ledger', {
        persistence: ['WorkspaceObjects', 'RelationalDatabase'],
        compute: ['AddonServer', 'AddonEndpoints', 'BackgroundReconciler'],
        userInterface: ['ConsolePages'],
      }),
    )
    expect(withBackend.archetype).toBe('addon-backend')
    expect(withBackend.hasReconciler).toBe(true)
    expect(withBackend.hasEndpoints).toBe(true)
    expect(withBackend.badgeLabel).toBe('Add-on')

    const fallbackAddon = classifyProjectThumbnail({ template: 'custom-addon' }, null, { isAddon: true })
    expect(fallbackAddon).toMatchObject({
      archetype: 'addon-console',
      supportsScreenshot: false,
      badgeLabel: 'Add-on',
      tint: 'violet',
    })
  })

  it('classifies headless runtime templates without frontend UI', () => {
    const worker = classifyProjectThumbnail(
      { template: 'worker' },
      makeTemplate('worker', {
        persistence: ['DatabaseConnection', 'CacheConnection'],
        compute: ['Worker'],
        userInterface: ['None'],
      }, false),
    )
    expect(worker).toMatchObject({
      archetype: 'worker',
      supportsScreenshot: false,
      badgeLabel: 'Worker',
      tint: 'sky',
      storageChips: ['Postgres', 'Redis'],
    })

    const cron = classifyProjectThumbnail(
      { template: 'cron-job' },
      makeTemplate('cron-job', {
        persistence: ['DatabaseConnection'],
        compute: ['ScheduledJob'],
        userInterface: ['None'],
      }, false),
    )
    expect(cron).toMatchObject({
      archetype: 'cron',
      supportsScreenshot: false,
      badgeLabel: 'Scheduled Job',
      tint: 'amber',
      storageChips: ['Postgres'],
    })

    const service = classifyProjectThumbnail(
      { template: 'database' },
      makeTemplate('database', {
        persistence: ['RelationalDatabase'],
        compute: ['PackagedService'],
        userInterface: ['None'],
      }, false),
    )
    expect(service).toMatchObject({
      archetype: 'service',
      supportsScreenshot: false,
      badgeLabel: 'Service',
      tint: 'emerald',
      storageChips: ['Postgres'],
    })

    const sandbox = classifyProjectThumbnail(
      { template: 'universal-coding-sandbox' },
      makeTemplate('universal-coding-sandbox', {
        persistence: ['Files'],
        compute: ['Sandbox'],
        userInterface: ['None'],
      }, false),
    )
    expect(sandbox).toMatchObject({
      archetype: 'sandbox',
      supportsScreenshot: false,
      badgeLabel: 'Sandbox',
      tint: 'indigo',
      storageChips: ['Files'],
    })

    const headlessApi = classifyProjectThumbnail(
      { template: 'webhook-api' },
      makeTemplate('webhook-api', {
        persistence: ['None'],
        compute: ['BackendTier'],
        userInterface: ['None'],
      }, false),
    )
    expect(headlessApi).toMatchObject({
      archetype: 'api',
      supportsScreenshot: false,
      badgeLabel: 'Headless API',
      tint: 'indigo',
    })
  })

  it('keeps screenshot support for Website templates and unknown/unloaded templates', () => {
    const app = classifyProjectThumbnail(
      { template: 'application' },
      makeTemplate('application', {
        persistence: ['RelationalDatabase'],
        compute: ['WebServer', 'BackendTier'],
        userInterface: ['Website'],
      }),
    )
    expect(app).toMatchObject({
      archetype: 'webapp',
      supportsScreenshot: true,
      badgeLabel: null,
      tint: 'emerald',
    })

    const simple = classifyProjectThumbnail(
      { template: 'simple-webapp' },
      makeTemplate('simple-webapp', {
        persistence: ['DatabaseConnection', 'CacheConnection'],
        compute: ['WebServer'],
        userInterface: ['Website'],
      }),
    )
    expect(simple.archetype).toBe('webapp')
    expect(simple.supportsScreenshot).toBe(true)

    const unloaded = classifyProjectThumbnail({ template: 'addon' }, null)
    expect(unloaded).toMatchObject({
      archetype: 'webapp',
      supportsScreenshot: true,
      badgeLabel: null,
      tint: 'muted',
    })

    const operatorNoProvides = classifyProjectThumbnail(
      { template: 'custom-site' },
      makeTemplate('custom-site', undefined, true),
    )
    expect(operatorNoProvides.supportsScreenshot).toBe(true)
  })

  it('exposes CSS token styles for every tint', () => {
    expect(tintTokenStyles('violet').color).toContain('--addon-tint-violet')
    expect(tintTokenStyles('muted').color).toContain('--color-text-secondary')
  })
})
