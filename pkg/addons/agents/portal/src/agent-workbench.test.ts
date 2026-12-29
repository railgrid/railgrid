import { describe, expect, it } from 'vitest'
import {
  bindSideQuestionTabSession,
  buildPromoteSideQuestionSettings,
  createDefaultAgentWorkbenchState,
  dismissAgentWorkbenchLauncher,
  enrichWorkbenchForProject,
  formatSideQuestionHeading,
  isAttachmentTab,
  openAgentWorkbenchLauncher,
  openAgentWorkbenchTab,
  openAttachmentTab,
  openSideQuestionTab,
  openSubagentTab,
  openUIMockTab,
  reorderAgentWorkbenchTab,
  selectAgentWorkbenchLauncherExistingTab,
  stripAttachmentTabs,
  stripProjectWorkbenchTabs,
  stripSideQuestionTabs,
  stripSubagentTabs,
  stripUIMockTabs,
  updateSideQuestionTabTitle,
} from './agent-workbench'

describe('agent workbench project defaults', () => {
  it('starts without pre-populated Config or extra tabs beside launcher', () => {
    const state = createDefaultAgentWorkbenchState()
    expect(state.tabs.map(tab => tab.id)).toEqual(['launcher'])
    expect(state.tabs[0]?.closeable).toBe(false)
    expect(state.activeTabID).toBe('launcher')

    const withSideQuestion = openSideQuestionTab(state, {
      parentSessionId: 'main-1',
      parentItemSeq: 1,
      draftKey: 'sq-1',
    })
    expect(withSideQuestion.tabs.map(tab => tab.id)).toEqual(['side-question:sq-1'])
    expect(withSideQuestion.activeTabID).toBe('side-question:sq-1')
  })

  it('opens only the Preview tab by default when binding a project', () => {
    const state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState())
    expect(state.tabs.map(tab => tab.id)).toEqual(['preview'])
    expect(state.activeTabID).toBe('preview')

    const stripped = stripProjectWorkbenchTabs(state)
    expect(stripped.tabs.map(tab => tab.id)).toEqual(['launcher'])
    expect(stripped.activeTabID).toBe('launcher')
  })

  it('includes the requested project tab alongside Preview when specified', () => {
    const state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState(), 'code')
    expect(state.tabs.map(tab => tab.id)).toEqual(['preview', 'code'])
    expect(state.activeTabID).toBe('code')
  })

  it('still allows opening Code, Publishing, History, and other project tabs on demand', () => {
    let state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState())
    state = openAgentWorkbenchTab(state, 'code')
    state = openAgentWorkbenchTab(state, 'publishing')
    state = openAgentWorkbenchTab(state, 'history')
    expect(state.tabs.map(tab => tab.id)).toEqual([
      'preview',
      'code',
      'publishing',
      'history',
    ])
    expect(state.activeTabID).toBe('history')
  })
})

