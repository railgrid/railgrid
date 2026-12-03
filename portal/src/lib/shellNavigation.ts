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

/** A host-shell navigation entry. */
export interface NavItem {
  label: string
  to: string
  icon?: unknown
  exact?: boolean
}

/**
 * Match a route to a shell target. Root is always exact; callers can opt into
 * exact matching for any other parent target.
 */
export function isActiveRoute(routePath: string, targetPath: string, exact = false): boolean {
  if (targetPath === '/' || exact) return routePath === targetPath
  return routePath === targetPath || routePath.startsWith(targetPath + '/')
}
