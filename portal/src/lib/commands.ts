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

import type { HostCommandSummary } from '../providers/providerContext'
import type { ProviderCommandDTO, ProviderDTO } from '../stores/providers'

export interface Command {
  id: string
  title: string
  description?: string
  keywords: string[]
  group: 'action' | 'goto'
  source: string
  run: () => void | Promise<void>
  disabledReason?: string
}

export interface CommandNavTarget {
  label: string
  to: string
  source?: string
  keywords?: string[]
  children?: Array<{ label: string; to: string }>
}

export interface BuildCommandCatalogOptions {
  providers: readonly ProviderDTO[]
  enabledNames: ReadonlySet<string>
  isWorkspaceAdmin: boolean
  scopePrefix: string
  navigate: (target: string) => void | Promise<void>
  navTargets: readonly CommandNavTarget[]
  forEachItems?: ReadonlyMap<string, readonly string[]>
}

const MAX_RECENT_COMMANDS = 5
const FOR_EACH_MAX_ITEMS = 50
const FOR_EACH_TTL_MS = 60_000

export function resolveProviderCommandPath(
  scopePrefix: string,
  providerName: string,
  subPath?: string,
  hash?: string,
): string {
  const prefix = scopePrefix.replace(/\/+$/, '')
  const base = `${prefix}/providers/${encodeURIComponent(providerName)}`
  const trimmedSubPath = (subPath ?? '').replace(/^\/+|\/+$/g, '')
  const path = trimmedSubPath ? `${base}/${trimmedSubPath}` : base
  const trimmedHash = (hash ?? '').trim()
  if (!trimmedHash) return path
  const normalizedHash = trimmedHash.startsWith('/') ? trimmedHash : `/${trimmedHash}`
  return `${path}#${normalizedHash}`
}

function interpolateForEach(template: string | undefined, name: string, encode: boolean): string | undefined {
  if (!template) return template
  const value = encode ? encodeURIComponent(name) : name
  return template.replace(/\{name\}/g, value)
}

export function forEachCacheKey(providerName: string, resourceName: string): string {
  return `${providerName}:${resourceName}`
}

function buildProviderCommand(
  provider: ProviderDTO,
  cmd: ProviderCommandDTO,
  enabled: boolean,
  options: BuildCommandCatalogOptions,
  instanceName?: string,
): Command {
  const title = instanceName ? (interpolateForEach(cmd.title, instanceName, false) ?? cmd.title) : cmd.title
  const subPath = instanceName ? interpolateForEach(cmd.subPath, instanceName, true) : cmd.subPath
  const hash = instanceName ? interpolateForEach(cmd.hash, instanceName, true) : cmd.hash
  const id = instanceName
    ? `provider:${provider.name}:${cmd.name}:${instanceName}`
    : `provider:${provider.name}:${cmd.name}`
  const target = resolveProviderCommandPath(options.scopePrefix, provider.name, subPath, hash)
  return {
    id,
    title,
    description: cmd.description,
    keywords: [...(cmd.keywords ?? [])],
    group: 'action',
    source: provider.displayName || provider.name,
    run: () => options.navigate(target),
    ...(enabled ? {} : { disabledReason: `Enable ${provider.displayName || provider.name} in Add-ons` }),
  }
}

