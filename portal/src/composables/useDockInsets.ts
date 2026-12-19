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

import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { gettingStartedFocused } from '@/composables/gettingStartedFocus'
import { useLayoutInsets } from '@/composables/useLayoutInsets'
import { parsePixelLength, TOAST_EDGE_GAP_PX, toastBottomOffsetPx } from '@/composables/useToastBottomOffset'
import { clampReservation, dockInsets, type DockEdges, type DockInsets, type DockSides } from '@/lib/dockLayout'
import { useAddonDocksStore } from '@/stores/addonDocks'
import { useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'

const NONE: DockSides = { top: 0, right: 0, bottom: 0, left: 0 }

// useDockInsets is the console chrome a dock keeps clear (lib/dockLayout.ts),
// read from the navigation the active layout publishes (useLayoutInsets), the
// Agents panel or launcher and the terminal dock, and what the docks
// reserved once clamped to leave the page its minimum width. The docks' host,
// the page layout and the Agents launcher all read it, so the page makes room
// exactly where the docks place their panels and the launcher sits beside
// them.
export function useDockInsets() {
  const layout = useLayoutInsets()
  const overlay = useAgentsOverlayStore()
  const terminal = useTerminalSessionsStore()
  const docks = useAddonDocksStore()

  const viewportWidth = ref(typeof window !== 'undefined' ? window.innerWidth : 1280)
  function updateViewport(): void {
    viewportWidth.value = window.innerWidth
  }
  onMounted(() => {
    updateViewport()
    window.addEventListener('resize', updateViewport)
  })
  onBeforeUnmount(() => window.removeEventListener('resize', updateViewport))

  // navigation is the room the docked navigation takes at each edge; a
  // floating navigation takes none. Getting-started focus hides all chrome.
  const navigation = computed<DockSides>(() => {
    if (gettingStartedFocused.value) return NONE
    return {
      top: parsePixelLength(layout.navigationTop ?? '0px'),
      right: parsePixelLength(layout.navigationRight ?? '0px'),
      bottom: parsePixelLength(layout.bottom),
      left: parsePixelLength(layout.navigationLeft ?? '0px'),
    }
  })

  const insets = computed<DockInsets>(() => dockInsets({
    viewportWidth: viewportWidth.value,
    navigation: navigation.value,
    terminalBottom: toastBottomOffsetPx({
      navigationBottom: '0px',
      terminalVisible: terminal.isVisible && !gettingStartedFocused.value,
      terminalSessionCount: terminal.sessions.length,
      terminalHeight: terminal.panelState.height,
      terminalMinimized: terminal.panelState.isMinimized,
      terminalFullscreen: terminal.panelState.isFullscreen,
    }) - TOAST_EDGE_GAP_PX,
    agentsPanelWidth: overlay.sidePanelWidth,
    agentsFullscreen: overlay.sidePanelFullscreen,
    // The launcher is shown only where the Agents add-on is bound; without
    // it nothing is in the corner.
    launcherVisible: overlay.available && overlay.chatLauncherVisible,
  }))

  // reservation is what the docks reserved, clamped as the page margins are
  // (lib/dockLayout.ts pageMargins), so the Agents launcher moves left by
  // exactly the room the page gives the panels.
  const reservation = computed<DockEdges>(() => clampReservation(docks.reserved, insets.value, viewportWidth.value))

  return { viewportWidth, navigation, insets, reservation }
}
