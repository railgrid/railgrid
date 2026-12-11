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

import type { AddonRow } from '@/lib/extensionsApi'
import type { ActionMenuItem } from '@/portalkit/ActionMenu.vue'

export interface AddonCategoryMeta {
  id: string
  name: string
  description: string
  order: number
}

export const ADDON_CATEGORIES: readonly AddonCategoryMeta[] = [
  {
    id: 'ai',
    name: 'AI & Agents',
    description: 'Build with autonomous agents, shared AI models, and semantic analytics.',
    order: 10,
  },
  {
    id: 'edges-infra',
    name: 'Edges & Infrastructure',
    description: 'Connect remote clusters and hosts over outbound tunnels and deploy curated stacks.',
    order: 20,
  },
  {
    id: 'developer',
    name: 'Developer & Engineering',
    description: 'Connect source repositories, pull requests, task pipelines, and issue boards.',
    order: 30,
  },
  {
    id: 'data-workspace',
    name: 'Data & Workspace',
    description: 'Query governed data warehouses and collaborate on workspace files, docs, sheets, and decks.',
    order: 40,
  },
  {
    id: 'other',
    name: 'More Add-ons',
    description: 'Additional and organization-published add-ons available to this workspace.',
    order: 90,
  },
] as const

const CATEGORY_BY_ID = new Map<string, AddonCategoryMeta>(ADDON_CATEGORIES.map((c) => [c.id, c]))

const ADDON_CATEGORY_MAP: Record<string, string> = {
  agents: 'ai',
  ai: 'ai',
  'app-studio': 'ai',
  'semantic-ai': 'ai',
  edges: 'edges-infra',
  infrastructure: 'edges-infra',
  code: 'developer',
  factory: 'developer',
  planner: 'developer',
  kuery: 'developer',
  'data-warehouse': 'data-workspace',
  worksuite: 'data-workspace',
  files: 'data-workspace',
  documents: 'data-workspace',
  sheets: 'data-workspace',
  slides: 'data-workspace',
  dashboards: 'data-workspace',
}

export function categoryForAddon(addon: AddonRow): AddonCategoryMeta {
  const id = ADDON_CATEGORY_MAP[addon.name] ?? 'other'
  return CATEGORY_BY_ID.get(id) ?? ADDON_CATEGORIES[ADDON_CATEGORIES.length - 1]!
}

export interface AddonCategoryShelf {
  id: string
  name: string
  description: string
  items: AddonRow[]
}

export function groupAddonsByCategory(addons: readonly AddonRow[]): AddonCategoryShelf[] {
  const groups = new Map<string, AddonCategoryShelf>()
  for (const addon of addons) {
    const meta = categoryForAddon(addon)
    let shelf = groups.get(meta.id)
    if (!shelf) {
      shelf = {
        id: meta.id,
        name: meta.name,
        description: meta.description,
        items: [],
      }
      groups.set(meta.id, shelf)
    }
    shelf.items.push(addon)
  }
  const ordered = [...groups.values()].sort((a, b) => {
    const oa = CATEGORY_BY_ID.get(a.id)?.order ?? 99
    const ob = CATEGORY_BY_ID.get(b.id)?.order ?? 99
    return oa - ob || a.name.localeCompare(b.name)
  })
  for (const shelf of ordered) {
    shelf.items.sort((a, b) => a.displayName.localeCompare(b.displayName))
  }
  return ordered
}

export const FEATURED_ADDON_ORDER = [
  'agents',
  'edges',
  'code',
  'ai',
  'worksuite',
  'semantic-ai',
  'infrastructure',
  'factory',
  'planner',
  'data-warehouse',
] as const

export function selectFeaturedAddons(addons: readonly AddonRow[], limit = 6): AddonRow[] {
  if (!addons.length || limit <= 0) return []
  const byName = new Map(addons.map((addon) => [addon.name, addon]))
  const selected: AddonRow[] = []
  const seen = new Set<string>()

  for (const name of FEATURED_ADDON_ORDER) {
    const match = byName.get(name)
    if (match) {
      selected.push(match)
      seen.add(match.name)
      if (selected.length >= limit) return selected
    }
  }

  const remaining = addons
    .filter((addon) => !seen.has(addon.name))
    .slice()
    .sort((a, b) => {
      const aScore = (a.bound ? 2 : 0) + (a.hasUI ? 1 : 0)
      const bScore = (b.bound ? 2 : 0) + (b.hasUI ? 1 : 0)
      return bScore - aScore || a.displayName.localeCompare(b.displayName)
    })

  for (const addon of remaining) {
    selected.push(addon)
    if (selected.length >= limit) break
  }

  return selected
}

