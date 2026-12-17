import ts from 'typescript'
import { describe, expect, it, vi } from 'vitest'
import { isPlainClick } from '@portal/addons/addonLinks'
import type { CitedResource } from '@portal/agentkit/resourceCitations'
import chatMessageSource from './ChatMessage.vue?raw'

const citationSlice = chatMessageSource.match(
  /function isProjectCitation[\s\S]*?(?=\nfunction onBodyClick)/,
)?.[0] ?? ''
const compiledCitation = ts.transpileModule(citationSlice, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function setupCitationHandler(opts: { canOpenProjectInWorkbench: boolean; ctx?: Record<string, unknown> }) {
  const emit = vi.fn()
  const followAddonTarget = vi.fn()
  const props = {
    canOpenProjectInWorkbench: opts.canOpenProjectInWorkbench,
    resourceCitations: { ctx: opts.ctx ?? { basePath: '/o/w/addons/agents', navigateTo: vi.fn() } },
  }
  const handlers = new Function(
    'props', 'emit', 'isPlainClick', 'followAddonTarget',
    `${compiledCitation}
    return { isProjectCitation, openCitation }`,
  )(props, emit, isPlainClick, followAddonTarget)
  return { ...handlers, emit, followAddonTarget, props }
}

function makeCitation(group: string, resource: string, name: string): CitedResource {
  return {
    ref: 'o_f65a23832786',
    object: { group, version: 'v1alpha1', resource, name, uid: 'f65a2383-2786-4000-8000-000000000001' },
    addon: 'agents',
    addonDisplayName: 'Agents',
    label: resource === 'projects' ? 'Project' : 'Resource',
    target: { addon: 'agents', path: `projects/${name}` },
    href: `/o/w/addons/agents/projects/${name}`,
  }
}

function makeMouseEvent(overrides: Partial<MouseEvent> = {}): MouseEvent {
  let defaultPrevented = false
  return {
    button: 0,
    metaKey: false,
    ctrlKey: false,
    shiftKey: false,
    altKey: false,
    ...overrides,
    get defaultPrevented() {
      return defaultPrevented
    },
    preventDefault() {
      defaultPrevented = true
    },
  } as unknown as MouseEvent
}

describe('ChatMessage project citation workbench handoff', () => {
  it('routes plain clicks on project citations to open-project when workbench is enabled', () => {
    expect(citationSlice).toBeTruthy()
    expect(chatMessageSource).toContain('canOpenProjectInWorkbench?: boolean')
    expect(chatMessageSource).toContain("'open-project': [projectName: string]")

    const { openCitation, emit, followAddonTarget, props } = setupCitationHandler({ canOpenProjectInWorkbench: true })
    const event = makeMouseEvent()
    openCitation(makeCitation('apps.ai.railgrid.ai', 'projects', 'chicago-weather'), event)

    expect(event.defaultPrevented).toBe(true)
    expect(emit).toHaveBeenCalledTimes(1)
    expect(emit).toHaveBeenCalledWith('open-project', 'chicago-weather')
    expect(followAddonTarget).not.toHaveBeenCalled()
    expect(props.resourceCitations.ctx).toBeTruthy()
  })

  it('preserves modified and middle clicks so users can still open projects in a new tab', () => {
    const projectRef = makeCitation('apps.ai.railgrid.ai', 'projects', 'chicago-weather')
    for (const overrides of [
      { metaKey: true },
      { ctrlKey: true },
      { shiftKey: true },
      { button: 1 },
    ]) {
      const { openCitation, emit, followAddonTarget, props } = setupCitationHandler({ canOpenProjectInWorkbench: true })
      const event = makeMouseEvent(overrides)
      openCitation(projectRef, event)

      expect(event.defaultPrevented).toBe(false)
      expect(emit).not.toHaveBeenCalled()
      expect(followAddonTarget).toHaveBeenCalledTimes(1)
      expect(followAddonTarget).toHaveBeenCalledWith(props.resourceCitations.ctx, projectRef.target, event)
    }
  })

  it('falls through to followAddonTarget for non-project citations or when workbench is unavailable', () => {
    const deckRef = makeCitation('worksuite.railgrid.ai', 'decks', 'deck-123')
    const deckHandler = setupCitationHandler({ canOpenProjectInWorkbench: true })
    const deckEvent = makeMouseEvent()
    deckHandler.openCitation(deckRef, deckEvent)
    expect(deckEvent.defaultPrevented).toBe(false)
    expect(deckHandler.emit).not.toHaveBeenCalled()
    expect(deckHandler.followAddonTarget).toHaveBeenCalledWith(deckHandler.props.resourceCitations.ctx, deckRef.target, deckEvent)

    const projectRef = makeCitation('apps.ai.railgrid.ai', 'projects', 'chicago-weather')
    const overlayHandler = setupCitationHandler({ canOpenProjectInWorkbench: false })
    const overlayEvent = makeMouseEvent()
    overlayHandler.openCitation(projectRef, overlayEvent)
    expect(overlayEvent.defaultPrevented).toBe(false)
    expect(overlayHandler.emit).not.toHaveBeenCalled()
    expect(overlayHandler.followAddonTarget).toHaveBeenCalledWith(overlayHandler.props.resourceCitations.ctx, projectRef.target, overlayEvent)
  })
})
