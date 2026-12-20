// The dock's host contract: what the console tells an add-on's element when
// it mounts it over every page of a workspace that has bound the add-on
// (components/AddonDocks.vue), because its Addon says spec.ui.dock, rather
// than as the add-on's own page.
//
// It is the same element, loaded through the same trusted-script path
// (addonScript.ts), with the same railgridContext: the workspace, the
// signed-in person's fetch, navigateTo, resourceRoutes. The dock is one more
// field of that context, `dock`. With it set the element draws a launcher
// and its own floating windows instead of a page: its subPath is empty and
// its navigate leaves the address bar alone. The console's layer over the
// page is fixed, full viewport and lets pointer events through; the element
// positions what it shows with `position: fixed`, sets `pointer-events: auto`
// on it, and keeps clear of `insets`.
//
// A dock can also attach panels to the left and right edge, like a side menu
// bar, rather than float over the page. It places them itself, inside the
// insets, and tells the console how wide they are with `reserve`; the console
// then lays the page out beside them (lib/dockLayout.ts), shrinking what it
// gives them so the page keeps a minimum width. Insets never include a
// reservation, so reserving does not change what the dock is told. Several
// docks reserving the same side are out of scope: the console makes room for
// their sum, but each places its panel at the same inset, so they overlap.
//
// The element stays mounted across navigation for as long as the workspace
// is open; it ends with the workspace, the cluster or the person.
//
// Any context, page or dock, reaches the docks through three fields of
// AddonContext: `docks()` lists the docks mounted in the workspace now (so a
// page can offer a button for each without knowing any add-on by name),
// `dockAvailable(addon)` asks about one, and `openDock(addon, payload)` hands
// one a request, which arrives as `dock.pendingOpen`. What a payload means is
// up to the dock, with one convention every dock follows: an empty payload,
// `openDock(addon, {})`, asks it to open for the page the person is on (read
// from `dock.pageContext()`). That is what a generic button sends.

import type { PageContext } from './pageContext'

export interface DockMember {
  user: string            // the tenancy user name
  rbacIdentity?: string   // the identity kcp knows them by (what a server stamps as "author")
  email?: string
  displayName?: string
}

export interface DockOpenRequest {
  id: number              // increases with every request
  payload: unknown        // whatever the calling page passed to ctx.openDock
}

export interface AddonDock {
  // pageContext is what the person is looking at now, or null. The console
  // sets a new context when the route changes, so reading it when the
  // context changes is enough to follow the page.
  pageContext: () => PageContext | null
  // insets are the pixels at each edge of the viewport taken by the console's
  // own chrome, which the dock must keep clear. top, right, bottom and left
  // count only chrome that runs the full height or width: the top bar, the
  // navigation, the agents panel, the terminal dock. bottomRight is the
  // width the console's own corner button (the agents launcher) takes at the
  // right end of the bottom edge, 0 when it is not shown. What the dock lines
  // up along the bottom (its launcher, chips, the default row of floating
  // windows) keeps that much clear, measured from the right edge of the page
  // area: insets.right plus the dock's own right panel; the console moves its
  // launcher there, left of what the docks reserved. Panels ignore it. The
  // insets never include what this or another dock reserved.
  insets: { top: number; right: number; bottom: number; left: number; bottomRight: number }
  // reserve tells the console how wide the panels are that this dock has
  // attached to the left and right edge (0 for none), so the page is laid
  // out beside them instead of under them. The dock places its panels itself,
  // inside the insets: a left panel starts at insets.left, a right panel ends
  // at insets.right, flush with the viewport's edge or the agents panel or
  // navigation there. The console forgets the reservation when the dock is
  // unmounted.
  reserve?: (edges: { left: number; right: number }) => void
  // pendingOpen is a request from a page (ctx.openDock) not yet consumed.
  pendingOpen?: DockOpenRequest | null
  consumeOpen?: (id: number) => void
}