const KNOWN_ADDON_EXAMPLES: Record<string, string[]> = {
  agents: [
    'Schedule a recurring triage agent to summarize failing cluster workloads',
    'Start an interactive or unattended thread with workspace MCP tools and memory',
    'Inspect step-level tool traces and manage project-scoped agents',
  ],
  ai: [
    'Configure shared LLM provider connections and credentials for the workspace',
    'Discover available chat and reasoning models across configured providers',
    'Supply central model access to Agents and assistant workflows',
  ],
  edges: [
    'Connect remote Kubernetes clusters, Linux servers, and macOS hosts over outbound tunnels',
    'Expose cluster-internal or LAN services through the workspace MCP endpoint',
    'Proxy kubectl requests and open web SSH sessions without inbound firewall ports',
  ],
  infrastructure: [
    'Provision curated application and database stacks onto connected Kubernetes Edges',
    'Track rollout readiness conditions and endpoint bindings across environments',
    'Expose provisioned services safely to workspace agents and apps',
  ],
  code: [
    'Connect GitHub repositories and browse branches, pull requests, and reviews',
    'Open or update pull requests from verified workspace snapshots',
    'Mint short-lived clone tokens for runners without storing personal access tokens',
  ],
  factory: [
    'Queue durable engineering tasks across your workspace coding agents',
    'Track automated branch progress, test verification, and handoffs',
    'Coordinate multi-step engineering runs against connected repositories',
  ],
  planner: [
    'Unify mirrored issue trackers and board-bound tickets in one workspace board',
    'Assign and track engineering tasks linked to repository pull requests',
    'Expose structured ticket actions to workspace agents via MCP',
  ],
  'semantic-ai': [
    'Discover governed metrics, dimensions, and join paths across semantic models',
    'Generate bounded, read-only SQL queries from natural-language questions',
    'Provide grounded analytical context to workspace agents and dashboards',
  ],
  'data-warehouse': [
    'Connect warehouse tables and inspect schemas safely from this workspace',
    'Run governed analytical queries without exposing raw database credentials',
    'Power downstream semantic models, dashboards, and agent queries',
  ],
  worksuite: [
    'Collaborate on managed files, Markdown documents, spreadsheets, and slide decks',
    'Attach workspace artifacts and datasets directly to agent threads',
    'Keep living runbooks, tables, and presentations organized in one workspace',
  ],
  files: [
    'Browse managed workspace files and granted external storage buckets',
    'Attach workspace artifacts and datasets directly to agent runs or decks',
    'Share bounded download links with collaborators in the same workspace',
  ],
  documents: [
    'Author collaborative Markdown runbooks and RFCs with revision history',
    'Review agent-proposed document edits before committing changes',
    'Embed pinned interactive app blocks inside living documentation',
  ],
  sheets: [
    'Track structured tables and capacity plans with formulas and typed columns',
    'Create personal filter views without changing teammates’ active layout',
    'Append validated rows from agent runs or exports into named ranges',
  ],
  slides: [
    'Create and edit structured slide decks inside your Railgrid workspace',
    'Collaborate on slide layouts and speaker notes before presenting live',
    'Keep postmortems and review decks linked to workspace context',
  ],
  dashboards: [
    'Compose declarative, version-controlled dashboards over authorized tables',
    'Review and promote dashboard definitions cleanly across workspaces',
    'Capture point-in-time metric snapshots for team reviews',
  ],
}

export type AddonTint = 'violet' | 'indigo' | 'sky' | 'emerald' | 'amber' | 'rose'

const ADDON_TINT_MAP: Record<string, AddonTint> = {
  agents: 'violet',
  ai: 'indigo',
  'app-studio': 'indigo',
  'semantic-ai': 'rose',
  edges: 'sky',
  infrastructure: 'indigo',
  code: 'emerald',
  factory: 'amber',
  planner: 'sky',
  kuery: 'violet',
  'data-warehouse': 'amber',
  worksuite: 'sky',
  files: 'sky',
  documents: 'indigo',
  sheets: 'emerald',
  slides: 'amber',
  dashboards: 'rose',
}

