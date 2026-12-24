import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  PREVIEW_BRIDGE_ANNOTATION_PINS,
  PREVIEW_BRIDGE_ANNOTATION_SELECTED,
  PREVIEW_BRIDGE_ANNOTATION_START,
  PREVIEW_BRIDGE_ANNOTATION_STOP,
  PREVIEW_BRIDGE_PROTOCOL_VERSION,
  PreviewBridgeController,
} from './previewBridge'

class FakeWindow {
  listeners = new Map<string, Set<(event: unknown) => void>>()
  setTimeout = globalThis.setTimeout.bind(globalThis)
  clearTimeout = globalThis.clearTimeout.bind(globalThis)
  location = { origin: 'https://console.example.test' }

  addEventListener(type: string, cb: (event: unknown) => void): void {
    const set = this.listeners.get(type) ?? new Set()
    set.add(cb)
    this.listeners.set(type, set)
  }

  removeEventListener(type: string, cb: (event: unknown) => void): void {
    this.listeners.get(type)?.delete(cb)
  }

  dispatchMessage(event: Record<string, unknown>): void {
    for (const cb of this.listeners.get('message') ?? []) cb(event)
  }
}

class FakePort {
  onmessage: ((event: MessageEvent) => void) | null = null
  sent: unknown[] = []
  closed = false

  start(): void {}
  close(): void { this.closed = true }
  postMessage(data: unknown): void { this.sent.push(data) }
  deliver(data: unknown): void {
    this.onmessage?.({ data } as MessageEvent)
  }
}

describe('PreviewBridgeController', () => {
  let fakeWindow: FakeWindow
  const originalWindow = (globalThis as Record<string, unknown>).window

  beforeEach(() => {
    fakeWindow = new FakeWindow()
    ;(globalThis as Record<string, unknown>).window = fakeWindow
  })

  afterEach(() => {
    if (originalWindow === undefined) delete (globalThis as Record<string, unknown>).window
    else (globalThis as Record<string, unknown>).window = originalWindow
  })

  it('connects on exact origin, toggles annotation mode, and syncs pins', () => {
    const iframeWindow = { postMessage: vi.fn() }
    const frame = {
      src: 'https://demo-dev.apps.example.test/',
      contentWindow: iframeWindow,
    } as unknown as HTMLIFrameElement

    const states: string[] = []
    const modes: boolean[] = []
    const selections: unknown[] = []

    const controller = new PreviewBridgeController({
      getFrame: () => frame,
      onState: state => states.push(state),
      onAnnotationMode: active => modes.push(active),
      onAnnotation: selection => selections.push(selection),
    })

    controller.connect('demo')
    expect(states.at(-1)).toBe('connecting')
    expect(iframeWindow.postMessage).toHaveBeenCalledWith(
      { type: 'railgrid.preview-bridge.probe', version: PREVIEW_BRIDGE_PROTOCOL_VERSION },
      'https://demo-dev.apps.example.test',
    )

    const port = new FakePort()
    // Wrong origin is ignored.
    fakeWindow.dispatchMessage({
      origin: 'https://evil.example.test',
      source: iframeWindow,
      data: { type: 'railgrid.preview-bridge.ready', version: 1, documentID: 'doc-1' },
      ports: [port],
    })
    expect(states.at(-1)).toBe('connecting')

    // Exact origin + matching source establishes the session.
    fakeWindow.dispatchMessage({
      origin: 'https://demo-dev.apps.example.test',
      source: iframeWindow,
      data: { type: 'railgrid.preview-bridge.ready', version: 1, documentID: 'doc-1' },
      ports: [port],
    })
    const start = port.sent[0] as { type: string; version: number; sessionID: string; generation: string }
    expect(start.type).toBe('railgrid.preview-bridge.start')
    port.deliver({
      type: 'railgrid.preview-bridge.connected',
      version: 1,
      sessionID: start.sessionID,
      generation: start.generation,
      path: '/',
    })
    expect(states.at(-1)).toBe('connected')

    expect(controller.startAnnotationMode()).toBe(true)
    expect(port.sent.at(-1)).toMatchObject({ type: PREVIEW_BRIDGE_ANNOTATION_START })

    port.deliver({
      type: PREVIEW_BRIDGE_ANNOTATION_SELECTED,
      version: 1,
      sessionID: start.sessionID,
      generation: start.generation,
      documentID: 'doc-1',
      path: '/home',
      viewport: { width: 1280, height: 720 },
      target: { tag: 'button', text: 'Save', rect: { x: 1, y: 2, width: 30, height: 20 } },
    })
    expect(selections).toHaveLength(1)

    controller.setAnnotationPins([{
      id: 'ann-1',
      number: 1,
      documentID: 'doc-1',
      pagePath: '/home',
      boundingRect: { x: 1, y: 2, width: 30, height: 20 },
      target: { tag: 'button' },
    }])
    expect(port.sent.at(-1)).toMatchObject({ type: PREVIEW_BRIDGE_ANNOTATION_PINS })

    controller.stopAnnotationMode()
    expect(port.sent.at(-1)).toMatchObject({ type: PREVIEW_BRIDGE_ANNOTATION_STOP })

    controller.destroy()
    expect(port.closed).toBe(true)
    expect(modes).toEqual([true, false])
  })
})