export function buildCommandCatalog(options: BuildCommandCatalogOptions): Command[] {
  const actions: Command[] = []
  const goto: Command[] = []

  for (const provider of options.providers) {
    if (!provider.ready) continue
    const commands = provider.serving?.ui?.commands ?? []
    if (!commands.length) continue
    const enabled = options.enabledNames.has(provider.name)
    for (const cmd of commands) {
      if (cmd.adminOnly && !options.isWorkspaceAdmin) continue
      if (cmd.forEach) {
        if (!enabled) continue
        const items = options.forEachItems?.get(forEachCacheKey(provider.name, cmd.forEach)) ?? []
        for (const name of items.slice(0, FOR_EACH_MAX_ITEMS)) {
          actions.push(buildProviderCommand(provider, cmd, true, options, name))
        }
        continue
      }
      actions.push(buildProviderCommand(provider, cmd, enabled, options))
    }
  }

  const prefix = options.scopePrefix.replace(/\/+$/, '')
  actions.push(
    {
      id: 'host:new-workspace',
      title: 'New workspace',
      description: 'Create a workspace in this organization',
      keywords: ['workspace', 'create'],
      group: 'action',
      source: 'Railgrid',
      run: () => options.navigate(`${prefix}/settings/workspaces`),
    },
    {
      id: 'host:browse-addons',
      title: 'Browse add-ons',
      description: 'Enable or manage workspace providers',
      keywords: ['addons', 'providers', 'enable'],
      group: 'action',
      source: 'Railgrid',
      run: () => options.navigate(`${prefix}/providers`),
    },
  )

  const seenPaths = new Set<string>()
  for (const item of options.navTargets) {
    if (!seenPaths.has(item.to)) {
      seenPaths.add(item.to)
      goto.push({
        id: `goto:${item.to}`,
        title: `Go to ${item.label}`,
        keywords: [...(item.keywords ?? []), item.label.toLowerCase()],
        group: 'goto',
        source: item.source || 'Railgrid',
        run: () => options.navigate(item.to),
      })
    }
    for (const child of item.children ?? []) {
      if (seenPaths.has(child.to)) continue
      seenPaths.add(child.to)
      goto.push({
        id: `goto:${child.to}`,
        title: `Go to ${item.label} / ${child.label}`,
        keywords: [item.label.toLowerCase(), child.label.toLowerCase()],
        group: 'goto',
        source: item.source || item.label,
        run: () => options.navigate(child.to),
      })
    }
  }

  return [...actions, ...goto]
}

export function toHostCommandSummaries(commands: readonly Command[]): HostCommandSummary[] {
  return commands
    .filter((cmd) => cmd.group === 'action' && !cmd.disabledReason)
    .map((cmd) => ({
      id: cmd.id,
      title: cmd.title,
      ...(cmd.description ? { description: cmd.description } : {}),
      source: cmd.source,
      ...(cmd.keywords.length ? { keywords: [...cmd.keywords] } : {}),
    }))
}

function scoreCommand(command: Command, normalizedQuery: string): number {
  const title = command.title.toLowerCase()
  if (title.startsWith(normalizedQuery)) return 4
  const words = title.split(/[\s/\-_]+/).filter(Boolean)
  if (words.some((word) => word.startsWith(normalizedQuery))) return 3
  if (title.includes(normalizedQuery)) return 2
  const inKeywords = command.keywords.some((kw) => kw.toLowerCase().includes(normalizedQuery))
  const inDescription = (command.description ?? '').toLowerCase().includes(normalizedQuery)
  const inSource = command.source.toLowerCase().includes(normalizedQuery)
  if (inKeywords || inDescription || inSource) return 1
  return 0
}

export interface MatchedCommands {
  recent: Command[]
  actions: Command[]
  goto: Command[]
}

export function matchCommands(
  rawQuery: string,
  commands: readonly Command[],
  recentIds: readonly string[] = [],
): MatchedCommands {
  const query = rawQuery.trim().toLowerCase()
  if (!query) {
    const byId = new Map(commands.map((c) => [c.id, c]))
    const recent: Command[] = []
    const recentSet = new Set<string>()
    for (const id of recentIds) {
      const cmd = byId.get(id)
      if (!cmd || recentSet.has(cmd.id)) continue
      recent.push(cmd)
      recentSet.add(cmd.id)
      if (recent.length >= MAX_RECENT_COMMANDS) break
    }
    return {
      recent,
      actions: commands.filter((c) => c.group === 'action' && !recentSet.has(c.id)),
      goto: commands.filter((c) => c.group === 'goto' && !recentSet.has(c.id)),
    }
  }

  const scored = commands
    .map((cmd) => ({ cmd, score: scoreCommand(cmd, query) }))
    .filter((entry) => entry.score > 0)
    .sort((a, b) => {
      if (a.cmd.group !== b.cmd.group) return a.cmd.group === 'action' ? -1 : 1
      if (a.score !== b.score) return b.score - a.score
      return a.cmd.title.localeCompare(b.cmd.title)
    })

  return {
    recent: [],
    actions: scored.filter((e) => e.cmd.group === 'action').map((e) => e.cmd),
    goto: scored.filter((e) => e.cmd.group === 'goto').map((e) => e.cmd),
  }
}

