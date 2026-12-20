/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// The geometry between the console's chrome, the add-on docks over it
// (addons/dockContext.ts) and the routed page: what a dock is told to keep
// clear (its insets), and how the page makes room for the panels a dock
// attaches to the sides (its reservation). Pure, so the console's layout and
// the docks compute it the same way.

import { AGENTS_LAUNCHER_RESERVE_PX, MIN_PAGE_WIDTH_PX } from './overlayResize'

export interface DockEdges {
  left: number
  right: number
}

export interface DockInsets {
  top: number
  right: number
  bottom: number
  left: number
  // bottomRight is the width the console's own corner button, the Agents
  // launcher, takes at the right end of the bottom edge, measured from the
  // right edge of the page area; 0 when it is not shown.
  bottomRight: number
}

// DockSides are the full-height and full-width insets, without the corner.
export type DockSides = Omit<DockInsets, 'bottomRight'>

export interface DockInsetsInput {
  viewportWidth: number
  // navigation is the room the navigation takes at each edge when docked
  // there: a rail at the left or right, a bar at the top or bottom.
  navigation: DockSides
  // terminalBottom is what the terminal dock takes above the bottom
  // navigation, 0 when it is not shown.
  terminalBottom: number
  agentsPanelWidth: number
  agentsFullscreen: boolean
  launcherVisible: boolean
}

function px(value: number): number {
  return Number.isFinite(value) ? Math.max(0, Math.round(value)) : 0
}

// dockInsets is what the console's own chrome takes at each edge. The sides
// count only what runs the full height or width (the navigation, the Agents
// panel, the terminal dock); the Agents launcher is a button in a corner, so
// it is bottomRight, which only what a dock lines up along the bottom keeps
// clear of. It never depends on what a dock reserved, so a dock attaching a
// panel does not change what it is told, and cannot loop.
export function dockInsets(input: DockInsetsInput): DockInsets {
  const agents = input.agentsFullscreen ? input.viewportWidth : input.agentsPanelWidth
  return {
    top: px(input.navigation.top),
    right: px(input.navigation.right + agents),
    bottom: px(input.navigation.bottom + input.terminalBottom),
    left: px(input.navigation.left),
    bottomRight: input.launcherVisible ? AGENTS_LAUNCHER_RESERVE_PX : 0,
  }
}

// sanitizeEdges turns what a dock passed to reserve() into whole,
// non-negative pixels; anything that is not a finite number is 0.
export function sanitizeEdges(edges: unknown): DockEdges {
  const value = (edges && typeof edges === 'object' ? edges : {}) as Record<string, unknown>
  const side = (raw: unknown) => (typeof raw === 'number' ? px(raw) : 0)
  return { left: side(value.left), right: side(value.right) }
}

export function sumEdges(list: Iterable<DockEdges>): DockEdges {
  const total = { left: 0, right: 0 }
  for (const edges of list) {
    total.left += edges.left
    total.right += edges.right
  }
  return total
}

// clampReservation shrinks the reserved sides, in proportion, so the page
// keeps at least minPageWidth between the insets. A dock that draws its
// panels wider than this is laid over the page for the difference.
export function clampReservation(
  reserved: DockEdges,
  insets: Pick<DockInsets, 'left' | 'right'>,
  viewportWidth: number,
  minPageWidth = MIN_PAGE_WIDTH_PX,
): DockEdges {
  const left = px(reserved.left)
  const right = px(reserved.right)
  const room = Math.max(0, px(viewportWidth) - insets.left - insets.right - minPageWidth)
  if (left + right <= room) return { left, right }
  const scale = room / (left + right)
  return { left: Math.floor(left * scale), right: Math.floor(right * scale) }
}

export interface PageMarginsInput {
  // reserved is the sum of every dock's reservation.
  reserved: DockEdges
  insets: DockInsets
  // navigation is the room of a navigation rail at the left or right, which
  // the page already sits beside.
  navigation: DockEdges
  // agentsPanelWidth is the open Agents panel, which the page already gives
  // up at the right.
  agentsPanelWidth: number
  viewportWidth: number
}

// pageMargins are the margins the console's main area takes, beside the
// navigation, so the page is laid out beside the docks' attached panels
// rather than under them. A dock places a right panel so it ends at
// insets.right, so with one the page also gives up what lies between that
// panel and the navigation: the Agents panel. Without one the page gives up
// only the Agents panel, as it always has. The Agents launcher takes no
// column: it moves left of the reservation (AgentsOverlay.vue), into the
// page's bottom corner, where the page's bottom padding already keeps clear
// of it (AppLayout.vue).
export function pageMargins(input: PageMarginsInput): DockEdges {
  const reserved = clampReservation(input.reserved, input.insets, input.viewportWidth)
  const left = reserved.left > 0 ? Math.max(0, input.insets.left - input.navigation.left) + reserved.left : 0
  const right = reserved.right > 0
    ? Math.max(0, input.insets.right - input.navigation.right) + reserved.right
    : px(input.agentsPanelWidth)
  return { left, right }
}
