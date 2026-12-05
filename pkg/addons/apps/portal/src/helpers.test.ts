import { describe, expect, it } from 'vitest'
import { suggestProjectName } from './createProject'
import { appendLogText, developmentStatusSummary, emptyLogBuffer } from './development'
import { memoryFromDrafts, memoryToDrafts } from './memory'
import { parseRoute, pathFor } from './routes'
import { clampSplitPercentForWidth, parseSplitPercent, splitPercentFromPointer, SPLIT_MAX_PERCENT, SPLIT_MIN_PERCENT } from './split'
import { studioDraftFromSpec, studioSpecFromDraft } from './studio'
import { closeWorkbenchTab, createDefaultWorkbenchState, openWorkbenchBuiltInTab, parseWorkbenchState, serializeWorkbenchState } from './workbench'

describe('routes', () => {
  it('round-trips every page', () => {
    for (const route of [
      { kind: 'projects' as const },
      { kind: 'create' as const },
      { kind: 'studio-settings' as const },
      { kind: 'project' as const, name: 'my app' },
      { kind: 'project' as const, name: 'shop', tab: 'publishing' as const },
    ]) {
      expect(parseRoute(pathFor(route))).toEqual(route)
    }
  })

  it('keeps v1 addresses', () => {
    expect(parseRoute('~projects/shop')).toEqual({ kind: 'project', name: 'shop' })
    expect(parseRoute('~models')).toEqual({ kind: 'studio-settings' })
    expect(parseRoute('shop/unknown')).toEqual({ kind: 'project', name: 'shop' })
  })
})

describe('suggestProjectName', () => {
  it('takes the meaningful words', () => {
    expect(suggestProjectName('Create a feedback tracker that collects requests')).toBe('Feedback Tracker Collects Requests')
    expect(suggestProjectName('   ')).toBe('New project')
  })
})

describe('memory', () => {
  it('reads one item per line, dropping bullets, blanks and duplicates', () => {
    expect(memoryFromDrafts({ goals: '- ship it\n\n* ship it\n  fast  ', requirements: '', constraints: 'no PII' })).toEqual({ goals: ['ship it', 'fast'], requirements: [], constraints: ['no PII'] })
    expect(memoryToDrafts({ goals: ['a', 'b'] })).toEqual({ goals: 'a\nb', requirements: '', constraints: '' })
  })
})

describe('the split', () => {
  it('keeps the conversation at its minimum width', () => {
    expect(clampSplitPercentForWidth(10, 2000)).toBe(SPLIT_MIN_PERCENT)
    expect(clampSplitPercentForWidth(50, 600)).toBe(60)
    expect(clampSplitPercentForWidth(90, 2000)).toBe(SPLIT_MAX_PERCENT)
    expect(splitPercentFromPointer(500, { left: 0, width: 1000 }, 360)).toBe(50)
    expect(parseSplitPercent('nope')).toBe(38)
  })
})

describe('the workbench', () => {
  it('opens, closes and persists tabs', () => {
    let state = openWorkbenchBuiltInTab(createDefaultWorkbenchState(), 'code')
    expect(state.activeTabID).toBe('code')
    state = closeWorkbenchTab(state, 'code')
    expect(state.tabs.map((tab) => tab.id)).toEqual(['preview', 'launcher'])
    const restored = parseWorkbenchState(serializeWorkbenchState(openWorkbenchBuiltInTab(state, 'skills')))
    expect(restored?.activeTabID).toBe('skills')
    expect(parseWorkbenchState('{"tabs":["review","providers"]}')).toBeNull()
  })
})

describe('the development runtime', () => {
  it('summarises an Instance status', () => {
    const summary = developmentStatusSummary({ phase: 'Progressing', message: 'waiting', conditions: [{ type: 'Valid', status: 'True' }, { type: 'Ready', status: 'False', reason: 'Pending', message: 'pod starting' }] })
    expect(summary.phase).toBe('Progressing')
    expect(summary.tone).toBe('warning')
    expect(summary.messages).toEqual(['waiting', 'Ready: pod starting'])
    expect(developmentStatusSummary(null).label).toBe('Status not read yet')
  })

  it('names the development components the verb lists, with any the status lists', () => {
    expect(developmentStatusSummary({ phase: 'Ready', developmentComponents: ['web', 'api'] }).components).toEqual(['api', 'web'])
    expect(developmentStatusSummary({ phase: 'Ready', developmentComponents: ['web'], components: { worker: {}, web: {} } }).components).toEqual(['web', 'worker'])
  })

  it('bounds the log buffer at whole lines', () => {
    let buffer = emptyLogBuffer()
    buffer = appendLogText(buffer, 'line1\nline2\n', 100)
    expect(buffer).toEqual({ text: 'line1\nline2\n', truncated: false })
    buffer = appendLogText(buffer, 'line3\n', 10)
    expect(buffer.truncated).toBe(true)
    expect(buffer.text).toBe('line3\n')
  })
})

describe('the Studio form', () => {
  it('writes only what is not the default', () => {
    const draft = studioDraftFromSpec({ search: { size: 'medium' }, browser: {}, defaultModel: 'gpt' })
    expect(studioSpecFromDraft({ ...draft, browser: { disabled: true, size: '' } })).toEqual({ search: { size: 'medium' }, browser: { disabled: true }, defaultModel: 'gpt' })
    expect(studioSpecFromDraft(studioDraftFromSpec(undefined))).toEqual({ search: {}, browser: {} })
  })
})
