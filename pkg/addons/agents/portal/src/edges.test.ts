import { describe, expect, it, vi } from 'vitest'
import { ApiClient, R } from './api'
import { edgeKey, edgeKeyOf, edgeLabel, edgeRefOf, edgeWiring } from './edges'
import type { EdgeServer } from './types'

const edge = (kind: string, name: string): EdgeServer => ({ kind, metadata: { name }, spec: {} }) as EdgeServer

describe('edge keys', () => {
  it('keeps a Linux server its bare name and names a Mac or Windows host by its kind', () => {
    expect(edgeKeyOf(edge('LinuxServer', 'box'))).toBe('box')
    expect(edgeKeyOf(edge('MacOSServer', 'box'))).toBe('MacOSServer/box')
    expect(edgeKeyOf(edge('WindowsServer', 'box'))).toBe('WindowsServer/box')
    expect(edgeKey('LinuxServer', '')).toBe('')
  })

  it('turns a key back into the edgeRef and the template wiring', () => {
    expect(edgeRefOf('box')).toEqual({ kind: 'LinuxServer', name: 'box' })
    expect(edgeRefOf('MacOSServer/mini')).toEqual({ kind: 'MacOSServer', name: 'mini' })
    expect(edgeRefOf('WindowsServer/winbox')).toEqual({ kind: 'WindowsServer', name: 'winbox' })
    expect(edgeWiring('box')).toBe('LinuxServer/box')
    expect(edgeWiring('MacOSServer/mini')).toBe('MacOSServer/mini')
    expect(edgeWiring('WindowsServer/winbox')).toBe('WindowsServer/winbox')
    expect(edgeWiring('')).toBe('')
    expect(edgeLabel('MacOSServer/mini')).toBe('mini (Mac)')
    expect(edgeLabel('WindowsServer/winbox')).toBe('winbox (Windows)')
    expect(edgeLabel('box')).toBe('box')
  })
})

describe('ApiClient.listEdgeServers', () => {
  it('returns fulfilled edge kinds when another kind fails (e.g. 403 on windowsservers)', async () => {
    const api = new ApiClient({ cluster: 'c1', fetch: vi.fn() } as never)
    const listAll = vi.fn(async (ref: { resource: string }) => {
      if (ref === R.linuxservers) return [{ metadata: { name: 'lin-1' }, spec: {} }]
      if (ref === R.macosservers) return [{ metadata: { name: 'mac-1' }, spec: {} }]
      if (ref === R.windowsservers) throw new Error('Forbidden')
      return []
    })
    ;(api as unknown as { kube: { listAll: typeof listAll } }).kube = { listAll }

    const edges = await api.listEdgeServers()
    expect(edges.map(e => [e.kind, e.metadata.name])).toEqual([
      ['LinuxServer', 'lin-1'],
      ['MacOSServer', 'mac-1'],
    ])
  })

  it('throws the first error when every edge kind fails', async () => {
    const api = new ApiClient({ cluster: 'c1', fetch: vi.fn() } as never)
    const listAll = vi.fn(async (ref: { resource: string }) => {
      throw new Error(`failed ${ref.resource}`)
    })
    ;(api as unknown as { kube: { listAll: typeof listAll } }).kube = { listAll }

    await expect(api.listEdgeServers()).rejects.toThrow('failed linuxservers')
  })
})
