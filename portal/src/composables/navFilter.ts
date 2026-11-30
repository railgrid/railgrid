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

export interface FilterableNavChild {
  to: string
  label?: string
}

export interface FilterableNavItem {
  to: string
  label?: string
  children?: FilterableNavChild[]
}

export function normalizeNavFilterQuery(query: string, expanded: boolean): string {
  if (!expanded) return ''
  return query.trim().toLowerCase()
}

export function matchesNavFilter(item: FilterableNavItem, normalizedQuery: string): boolean {
  if (!normalizedQuery) return true
  if ((item.label ?? '').toLowerCase().includes(normalizedQuery)) return true
  return Boolean(item.children?.some((child) => (child.label ?? '').toLowerCase().includes(normalizedQuery)))
}

export function filteredNavChildren<T extends FilterableNavChild>(
  item: { label?: string; children?: T[] },
  normalizedQuery: string,
): T[] {
  const children = item.children ?? []
  if (!normalizedQuery || (item.label ?? '').toLowerCase().includes(normalizedQuery)) return children
  return children.filter((child) => (child.label ?? '').toLowerCase().includes(normalizedQuery))
}

export function shouldHandleQuickSearchShortcut(
  event: { metaKey: boolean; ctrlKey: boolean; key: string; target: EventTarget | null },
  options: { gettingStartedFocused: boolean; isVerticalDock: boolean; filterInputEl: EventTarget | null },
): boolean {
  if (!(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== 'k') return false
  if (options.gettingStartedFocused || !options.isVerticalDock) return false
  const target = event.target as { tagName?: string; isContentEditable?: boolean } | null
  if (
    target
    && target !== options.filterInputEl
    && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.isContentEditable)
  ) {
    return false
  }
  return true
}
