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

/** The visual gap used by the toast renderer when no chrome is present. */
export const TOAST_EDGE_GAP_PX = 16

/**
 * Convert the layout-inset contract to pixels. The navigation composable
 * publishes px values today; invalid or future non-px values fail closed to
 * zero so a malformed preference cannot move notifications off-screen.
 */
export function parsePixelLength(value: string): number {
  const match = /^(-?\d+(?:\.\d+)?)px$/i.exec(value.trim())
  if (!match) return 0
  const parsed = Number(match[1])
  return Number.isFinite(parsed) ? Math.max(0, parsed) : 0
}

/** Compute the root toast clearance from the bottom navigation inset. */
export function toastBottomOffsetPx(navigationBottom: string): number {
  return parsePixelLength(navigationBottom) + TOAST_EDGE_GAP_PX
}
