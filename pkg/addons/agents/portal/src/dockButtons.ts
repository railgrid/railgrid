import type { AddonContext } from '@portal/addons/addonContext'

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
  return (ctx.docks?.() ?? [])
    .filter(dock => dock.addon !== ctx.addon)
    .map(dock => ({ addon: dock.addon, displayName: dock.displayName, label: `Open ${dock.displayName} for this thread` }))
}

// openDockForPage asks the dock to open for the page the person is on: the
// empty payload is that request by the dock contract (addons/dockContext.ts).
export function openDockForPage(ctx: Pick<AddonContext, 'openDock'>, addon: string): void {
  ctx.openDock?.(addon, {})
}
