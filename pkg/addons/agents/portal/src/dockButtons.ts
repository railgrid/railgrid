import type { AddonContext } from '@portal/addons/addonContext'
import { mountedDocks, openDockForPage } from '@portal/portalkit/workbenchChrome'

export { openDockForPage }

// DockButton is one dock the thread header offers to open beside the thread.
export interface DockButton {
  addon: string
  displayName: string
  label: string
}

// dockButtons are the docks mounted in the workspace (ctx.docks), other than
// this add-on's own, as buttons. The header names none of them: whatever
// docks the workspace has, each gets a button with its catalog name.
export function dockButtons(ctx: Pick<AddonContext, 'addon' | 'docks'>): DockButton[] {
  return mountedDocks(ctx).map(dock => ({
    addon: dock.addon,
    displayName: dock.displayName,
    label: `Open ${dock.displayName} for this thread`,
  }))
}
