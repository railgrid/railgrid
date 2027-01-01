// Choosing repositories to import out of what a connection reaches.

import { normalizeResourceName } from './api'
import type { AvailableRepository, Connection, Repository } from './types'

// registeredRepositories maps owner/name on GitHub, in lower case, to the
// Repository that stands for it already.
export function registeredRepositories(repositories: Repository[], connections: Pick<Connection, 'name' | 'owner'>[]): Map<string, string> {
  const owners = new Map(connections.map(connection => [connection.name, connection.owner]))
  const registered = new Map<string, string>()
  for (const repository of repositories) {
    const owner = repository.owner || owners.get(repository.connectionRef)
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
