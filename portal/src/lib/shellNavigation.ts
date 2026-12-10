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
  iconName?: 'studio' | 'threads' | 'projects' | 'agents'
  exact?: boolean
  /** Path prefixes that must NOT mark this entry active (e.g. sub-routes promoted to top-level nav). */
  excludePrefixes?: readonly string[]
  /** An add-on's logo, an inline image, shown in place of an icon. */
  logo?: string
  /** Optional count badge shown on the right when expanded. */
  badgeKey?: 'agents'
  /** The entry's sections, listed below it where the navigation has room. */
  children?: NavItem[]
}

/** Entries that belong together; a divider or section label separates groups. */
export interface NavGroup {
  key: string
  label?: string
  items: NavItem[]
}

/** What the navigation needs of an add-on the workspace has bound with pages. */
export interface NavAddon {
  name: string
  displayName: string
  logo?: string
  requires?: readonly string[]
  pages?: readonly { displayName: string; path: string }[]
}

/**
 * Match a route to a shell target. Root is always exact; callers can opt into
 * exact matching for any other parent target, or exclude promoted sub-prefixes.
 */
export function isActiveRoute(
  routePath: string,
  targetPath: string,
  exact = false,
  excludePrefixes?: readonly string[],
): boolean {
  if (excludePrefixes?.some(p => routePath === p || routePath.startsWith(p + '/'))) {
    return false
  }
  if (targetPath === '/' || exact) return routePath === targetPath
  return routePath === targetPath || routePath.startsWith(targetPath + '/')
}

/**
 * The add-ons' part of the navigation:
 * - When `agents` is bound:
 *   1. `top` (unlabeled, right under Home): `Threads` (`/addons/agents/threads`)
 *   2. `work` (divider `WORK`): `Projects` (`/addons/agents/projects`) + other non-required work add-ons
 *   3. `workspace` (divider `WORKSPACE`): `Agents` (`/addons/agents`) + required/platform add-ons
 * - Otherwise: `work` (`WORK`) and `workspace` (`WORKSPACE`).
 */
export function addonNavGroups(addons: readonly NavAddon[], scope: (path: string) => string): NavGroup[] {
  const bound = new Set(addons.map(addon => addon.name))
  const required = new Set<string>()
  for (const addon of addons) {
    for (const name of addon.requires ?? []) if (bound.has(name) && name !== addon.name) required.add(name)
  }
  const item = (addon: NavAddon): NavItem => {
    const base = `/addons/${addon.name}`
    const children = (addon.pages ?? []).map(page => ({ label: page.displayName, to: scope(`${base}/${page.path}`) }))
    return { label: addon.displayName, to: scope(base), ...(addon.logo ? { logo: addon.logo } : {}), ...(children.length ? { children } : {}) }
  }

  const agentsAddon = addons.find(a => a.name === 'agents')
  const topItems: NavItem[] = []
  const workItems: NavItem[] = []
  const workspaceItems: NavItem[] = []

  if (agentsAddon) {
    topItems.push({
      label: 'Threads',
      to: scope('/addons/agents/threads'),
      iconName: 'threads',
    })
    workItems.push({
      label: 'Projects',
      to: scope('/addons/agents/projects'),
      iconName: 'projects',
    })
  }

  for (const addon of addons) {
    if (required.has(addon.name)) continue
    if (addon.name === 'agents' || (addon.name === 'apps' && agentsAddon)) continue
    workItems.push(item(addon))
  }

  if (agentsAddon) {
    const agentChildren = (agentsAddon.pages ?? [])
      .filter(page => page.path !== 'projects' && page.path !== 'threads')
      .map(page => ({ label: page.displayName, to: scope(`/addons/agents/${page.path}`) }))
    workspaceItems.push({
      label: 'Agents',
      to: scope('/addons/agents'),
      ...(agentsAddon.logo ? { logo: agentsAddon.logo } : { iconName: 'agents' }),
      excludePrefixes: [scope('/addons/agents/threads'), scope('/addons/agents/projects')],
      badgeKey: 'agents',
      ...(agentChildren.length ? { children: agentChildren } : {}),
    })
  }

  for (const addon of addons) {
    if (required.has(addon.name) && addon.name !== 'agents') workspaceItems.push(item(addon))
  }

  const groups: NavGroup[] = [
    { key: 'top', items: topItems },
    { key: 'work', label: 'WORK', items: workItems },
    { key: 'workspace', label: 'WORKSPACE', items: workspaceItems },
  ]
  return groups.filter(group => group.items.length > 0)
}

/** The child the route is in, if any. */
export function activeChild(routePath: string, item: NavItem): NavItem | undefined {
  return item.children?.find(child => isActiveRoute(routePath, child.to))
}

/**
 * Narrow groups to a search: an entry stays, with all its sections, when its
 * own label matches; otherwise it stays with the sections that match.
 */
export function filterNavGroups(groups: readonly NavGroup[], query: string): NavGroup[] {
  const q = query.trim().toLowerCase()
  if (!q) return [...groups]
  const matches = (label: string) => label.toLowerCase().includes(q)
  const out: NavGroup[] = []
  for (const group of groups) {
    const items: NavItem[] = []
    for (const item of group.items) {
      if (matches(item.label)) {
        items.push(item)
        continue
      }
      const children = (item.children ?? []).filter(child => matches(child.label))
      if (children.length) items.push({ ...item, children })
    }
    if (items.length) out.push({ key: group.key, ...(group.label ? { label: group.label } : {}), items })
  }
  return out
}
