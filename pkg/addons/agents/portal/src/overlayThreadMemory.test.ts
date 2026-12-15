import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { forgetOverlayThread, readOverlayThread, writeOverlayThread } from './overlayThreadMemory'

describe('overlayThreadMemory', () => {
  let original: PropertyDescriptor | undefined
  beforeEach(() => {
    original = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    const data = new Map<string, string>()
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (k: string) => data.get(k) ?? null,
        setItem: (k: string, v: string) => { data.set(k, v) },
        removeItem: (k: string) => { data.delete(k) },
      },
    })
  })
  afterEach(() => {
    if (original) Object.defineProperty(globalThis, 'localStorage', original)
    else delete (globalThis as { localStorage?: unknown }).localStorage
  })

  it('remembers one chat per workspace, person and agent', () => {
    writeOverlayThread('ws-1', 'u-1', 'helper', 'thread-a')
    writeOverlayThread('ws-2', 'u-1', 'helper', 'thread-b')
    writeOverlayThread('ws-1', 'u-2', 'helper', 'thread-c')
    writeOverlayThread('ws-1', 'u-1', 'builder', 'thread-d')
    expect(readOverlayThread('ws-1', 'u-1', 'helper')).toBe('thread-a')
    expect(readOverlayThread('ws-2', 'u-1', 'helper')).toBe('thread-b')
    expect(readOverlayThread('ws-1', 'u-2', 'helper')).toBe('thread-c')
    expect(readOverlayThread('ws-1', 'u-1', 'builder')).toBe('thread-d')
    writeOverlayThread('ws-1', 'u-1', 'helper', '')
    expect(readOverlayThread('ws-1', 'u-1', 'helper')).toBe('')
  })

  it('forgets only the chat that failed, never a newer choice', () => {
    writeOverlayThread('ws-1', 'u-1', 'helper', 'thread-new')
    forgetOverlayThread('ws-1', 'u-1', 'helper', 'thread-old')
    expect(readOverlayThread('ws-1', 'u-1', 'helper')).toBe('thread-new')
    forgetOverlayThread('ws-1', 'u-1', 'helper', 'thread-new')
    expect(readOverlayThread('ws-1', 'u-1', 'helper')).toBe('')
  })

  it('ignores missing scope and unavailable storage', () => {
    writeOverlayThread('', 'u-1', 'helper', 'x')
    expect(readOverlayThread('', 'u-1', 'helper')).toBe('')
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      get() { throw new Error('denied') },
    })
    expect(() => writeOverlayThread('ws-1', 'u-1', 'helper', 'x')).not.toThrow()
    expect(readOverlayThread('ws-1', 'u-1', 'helper')).toBe('')
  })
})
