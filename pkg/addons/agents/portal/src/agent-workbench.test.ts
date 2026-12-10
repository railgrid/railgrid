import { describe, expect, it } from 'vitest'
import {
  createDefaultAgentWorkbenchState,
  enrichWorkbenchForProject,
  openAgentWorkbenchTab,
} from './agent-workbench'

describe('agent workbench project defaults', () => {
  it('opens only the Preview tab (plus launcher) by default when binding a project', () => {
    const state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState())
    expect(state.tabs.map(tab => tab.id)).toEqual(['preview', 'launcher'])
    expect(state.activeTabID).toBe('preview')
  })

  it('includes the requested project tab alongside Preview when specified', () => {
    const state = enrichWorkbenchForProject(createDefaultAgentWorkbenchState(), 'code')
    expect(state.tabs.map(tab => tab.id)).toEqual(['preview', 'code', 'launcher'])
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
      'launcher',
    ])
    expect(state.activeTabID).toBe('history')
  })
})
