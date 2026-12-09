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

// A right-docked panel has one moving edge. Keep at least 360px for the
// workspace on desktop after navigation; narrow viewports fill the remaining width.
export function maxSidePanelWidth(viewportWidth: number, navigationWidth = 0): number {
  const available = Math.max(0, viewportWidth - navigationWidth)
  if (viewportWidth < 768) return available
  return Math.max(0, Math.min(available * 0.6, available - 360))
}

export function resizeSidePanel(width: number, dx: number, viewportWidth: number, navigationWidth = 0): number {
  const maximum = maxSidePanelWidth(viewportWidth, navigationWidth)
  if (viewportWidth < 768) return maximum
  return Math.min(maximum, Math.max(320, Math.min(width, maximum) - dx))
}
