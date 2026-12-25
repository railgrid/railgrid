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
  /** Stable customization identifier for movable entries (e.g. `agents:projects`, `agents`, `code`). */
  id?: string
  label: string
  to: string
  /** Underlying add-on name when this entry represents a bound add-on. */
  addonName?: string
  icon?: unknown
  iconName?: 'threads' | 'projects' | 'agents'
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

/** Persisted workspace sidebar section configuration. */
export interface WorkspaceNavSection {
  id: string
  label: string
  items: string[]
}

/** Persisted workspace sidebar layout stored on `Workspace.spec.navigation`. */
export interface WorkspaceNavigation {
  sections: WorkspaceNavSection[]
  overflow: string[]
}

/** Resolved navigation ready for rendering in vertical, horizontal, and floating docks. */
export interface ResolvedNavigation {
  topItems: NavItem[]
  sections: NavGroup[]
  overflowItems: NavItem[]
}

/** Destination descriptor for moving a movable navigation item. */
export type NavDropTarget =
  | { kind: 'section'; sectionId: string; index?: number }
  | { kind: 'overflow'; index?: number }

export const WORK_SECTION_ID = 'work'
export const WORKSPACE_SECTION_ID = 'workspace'
export const THREADS_ITEM_ID = 'agents:threads'
export const PROJECTS_ITEM_ID = 'agents:projects'
export const AGENTS_ITEM_ID = 'agents'
export const MAX_NAV_SECTIONS = 24
export const MAX_NAV_SECTION_LABEL_LEN = 40
const MAX_NAV_SECTION_ID_LEN = 64

/** What the navigation needs of an add-on the workspace has bound with pages. */
export interface NavAddon {
  name: string
  displayName: string
  logo?: string
  section?: 'work' | 'workspace' | ''
  requires?: readonly string[]
  pages?: readonly { displayName: string; path: string }[]
}

// Organization-authored add-ons (created from Railgrid projects) have hub-assigned
// `addon-<id>` names (mirrors addonScript.ts ORGANIZATION_ADDON).
const ORGANIZATION_ADDON = /^addon-[a-z0-9](?:[a-z0-9-]{0,55}[a-z0-9])?$/

function isWorkSectionAddon(addon: NavAddon): boolean {
  if (addon.section === 'work') return true
  if (addon.section === 'workspace') return false
  return ORGANIZATION_ADDON.test(addon.name)
}

function buildAddonNavItem(addon: NavAddon, scope: (path: string) => string): NavItem {
  const base = `/addons/${addon.name}`
  const children = (addon.pages ?? []).map(page => ({ label: page.displayName, to: scope(`${base}/${page.path}`) }))
  return {
    id: addon.name,
    label: addon.displayName,
    to: scope(base),
    addonName: addon.name,
    ...(addon.logo ? { logo: addon.logo } : {}),
    ...(children.length ? { children } : {}),
  }
}

function buildAgentsItem(agentsAddon: NavAddon, scope: (path: string) => string): NavItem {
  const agentChildren = (agentsAddon.pages ?? [])
    .filter(page => page.path !== 'projects' && page.path !== 'threads')
    .map(page => ({ label: page.displayName, to: scope(`/addons/agents/${page.path}`) }))
  return {
    id: AGENTS_ITEM_ID,
    label: 'Agents',
    to: scope('/addons/agents'),
    addonName: 'agents',
    ...(agentsAddon.logo ? { logo: agentsAddon.logo } : { iconName: 'agents' }),
    excludePrefixes: [scope('/addons/agents/threads'), scope('/addons/agents/projects')],
    badgeKey: 'agents',
    ...(agentChildren.length ? { children: agentChildren } : {}),
  }
}

