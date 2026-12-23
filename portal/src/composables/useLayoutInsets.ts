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

import { reactive, readonly } from 'vue'

// The navigation rail's width, collapsed to icons and pinned open. Every
// layout that draws the rail, and everything that keeps clear of it, reads
// these rather than restating them.
export const NAV_RAIL_COLLAPSED_PX = 56
export const NAV_RAIL_EXPANDED_PX = 240
export const NAV_DRAWER_MOBILE_PX = 260
export const MOBILE_HEADER_HEIGHT_PX = 52

// Shared, app-lifetime insets describing how much room the nav chrome
// (side/bottom docks) occupies. AppLayout is the single writer; app-root
// chrome mounted *outside* AppLayout's DOM subtree (the toast host) is a
// reader. A plain reactive singleton is used instead of CSS custom properties
// because those readers live above the router-view boundary and can't
// reliably inherit vars set inside a per-page component.
export interface LayoutInsets {
  left: string
  right: string
  bottom: string
  /** Navigation-only edges, excluding reserved chat width. */
  navigationWidth?: number
  navigationTop?: string
  navigationLeft?: string
  navigationRight?: string
}

export interface LayoutInsetsClaim {
  /** Publish insets. Ignored once a newer claim has taken over. */
  set(next: LayoutInsets): void
  /** Clear the insets, but only while this claim is still the live writer. */
  release(): void
}

const ZERO: LayoutInsets = { left: '0px', right: '0px', bottom: '0px', navigationTop: '0px', navigationLeft: '0px', navigationRight: '0px', navigationWidth: 0 }

const state = reactive<LayoutInsets>({ ...ZERO })

function assign(next: LayoutInsets) {
  state.left = next.left
  state.right = next.right
  state.bottom = next.bottom
  state.navigationWidth = next.navigationWidth ?? 0
  state.navigationTop = next.navigationTop ?? '0px'
  state.navigationLeft = next.navigationLeft ?? '0px'
  state.navigationRight = next.navigationRight ?? '0px'
}

let nextOwner = 0
let activeOwner = 0

// Every page renders its own AppLayout inside <router-view>, so a navigation
// swaps one AppLayout instance for another. Vue runs the outgoing instance's
// `onUnmounted` hooks post-flush, *after* the incoming instance's setup has
// already published its insets; a plain "reset on unmount" therefore wiped
// the live sidebar width.
// Claims make the writer explicit: the newest claim owns the state, and a
// stale one can neither overwrite nor clear it.
export function claimLayoutInsets(): LayoutInsetsClaim {
  const owner = ++nextOwner
  activeOwner = owner
  return {
    set(next) {
      if (activeOwner !== owner) return
      assign(next)
    },
    release() {
      if (activeOwner !== owner) return
      activeOwner = 0
      assign(ZERO)
    },
  }
}

export function useLayoutInsets() {
  return readonly(state)
}
