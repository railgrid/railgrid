import { computed, inject, provide, toValue, type ComputedRef, type InjectionKey, type MaybeRefOrGetter } from 'vue'
import type { AddonContext } from '../addons/addonContext'
import { provideAgentThreadReturn } from './agentThreadReturn'

// DockButton is one dock a workbench header offers to open for the item
// being edited: another add-on's dock mounted in this workspace, known only
// by what the console says of it.
export interface DockButton {
  addon: string
  displayName: string
  open: () => void
}

// dockButtons lists the console's docks other than the current add-on's own.
// An empty payload asks the dock to open for the page the person is on.
export function dockButtons(ctx: AddonContext | null | undefined): DockButton[] {
  const openDock = ctx?.openDock
  if (!ctx || !openDock) return []
  return (ctx.docks?.() ?? [])
    .filter(dock => dock.addon && dock.addon !== ctx.addon)
    .map(dock => ({
      addon: dock.addon,
      displayName: dock.displayName || dock.addon,
      open: () => openDock(dock.addon, {}),
    }))
}

const DOCK_BUTTONS_KEY: InjectionKey<ComputedRef<DockButton[]>> = Symbol('railgrid-dock-buttons')
const SHELL_NAVIGATION_KEY: InjectionKey<ComputedRef<(() => void) | undefined>> = Symbol('railgrid-shell-navigation')

// provideDockButtons is called once, where the element's context arrives,
// so the shared workbench header needs no context of its own.
export function provideDockButtons(source: MaybeRefOrGetter<AddonContext | null | undefined>): void {
  provide(DOCK_BUTTONS_KEY, computed(() => dockButtons(toValue(source))))
}

export function useDockButtons(): ComputedRef<DockButton[]> | null {
  return inject(DOCK_BUTTONS_KEY, null)
}

// provideShellNavigation shares the host's mobile navigation drawer trigger
// (ctx.openNavigation) with full-bleed workbench headers rendered underneath.
export function provideShellNavigation(source: MaybeRefOrGetter<(() => void) | undefined>): void {
  provide(SHELL_NAVIGATION_KEY, computed(() => toValue(source)))
}

export function useShellNavigation(): ComputedRef<(() => void) | undefined> | null {
  return inject(SHELL_NAVIGATION_KEY, null)
}

// provideWorkbenchChrome wires agent-thread return navigation, workspace dock
// buttons, and mobile shell navigation in one call from an add-on's App.vue.
export function provideWorkbenchChrome(source: MaybeRefOrGetter<AddonContext | null | undefined>): void {
  provideAgentThreadReturn(() => toValue(source)?.agentThreadReturn)
  provideDockButtons(source)
  provideShellNavigation(() => toValue(source)?.openNavigation)
}