const CATEGORY_TINT_MAP: Record<string, AddonTint> = {
  ai: 'violet',
  'edges-infra': 'sky',
  developer: 'emerald',
  'data-workspace': 'amber',
  other: 'violet',
}

/** Return the theme-safe accent tint name for an add-on icon. */
export function addonTint(addon: Pick<AddonRow, 'name'>): AddonTint {
  const direct = ADDON_TINT_MAP[addon.name]
  if (direct) return direct
  const cat = ADDON_CATEGORY_MAP[addon.name] ?? 'other'
  return CATEGORY_TINT_MAP[cat] ?? 'violet'
}

/** Synthesize a concise workspace-capability overview without repeating addon.description. */
export function addonOverviewSummary(addon: AddonRow, toolCount: number): string {
  const parts: string[] = []

  if (addon.pages.length > 0) {
    const pageNames = addon.pages.slice(0, 3).map((p) => p.displayName).join(', ')
    const extra = addon.pages.length > 3 ? ` (+${addon.pages.length - 3} more)` : ''
    parts.push(`Adds ${addon.pages.length} workspace ${addon.pages.length === 1 ? 'page' : 'pages'} (${pageNames}${extra})`)
  } else if (addon.hasUI) {
    parts.push('Contributes a dedicated workspace UI surface')
  }

  if (addon.exportName) {
    parts.push(`binds the ${addon.exportName} API export`)
  }

  if (addon.bound) {
    if (toolCount > 0) {
      parts.push(`exposes ${toolCount} live MCP ${toolCount === 1 ? 'tool' : 'tools'} on the workspace endpoint`)
    }
  } else {
    parts.push('makes any provided MCP tools discoverable on the workspace endpoint once enabled')
  }

  let summary = `${addon.displayName} extends this Railgrid workspace when enabled.`
  if (parts.length > 0) {
    const normalized = [`${parts[0]!.charAt(0).toLowerCase()}${parts[0]!.slice(1)}`, ...parts.slice(1)]
    const joined =
      normalized.length === 1
        ? normalized[0]!
        : normalized.length === 2
          ? `${normalized[0]} and ${normalized[1]}`
          : `${normalized.slice(0, -1).join(', ')}, and ${normalized[normalized.length - 1]}`
    summary = `Enabling ${addon.displayName} ${joined}.`
  }

  if (addon.requires.length > 0) {
    summary += ` Requires ${addon.requires.join(', ')} to be enabled first.`
  }

  return summary
}

export function addonExamples(addon: AddonRow): string[] {
  const curated = KNOWN_ADDON_EXAMPLES[addon.name]
  if (curated) return curated

  const examples: string[] = []
  for (const page of addon.pages) {
    if (examples.length >= 3) break
    examples.push(`Open ${page.displayName} directly from the ${addon.displayName} workspace navigation`)
  }
  for (const route of addon.resourceRoutes) {
    if (examples.length >= 3) break
    examples.push(`Inspect ${route.resource} objects directly from deep links and agent citations`)
  }
  if (examples.length < 3 && addon.description) {
    examples.push(addon.description)
  }
  if (examples.length === 0) {
    examples.push(`Enable ${addon.displayName} to bind its APIs and tools in this workspace`)
  }
  return examples.slice(0, 3)
}

/** Build shared overflow menu items for a bound add-on row in Catalog or Enabled views. */
export function buildAddonMenuItems(
  addon: AddonRow,
  opts: { canBind: boolean; busy: string; unbindBlockedReason?: string },
): ActionMenuItem[] {
  const items: ActionMenuItem[] = []
  if (addon.hasUI) {
    items.push({ id: 'open', label: `Open ${addon.displayName}` })
  }
  items.push({ id: 'details', label: 'Details' })
  if (addon.docsURL) {
    items.push({ id: 'docs', label: 'Documentation' })
  }
  if (opts.canBind) {
    items.push({
      id: 'disable',
      label: opts.busy === addon.name ? 'Disabling…' : 'Disable',
      tone: 'danger',
      separatorBefore: true,
      disabled: !!opts.busy || !!opts.unbindBlockedReason,
      busy: opts.busy === addon.name,
      description: opts.unbindBlockedReason,
    })
  }
  return items
}