function recentStorageKey(viewerKey: string, workspaceKey: string): string {
  return `railgrid.commandBar.recent:${viewerKey || 'anon'}:${workspaceKey || 'default'}`
}

export function readRecentCommandIds(
  viewerKey: string,
  workspaceKey: string,
  storage: Pick<Storage, 'getItem'> | null | undefined = typeof localStorage !== 'undefined' ? localStorage : null,
): string[] {
  if (!storage) return []
  try {
    const raw = storage.getItem(recentStorageKey(viewerKey, workspaceKey))
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    return parsed.filter((id): id is string => typeof id === 'string' && id.length > 0).slice(0, MAX_RECENT_COMMANDS)
  } catch {
    return []
  }
}

export function recordRecentCommandId(
  viewerKey: string,
  workspaceKey: string,
  id: string,
  storage: Pick<Storage, 'getItem' | 'setItem'> | null | undefined = typeof localStorage !== 'undefined' ? localStorage : null,
): string[] {
  const next = [id, ...readRecentCommandIds(viewerKey, workspaceKey, storage).filter((item) => item !== id)].slice(0, MAX_RECENT_COMMANDS)
  if (storage) {
    try {
      storage.setItem(recentStorageKey(viewerKey, workspaceKey), JSON.stringify(next))
    } catch {
      // Ignore storage quota / private mode failures.
    }
  }
  return next
}

interface ForEachCacheEntry {
  names: string[]
  fetchedAt: number
}

export class ForEachResourceCache {
  private readonly cache = new Map<string, ForEachCacheEntry>()
  private readonly inflight = new Map<string, Promise<string[]>>()

  snapshot(): Map<string, readonly string[]> {
    const out = new Map<string, readonly string[]>()
    for (const [key, entry] of this.cache) {
      out.set(key, entry.names)
    }
    return out
  }

  clear(): void {
    this.cache.clear()
    this.inflight.clear()
  }

  async ensure(
    provider: ProviderDTO,
    resourceName: string,
    workspaceCluster: string,
    authFetch: (url: string, init?: RequestInit) => Promise<Response>,
    now = Date.now(),
  ): Promise<string[]> {
    const key = forEachCacheKey(provider.name, resourceName)
    const existing = this.cache.get(key)
    if (existing && now - existing.fetchedAt < FOR_EACH_TTL_MS) {
      return existing.names
    }
    const pending = this.inflight.get(key)
    if (pending) return pending

    const resource = provider.export?.resources?.find((r) => r.name === resourceName)
    if (!resource || !workspaceCluster) return existing?.names ?? []

    const promise = (async () => {
      try {
        const url = `/clusters/${encodeURIComponent(workspaceCluster)}/apis/${resource.apiVersion}/${encodeURIComponent(resourceName)}?limit=${FOR_EACH_MAX_ITEMS}`
        const res = await authFetch(url)
        if (!res.ok) return existing?.names ?? []
        const data = await res.json() as { items?: Array<{ metadata?: { name?: unknown } }> }
        const names = (Array.isArray(data?.items) ? data.items : [])
          .map((item) => (typeof item?.metadata?.name === 'string' ? item.metadata.name.trim() : ''))
          .filter(Boolean)
          .slice(0, FOR_EACH_MAX_ITEMS)
        this.cache.set(key, { names, fetchedAt: Date.now() })
        return names
      } catch {
        return existing?.names ?? []
      } finally {
        this.inflight.delete(key)
      }
    })()

    this.inflight.set(key, promise)
    return promise
  }
}