describe('agent workbench side question tabs', () => {
  it('supports multiple concurrent side question tabs, preserves tab id on session bind, deduplicates reopen, and strips on thread switch', () => {
    let state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState())
    state = openSideQuestionTab(state, {
      parentSessionId: 'main-1',
      parentItemSeq: 12,
      draftKey: 'sq-draft-1',
      initialPrompt: 'Why is this failing?',
      initialModel: 'gpt-primary',
      initialReasoningEffortByModel: { 'gpt-primary': 'high' },
    })
    state = openSideQuestionTab(state, {
      parentSessionId: 'main-1',
      parentItemSeq: 12,
      draftKey: 'sq-draft-2',
    })

    expect(state.tabs.map(t => t.id)).toEqual([
      'preview',
      'side-question:sq-draft-1',
      'side-question:sq-draft-2',
    ])
    expect(state.activeTabID).toBe('side-question:sq-draft-2')

    // Binding session id updates title and sessionId while keeping tab.id stable.
    state = bindSideQuestionTabSession(state, 'side-question:sq-draft-1', 'sq-sess-1', 'Why is this failing?')
    expect(state.tabs.find(t => t.id === 'side-question:sq-draft-1')?.sideQuestion?.sessionId).toBe('sq-sess-1')
    expect(state.tabs.find(t => t.id === 'side-question:sq-draft-1')?.title).toBe('Why is this failing?')

    // Reopening the same side-question session activates the existing tab rather than duplicating it.
    state = openSideQuestionTab(state, {
      parentSessionId: 'main-1',
      parentItemSeq: 12,
      sessionId: 'sq-sess-1',
      title: 'Why is this failing?',
    })
    expect(state.tabs.filter(t => t.kind === 'side-question')).toHaveLength(2)
    expect(state.activeTabID).toBe('side-question:sq-draft-1')

    state = updateSideQuestionTabTitle(state, 'side-question:sq-draft-1', 'Root cause check')
    expect(state.tabs.find(t => t.id === 'side-question:sq-draft-1')?.title).toBe('Root cause check')

    // Enriching for project retains open side-question tabs.
    const enriched = enrichWorkbenchForProject(state, 'preview')
    expect(enriched.tabs.some(t => t.id === 'side-question:sq-draft-1')).toBe(true)

    // Stripping on main-thread switch drops side questions belonging to main-1.
    const stripped = stripSideQuestionTabs(state, 'main-2')
    expect(stripped.tabs.some(t => t.kind === 'side-question')).toBe(false)
    expect(stripped.activeTabID).toBe('preview')

    // Opening with initialDraftParts seeds quote parts on the tab without overwriting title with prompt text.
    const withQuote = openSideQuestionTab(createDefaultAgentWorkbenchState(), {
      parentSessionId: 'main-1',
      parentItemSeq: 14,
      initialDraftParts: [
        { type: 'quote', text: 'Gemini 4 Carbon' },
        { type: 'text', text: ' ' },
      ],
    })
    const quoteTab = withQuote.tabs.find(t => t.kind === 'side-question')
    expect(quoteTab?.title).toBe('New Side Question')
    expect(quoteTab?.sideQuestion?.initialDraftParts).toEqual([
      { type: 'quote', text: 'Gemini 4 Carbon' },
      { type: 'text', text: ' ' },
    ])
  })

  it('formats side question headings without double-prefixing and builds promoted conversation settings', () => {
    expect(formatSideQuestionHeading('whoa re you?')).toBe('Side Question: whoa re you?')
    expect(formatSideQuestionHeading('Side Question: Thread Progress')).toBe('Side Question: Thread Progress')
    expect(formatSideQuestionHeading('side question: lowercase')).toBe('side question: lowercase')
    expect(formatSideQuestionHeading('New Side Question')).toBe('Side Question')
    expect(formatSideQuestionHeading('Side Question')).toBe('Side Question')
    expect(formatSideQuestionHeading('   ')).toBe('Side Question')

    expect(
      buildPromoteSideQuestionSettings({
        kind: 'side-question',
        parentSessionId: 'main-1',
        parentItemSeq: 12,
        project: 'cat-club',
        folder: 'Research',
        reasoningEffortByModel: { 'gpt-primary': 'high' },
      }),
    ).toEqual({
      project: 'cat-club',
      folder: 'Research',
      reasoningEffortByModel: { 'gpt-primary': 'high' },
    })
  })
})

