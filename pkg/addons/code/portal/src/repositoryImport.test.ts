import { describe, expect, it } from 'vitest'
import { connectionHost, filterAvailable, importNames, registeredRepositories } from './repositoryImport'
import type { AvailableRepository, Repository } from './types'

function item(fullName: string, description = ''): AvailableRepository {
  const [owner, name] = fullName.split('/')
  return { fullName, owner, name, description, private: false, archived: false, fork: false }
}

describe('registeredRepositories', () => {
  it('finds a repository under its own owner, else its connection’s', () => {
    const registered = registeredRepositories([
      { name: 'one', repo: 'App', owner: 'Partner', connectionRef: 'git' },
      { name: 'two', repo: 'site', connectionRef: 'git' },
      { name: 'three', repo: 'lost', connectionRef: 'gone' },
    ] as Repository[], [{ name: 'git', owner: 'acme', provider: 'github' }], 'git')
    expect([...registered]).toEqual([['partner/app', 'one'], ['acme/site', 'two']])
  })

  it('does not take the same owner/name on another git host for the repository', () => {
    const repositories = [
      { name: 'public-api', repo: 'api', connectionRef: 'dotcom' },
      { name: 'mirror-api', repo: 'api', connectionRef: 'mirror' },
    ] as Repository[]
    const connections = [
      { name: 'dotcom', owner: 'acme', provider: 'github' },
      { name: 'mirror', owner: 'acme', provider: 'github' },
      { name: 'ghes', owner: 'acme', provider: 'github', baseURL: 'https://github.example.com/api/v3/' },
    ]
    expect([...registeredRepositories(repositories, connections, 'ghes')]).toEqual([])
    // Two connections to one host reach the same repository: the last registration names it.
    expect([...registeredRepositories(repositories, connections, 'mirror')]).toEqual([['acme/api', 'mirror-api']])
    expect([...registeredRepositories(repositories, connections, 'gone')]).toEqual([])
    expect(connectionHost({ provider: 'GitHub', baseURL: 'https://GitHub.example.com/api/v3/' })).toBe(connectionHost({ provider: 'github', baseURL: 'https://github.example.com/api/v3' }))
  })
})

describe('filterAvailable', () => {
  it('matches every word against the name and the description', () => {
    const all = [item('acme/api', 'Billing service'), item('acme/site'), item('other/api')]
    expect(filterAvailable(all, ' ')).toHaveLength(3)
    expect(filterAvailable(all, 'ACME api').map(found => found.fullName)).toEqual(['acme/api'])
    expect(filterAvailable(all, 'billing').map(found => found.fullName)).toEqual(['acme/api'])
  })
})

describe('importNames', () => {
  it('never gives two repositories, or one that exists, the same name', () => {
    const names = importNames([item('acme/My_App'), item('acme/api'), item('other/api'), item('third/api')], ['api', 'third-api'])
    expect(Object.fromEntries(names)).toEqual({
      'acme/My_App': 'my-app',
      'acme/api': 'acme-api',
      'other/api': 'other-api',
      'third/api': 'third-api-2',
    })
  })

  it('numbers names that are too long to tell apart', () => {
    const long = 'x'.repeat(100)
    const names = [...importNames([item(`acme/${long}`), item(`other/${long}`), item(`acme2/${long}`)], []).values()]
    expect(new Set(names).size).toBe(3)
  })
})
