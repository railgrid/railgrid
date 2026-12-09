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
  iconName?: 'studio'
  exact?: boolean
  /** An add-on's logo, an inline image, shown in place of an icon. */
  logo?: string
  /** The entry's sections, listed below it where the navigation has room. */
  children?: NavItem[]
}

/** Entries that belong together; a divider separates one group from the next. */
export interface NavGroup {
  key: string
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
 * exact matching for any other parent target.
 */
export function isActiveRoute(routePath: string, targetPath: string, exact = false): boolean {
  if (targetPath === '/' || exact) return routePath === targetPath
  return routePath === targetPath || routePath.startsWith(targetPath + '/')
}

/**
 * The add-ons' part of the navigation, in two groups: first the add-ons a
 * person works in (nothing else in the workspace is built on them), then the
 * ones those are built on (another bound add-on requires them: its models,
 * its repositories, its edges). Each group is in the order given.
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
  const appItems: NavItem[] = []
  let studioAdded = false
  for (const addon of addons) {
    if (required.has(addon.name)) continue
    if (addon.name === 'apps' || addon.name === 'agents') {
      if (!studioAdded) {
        const agentsAddon = addons.find(a => a.name === 'agents')
        const children: NavItem[] = []
        if (agentsAddon) {
          children.push({ label: 'Agents', to: scope('/studio/agents') })
          children.push({ label: 'Projects', to: scope('/studio/projects') })
          for (const page of agentsAddon.pages ?? []) {
            if (page.path === 'projects' || page.path === 'agents') continue
            children.push({ label: page.displayName, to: scope(`/studio/${page.path}`) })
          }
        } else {
          children.push({ label: 'Projects', to: scope('/studio/projects') })
        }
        appItems.push({ label: 'Studio', to: scope('/studio'), iconName: 'studio', children })
        studioAdded = true
      }
      continue
    }
    appItems.push(item(addon))
  }
  const groups: NavGroup[] = [
    { key: 'apps', items: appItems },
    { key: 'platform', items: addons.filter(addon => required.has(addon.name)).map(item) },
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
    if (items.length) out.push({ key: group.key, items })
  }
  return out
}