describe('agent workbench ui-mock tabs', () => {
  it('opens and updates ui-mock tabs in place by uiId and strips them when switching threads', () => {
    let state = createDefaultAgentWorkbenchState()
    state = openUIMockTab(state, { parentSessionId: 'main-1', uiId: 'checkout', title: 'Checkout v1' })
    expect(state.tabs.map(t => t.id)).toEqual(['ui-mock:checkout'])
    expect(state.activeTabID).toBe('ui-mock:checkout')

    // Updating same uiId replaces title without spawning a duplicate tab.
    state = openUIMockTab(state, { parentSessionId: 'main-1', uiId: 'checkout', title: 'Checkout v2' })
    expect(state.tabs).toHaveLength(1)
    expect(state.tabs[0]?.title).toBe('Checkout v2')

    const enriched = enrichWorkbenchForProject(state, 'preview')
    expect(enriched.tabs.some(t => t.id === 'ui-mock:checkout')).toBe(true)

    const stripped = stripUIMockTabs(state, 'main-2')
    expect(stripped.tabs.map(t => t.id)).toEqual(['launcher'])
  })

  it('opens, updates, enriches, and strips closeable Subagent workbench tabs', () => {
    let state = createDefaultAgentWorkbenchState()
    state = openSubagentTab(state, { parentSessionId: 'main-1', subagentId: 'sub-1', title: 'Verification Researcher' })
    expect(state.activeTabID).toBe('subagent:sub-1')
    expect(state.tabs.map(t => t.id)).toEqual(['subagent:sub-1'])
    expect(state.tabs[0]?.closeable).toBe(true)

    state = openSubagentTab(state, { parentSessionId: 'main-1', subagentId: 'sub-1', title: 'Updated Role' })
    expect(state.tabs).toHaveLength(1)
    expect(state.tabs[0]?.title).toBe('Updated Role')

    const enriched = enrichWorkbenchForProject(state, 'preview')
    expect(enriched.tabs.some(t => t.id === 'subagent:sub-1')).toBe(true)

    const stripped = stripSubagentTabs(state, 'main-2')
    expect(stripped.tabs.map(t => t.id)).toEqual(['launcher'])
  })

  it('opens, updates, enriches, and strips closeable Attachment workbench tabs', () => {
    let state = createDefaultAgentWorkbenchState()
    state = openAttachmentTab(state, {
      parentSessionId: 'main-1',
      attachmentId: 'att-1',
      title: 'Pasted text',
      filename: 'pasted-text.txt',
    })
    expect(state.activeTabID).toBe('attachment:att-1')
    expect(state.tabs.map(t => t.id)).toEqual(['attachment:att-1'])
    expect(isAttachmentTab(state.tabs[0]!)).toBe(true)
    expect(state.tabs[0]?.closeable).toBe(true)

    state = openAttachmentTab(state, {
      parentSessionId: 'main-1',
      attachmentId: 'att-1',
      title: 'Updated Notes',
      filename: 'pasted-text.txt',
    })
    expect(state.tabs).toHaveLength(1)
    expect(state.tabs[0]?.title).toBe('Updated Notes')

    const enriched = enrichWorkbenchForProject(state, 'preview')
    expect(enriched.tabs.some(t => t.id === 'attachment:att-1')).toBe(true)

    const stripped = stripAttachmentTabs(state, 'main-2')
    expect(stripped.tabs.map(t => t.id)).toEqual(['launcher'])
  })
})

describe('agent workbench launcher lifecycle', () => {
  it('closes launcher and restores previous tab on dismiss, and no-ops when sole tab', () => {
    const sole = createDefaultAgentWorkbenchState()
    expect(dismissAgentWorkbenchLauncher(sole, 'preview')).toEqual(sole)

    let state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState(), 'code')
    state = openAgentWorkbenchTab(state, 'history')
    state = openAgentWorkbenchLauncher(state)
    expect(state.tabs.map(t => t.id)).toEqual(['preview', 'code', 'history', 'launcher'])
    expect(state.activeTabID).toBe('launcher')

    // Restores explicit preferredTabID rather than jumping to tabs[0].
    const dismissedPreferred = dismissAgentWorkbenchLauncher(state, 'code')
    expect(dismissedPreferred.tabs.map(t => t.id)).toEqual(['preview', 'code', 'history'])
    expect(dismissedPreferred.activeTabID).toBe('code')

    // Falls back to preceding tab when preferredTabID is absent.
    const dismissedFallback = dismissAgentWorkbenchLauncher(state)
    expect(dismissedFallback.tabs.map(t => t.id)).toEqual(['preview', 'code', 'history'])
    expect(dismissedFallback.activeTabID).toBe('history')
  })

  it('closes launcher when selecting an already-open dynamic tab', () => {
    let state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState())
    state = openUIMockTab(state, { parentSessionId: 'main-1', uiId: 'checkout', title: 'Checkout' })
    state = openAgentWorkbenchLauncher(state)
    expect(state.tabs.some(t => t.id === 'launcher')).toBe(true)

    const switched = selectAgentWorkbenchLauncherExistingTab(state, 'ui-mock:checkout')
    expect(switched.tabs.some(t => t.id === 'launcher')).toBe(false)
    expect(switched.activeTabID).toBe('ui-mock:checkout')
  })

  it('refuses to drag launcher tab and keeps launcher pinned at the end', () => {
    let state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState(), 'code')
    state = openAgentWorkbenchLauncher(state)
    expect(state.tabs.map(t => t.id)).toEqual(['preview', 'code', 'launcher'])

    const draggedLauncher = reorderAgentWorkbenchTab(state, 'launcher', 'preview', 'before')
    expect(draggedLauncher.tabs.map(t => t.id)).toEqual(['preview', 'code', 'launcher'])

    const droppedAfterLauncher = reorderAgentWorkbenchTab(state, 'preview', 'launcher', 'after')
    expect(droppedAfterLauncher.tabs.map(t => t.id)).toEqual(['code', 'preview', 'launcher'])
  })
})
