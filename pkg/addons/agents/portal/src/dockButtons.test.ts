import { describe, expect, it, vi } from 'vitest'
import buttonsSource from './components/ThreadDockButtons.vue?raw'
import chatSource from './views/AgentChat.vue?raw'
import overlaySource from './views/AgentOverlay.vue?raw'
import { dockButtons, openDockForPage } from './dockButtons'

describe('thread dock buttons', () => {
  it('offers every mounted dock but this add-on its own, by catalog name', () => {
    const ctx = {
      addon: 'agents',
      docks: () => [
        { addon: 'agents', displayName: 'Agents' },
        { addon: 'notes', displayName: 'Notes' },
        { addon: 'board', displayName: 'Team board' },
      ],
    }
    expect(dockButtons(ctx)).toEqual([
      { addon: 'notes', displayName: 'Notes', label: 'Open Notes for this thread' },
      { addon: 'board', displayName: 'Team board', label: 'Open Team board for this thread' },
    ])
  })

  it('offers nothing without docks, or from a console that lists none', () => {
    expect(dockButtons({ addon: 'agents', docks: () => [] })).toEqual([])
    expect(dockButtons({ addon: 'agents' })).toEqual([])
  })

  it('drops empty addon names and falls back to the addon name when displayName is missing', () => {
    const ctx = {
      addon: 'agents',
      docks: () => [
        { addon: '', displayName: 'Ignored' },
        { addon: 'notes', displayName: '' },
      ],
    }
    expect(dockButtons(ctx)).toEqual([
      { addon: 'notes', displayName: 'notes', label: 'Open notes for this thread' },
    ])
  })

  it('asks the dock to open for the page on view with an empty payload', () => {
    const openDock = vi.fn()
    openDockForPage({ openDock }, 'notes')
    expect(openDock).toHaveBeenCalledWith('notes', {})
    expect(() => openDockForPage({}, 'notes')).not.toThrow()
  })

  it('sits in the thread header of a saved thread, and not in the overlay', () => {
    expect(chatSource).toMatch(/<ThreadDockButtons v-if="!sideQuestion && !drilledBreadcrumb && sessionID" :ctx="liveCtx" \/>/)
    expect(overlaySource).not.toMatch(/ThreadDockButtons|dockButtons/)
    expect(buttonsSource).toMatch(/:aria-label="button\.label"/)
    expect(buttonsSource).toMatch(/@click="openDockForPage\(ctx, button\.addon\)"/)
  })
})