function buildMovableItemMap(addons: readonly NavAddon[], scope: (path: string) => string): Map<string, NavItem> {
  const items = new Map<string, NavItem>()
  const agentsAddon = addons.find(a => a.name === 'agents')
  if (agentsAddon) {
    items.set(PROJECTS_ITEM_ID, {
      id: PROJECTS_ITEM_ID,
      label: 'Projects',
      to: scope('/addons/agents/projects'),
      iconName: 'projects',
    })
    items.set(AGENTS_ITEM_ID, buildAgentsItem(agentsAddon, scope))
  }
  for (const addon of addons) {
    if (addon.name === 'agents') continue
    items.set(addon.name, buildAddonNavItem(addon, scope))
  }
  return items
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
 * Build the out-of-box default workspace navigation layout for the given bound
 * add-ons: Work holds Projects + work/org add-ons, Workspace holds Agents, and
 * all remaining add-ons start in More (overflow).
 */
export function defaultWorkspaceNavigation(addons: readonly NavAddon[]): WorkspaceNavigation {
  const agentsAddon = addons.find(a => a.name === 'agents')
  const workItems: string[] = []
  const workspaceItems: string[] = []
  const overflowItems: string[] = []

  if (agentsAddon) {
    workItems.push(PROJECTS_ITEM_ID)
    workspaceItems.push(AGENTS_ITEM_ID)
  }

  for (const addon of addons) {
    if (addon.name === 'agents') continue
    if (isWorkSectionAddon(addon)) workItems.push(addon.name)
    else overflowItems.push(addon.name)
  }

  return {
    sections: [
      { id: WORK_SECTION_ID, label: 'Work', items: workItems },
      { id: WORKSPACE_SECTION_ID, label: 'Workspace', items: workspaceItems },
    ],
    overflow: overflowItems,
  }
}

/**
 * Merge a workspace's stored navigation with its currently bound add-ons for
 * editing and resolution. Empty configured sections are preserved, unknown or
 * unbound IDs are omitted, duplicate IDs are deduplicated, and newly bound
 * add-ons not yet mentioned fall back to their default bucket.
 */
export function buildEditableNavigation(
  addons: readonly NavAddon[],
  navigation?: WorkspaceNavigation | null,
): WorkspaceNavigation {
  const defaults = defaultWorkspaceNavigation(addons)
  if (!navigation) return defaults

  const defaultBucket = new Map<string, 'work' | 'workspace' | 'overflow'>()
  const orderedDefaultIds: string[] = []
  for (const id of defaults.sections[0]?.items ?? []) {
    defaultBucket.set(id, 'work')
    orderedDefaultIds.push(id)
  }
  for (const id of defaults.sections[1]?.items ?? []) {
    defaultBucket.set(id, 'workspace')
    orderedDefaultIds.push(id)
  }
  for (const id of defaults.overflow) {
    defaultBucket.set(id, 'overflow')
    orderedDefaultIds.push(id)
  }

  const seen = new Set<string>()
  const keepItem = (id: string): boolean => {
    if (!defaultBucket.has(id) || seen.has(id)) return false
    seen.add(id)
    return true
  }

  const sections: WorkspaceNavSection[] = (navigation.sections ?? []).map(sec => ({
    id: sec.id,
    label: sec.label,
    items: (sec.items ?? []).filter(keepItem),
  }))
  const overflow = (navigation.overflow ?? []).filter(keepItem)

  const findSection = (id: string): WorkspaceNavSection | undefined =>
    sections.find(sec => sec.id === id)

  for (const id of orderedDefaultIds) {
    if (seen.has(id)) continue
    seen.add(id)
    const bucket = defaultBucket.get(id)
    if (bucket === 'work') {
      const target = findSection(WORK_SECTION_ID) ?? sections[0]
      if (target) target.items.push(id)
      else overflow.push(id)
    } else if (bucket === 'workspace') {
      const target = findSection(WORKSPACE_SECTION_ID) ?? sections[sections.length - 1]
      if (target) target.items.push(id)
      else overflow.push(id)
    } else {
      overflow.push(id)
    }
  }

  return { sections, overflow }
}

/**
 * Resolve a workspace's effective navigation into anchored top items, ordered
 * sections, and overflow items.
 */
export function resolveWorkspaceNavigation(
  addons: readonly NavAddon[],
  scope: (path: string) => string,
  navigation?: WorkspaceNavigation | null,
  options?: { includeEmptySections?: boolean },
): ResolvedNavigation {
  const agentsAddon = addons.find(a => a.name === 'agents')
  const topItems: NavItem[] = agentsAddon
    ? [{
        id: THREADS_ITEM_ID,
        label: 'Threads',
        to: scope('/addons/agents/threads'),
        iconName: 'threads',
      }]
    : []

  const editable = buildEditableNavigation(addons, navigation)
  const itemMap = buildMovableItemMap(addons, scope)
  const resolveItems = (ids: readonly string[]): NavItem[] =>
    ids.map(id => itemMap.get(id)).filter((item): item is NavItem => !!item)

  const sections = editable.sections
    .map<NavGroup>(section => ({
      key: section.id,
      label: section.label.toUpperCase(),
      items: resolveItems(section.items),
    }))
    .filter(group => options?.includeEmptySections || group.items.length > 0)

  return {
    topItems,
    sections,
    overflowItems: resolveItems(editable.overflow),
  }
}

/** Generate a unique URL-safe section ID matching `^[a-z0-9][a-z0-9-]*$`. */
export function createSectionId(label: string, existingIds: ReadonlySet<string>): string {
  const slug = label
    .toLowerCase()
    .trim()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
  const base = (slug || 'section').slice(0, MAX_NAV_SECTION_ID_LEN).replace(/-+$/g, '') || 'section'
  if (!existingIds.has(base)) return base
  let suffixNum = 2
  while (true) {
    const suffix = `-${suffixNum}`
    const trimmedBase = base.slice(0, MAX_NAV_SECTION_ID_LEN - suffix.length).replace(/-+$/g, '') || 'section'
    const candidate = `${trimmedBase}${suffix}`
    if (!existingIds.has(candidate)) return candidate
    suffixNum++
  }
}

function cloneNav(nav: WorkspaceNavigation): WorkspaceNavigation {
  return {
    sections: nav.sections.map(sec => ({ id: sec.id, label: sec.label, items: [...sec.items] })),
    overflow: [...nav.overflow],
  }
}

/** Append a new empty section with a unique ID. */
export function addNavSection(
  nav: WorkspaceNavigation,
  label: string,
): { nav: WorkspaceNavigation; section: WorkspaceNavSection } {
  const next = cloneNav(nav)
  const trimmed = label.trim().slice(0, MAX_NAV_SECTION_LABEL_LEN)
  const existingIds = new Set(next.sections.map(s => s.id))
  const section: WorkspaceNavSection = {
    id: createSectionId(trimmed || 'New section', existingIds),
    label: trimmed || 'New section',
    items: [],
  }
  next.sections.push(section)
  return { nav: next, section }
}

/** Rename a section without trimming live input mid-edit. */
export function renameNavSection(
  nav: WorkspaceNavigation,
  sectionId: string,
  label: string,
): WorkspaceNavigation {
  const nextLabel = label.slice(0, MAX_NAV_SECTION_LABEL_LEN)
  let changed = false
  const sections = nav.sections.map(sec => {
    if (sec.id !== sectionId) return { id: sec.id, label: sec.label, items: [...sec.items] }
    if (sec.label === nextLabel) return { id: sec.id, label: sec.label, items: [...sec.items] }
    changed = true
    return { id: sec.id, label: nextLabel, items: [...sec.items] }
  })
  return changed ? { sections, overflow: [...nav.overflow] } : nav
}

/** Delete a section and append its items to the overflow menu so nothing is lost. */
export function deleteNavSection(
  nav: WorkspaceNavigation,
  sectionId: string,
): WorkspaceNavigation {
  const idx = nav.sections.findIndex(sec => sec.id === sectionId)
  if (idx < 0) return nav
  const next = cloneNav(nav)
  const [removed] = next.sections.splice(idx, 1)
  const inOverflow = new Set(next.overflow)
  for (const itemId of removed.items) {
    if (!inOverflow.has(itemId)) {
      inOverflow.add(itemId)
      next.overflow.push(itemId)
    }
  }
  return next
}

/** Reorder a section to `toIndex` (clamped to valid bounds). */
export function reorderNavSection(
  nav: WorkspaceNavigation,
  sectionId: string,
  toIndex: number,
): WorkspaceNavigation {
  const fromIndex = nav.sections.findIndex(sec => sec.id === sectionId)
  if (fromIndex < 0 || nav.sections.length < 2) return nav
  const clamped = Math.max(0, Math.min(nav.sections.length - 1, toIndex))
  if (clamped === fromIndex) return nav
  const next = cloneNav(nav)
  const [moved] = next.sections.splice(fromIndex, 1)
  next.sections.splice(clamped, 0, moved)
  return next
}

/**
 * Move `itemId` to a target section or overflow list. `target.index` is the
 * insertion index after removing `itemId` from its current container.
 */
export function moveNavItem(
  nav: WorkspaceNavigation,
  itemId: string,
  target: NavDropTarget,
): WorkspaceNavigation {
  if (target.kind === 'section' && !nav.sections.some(sec => sec.id === target.sectionId)) {
    return nav
  }
  const next = cloneNav(nav)
  for (const sec of next.sections) {
    sec.items = sec.items.filter(id => id !== itemId)
  }
  next.overflow = next.overflow.filter(id => id !== itemId)

  const list = target.kind === 'overflow'
    ? next.overflow
    : next.sections.find(sec => sec.id === target.sectionId)!.items
  const rawIndex = target.index ?? list.length
  const insertIndex = Math.max(0, Math.min(list.length, rawIndex))
  list.splice(insertIndex, 0, itemId)
  return next
}

/** Move `itemId` one position up or down across sections and overflow. */
export function stepNavItem(
  nav: WorkspaceNavigation,
  itemId: string,
  direction: 'up' | 'down',
): WorkspaceNavigation {
  type Container = { target: NavDropTarget; items: string[] }
  const containers: Container[] = [
    ...nav.sections.map(sec => ({ target: { kind: 'section' as const, sectionId: sec.id }, items: sec.items })),
    { target: { kind: 'overflow' as const }, items: nav.overflow },
  ]
  const cIdx = containers.findIndex(c => c.items.includes(itemId))
  if (cIdx < 0) return nav
  const cur = containers[cIdx]
  const iIdx = cur.items.indexOf(itemId)

  if (direction === 'up') {
    if (iIdx > 0) return moveNavItem(nav, itemId, { ...cur.target, index: iIdx - 1 })
    if (cIdx > 0) {
      const prev = containers[cIdx - 1]
      return moveNavItem(nav, itemId, { ...prev.target, index: prev.items.length })
    }
    return nav
  }
  if (iIdx < cur.items.length - 1) return moveNavItem(nav, itemId, { ...cur.target, index: iIdx + 1 })
  if (cIdx < containers.length - 1) {
    const next = containers[cIdx + 1]
    return moveNavItem(nav, itemId, { ...next.target, index: 0 })
  }
  return nav
}

/** Structural equality check comparing trimmed section labels and item order. */
export function sameWorkspaceNavigation(
  a: WorkspaceNavigation | null | undefined,
  b: WorkspaceNavigation | null | undefined,
): boolean {
  if (!a && !b) return true
  if (!a || !b) return false
  if (a.sections.length !== b.sections.length) return false
  if (a.overflow.length !== b.overflow.length) return false
  for (let i = 0; i < a.sections.length; i++) {
    const sa = a.sections[i]
    const sb = b.sections[i]
    if (sa.id !== sb.id || sa.label.trim() !== sb.label.trim()) return false
    if (sa.items.length !== sb.items.length) return false
    for (let j = 0; j < sa.items.length; j++) {
      if (sa.items[j] !== sb.items[j]) return false
    }
  }
  for (let i = 0; i < a.overflow.length; i++) {
    if (a.overflow[i] !== b.overflow[i]) return false
  }
  return true
}

/**
 * The add-ons' part of the navigation:
 * - When `agents` is bound:
 *   1. `top` (unlabeled, right under Home): `Threads` (`/addons/agents/threads`)
 *   2. `work` (divider `WORK`): `Projects` (`/addons/agents/projects`), add-ons
 *      with `section: 'work'`, and project-authored organization add-ons
 *      (`addon-*`) unless they set `section: 'workspace'`.
 *   3. `workspace` (divider `WORKSPACE`): `Agents` (`/addons/agents`) plus all
 *      other add-ons unless they explicitly declare `section: 'work'`.
 * - Otherwise: `work` (`WORK`) and `workspace` (`WORKSPACE`).
 */
export function addonNavGroups(addons: readonly NavAddon[], scope: (path: string) => string): NavGroup[] {
  const agentsAddon = addons.find(a => a.name === 'agents')
  const topItems: NavItem[] = []
  const workItems: NavItem[] = []
  const workspaceItems: NavItem[] = []

  if (agentsAddon) {
    topItems.push({
      id: THREADS_ITEM_ID,
      label: 'Threads',
      to: scope('/addons/agents/threads'),
      iconName: 'threads',
    })
    workItems.push({
      id: PROJECTS_ITEM_ID,
      label: 'Projects',
      to: scope('/addons/agents/projects'),
      iconName: 'projects',
    })
  }

  for (const addon of addons) {
    if (addon.name === 'agents') continue
    if (isWorkSectionAddon(addon)) workItems.push(buildAddonNavItem(addon, scope))
  }

  if (agentsAddon) {
    workspaceItems.push(buildAgentsItem(agentsAddon, scope))
  }

  for (const addon of addons) {
    if (addon.name === 'agents') continue
    if (!isWorkSectionAddon(addon)) workspaceItems.push(buildAddonNavItem(addon, scope))
  }

  const groups: NavGroup[] = [
    { key: 'top', items: topItems },
    { key: 'work', label: 'WORK', items: workItems },
    { key: 'workspace', label: 'WORKSPACE', items: workspaceItems },
  ]
  return groups.filter(group => group.items.length > 0)
}

/**
 * Split WORKSPACE navigation items into directly pinned sidebar rows (always
 * keeping `Agents` pinned) and the hover/click overflow menu items. `manageable`
 * holds every workspace add-on other than `Agents` so the overflow popover can
 * toggle pins on all of them.
 */
export function partitionWorkspaceItems(
  items: readonly NavItem[],
  pinnedAddons: ReadonlySet<string>,
): { pinned: NavItem[]; overflow: NavItem[]; manageable: NavItem[] } {
  const pinned: NavItem[] = []
  const overflow: NavItem[] = []
  const manageable: NavItem[] = []
  for (const item of items) {
    if (item.addonName === 'agents' || item.iconName === 'agents') {
      pinned.push(item)
      continue
    }
    manageable.push(item)
    if (item.addonName && pinnedAddons.has(item.addonName)) pinned.push(item)
    else overflow.push(item)
  }
  return { pinned, overflow, manageable }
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
