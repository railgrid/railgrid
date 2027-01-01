// Choosing repositories to import out of what a connection reaches.

import { normalizeResourceName } from './api'
import type { AvailableRepository, Connection, Repository } from './types'

type HostedConnection = Pick<Connection, 'name' | 'owner' | 'provider' | 'baseURL'>

// connectionHost names the git host a connection talks to: owner/name means
// one repository only on one host, so acme/api on github.com and acme/api on
// a GitHub Enterprise Server are two.
export function connectionHost(connection: Pick<Connection, 'provider' | 'baseURL'>): string {
  return `${connection.provider}|${(connection.baseURL ?? '').trim().replace(/\/+$/, '')}`.toLowerCase()
}

// registeredRepositories maps owner/name, in lower case, to the Repository
// that stands for it already on the git host of the connection named
// selected. Repositories registered through a connection to another host, or
// one that is gone, are not that repository.
export function registeredRepositories(repositories: Repository[], connections: HostedConnection[], selected: string): Map<string, string> {
  const byName = new Map(connections.map(connection => [connection.name, connection]))
  const registered = new Map<string, string>()
  const chosen = byName.get(selected)
  if (!chosen) return registered
  const host = connectionHost(chosen)
  for (const repository of repositories) {
    const connection = byName.get(repository.connectionRef)
    if (!connection || connectionHost(connection) !== host) continue
    const owner = repository.owner || connection.owner
    if (owner && repository.repo) registered.set(`${owner}/${repository.repo}`.toLowerCase(), repository.name)
  }
  return registered
}

export function filterAvailable(available: AvailableRepository[], query: string): AvailableRepository[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean)
  return available.filter(item => {
    const text = `${item.fullName} ${item.description}`.toLowerCase()
    return words.every(word => text.includes(word))
  })
}

// importNames gives each repository a name in the workspace: its GitHub name,
// else owner-name, else that with a number, whichever is not taken.
export function importNames(picked: AvailableRepository[], taken: Iterable<string>): Map<string, string> {
  const used = new Set(taken)
  const names = new Map<string, string>()
  for (const item of picked) {
    const qualified = `${item.owner}-${item.name}`
    let name = normalizeResourceName(item.name)
    if (used.has(name)) name = normalizeResourceName(qualified)
    for (let n = 2; used.has(name); n += 1) name = normalizeResourceName(`${qualified.slice(0, 50)}-${n}`)
    used.add(name)
    names.set(item.fullName, name)
  }
  return names
}
