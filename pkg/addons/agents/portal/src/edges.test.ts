import { describe, expect, it } from 'vitest'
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
