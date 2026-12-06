// The read-only MCP Apps bridge: the host end of the extension's JSON-RPC
// over postMessage, to the hub's proxy frame and through it to the app.
//
// The app is shown, and told, and nothing more. It gets its HTML once, the
// call's recorded arguments and result, and the presentation context (theme,
// display mode, the container's size); it may say how tall it wants to be
// (clamped) and answer a ping. Every other request is refused with
// "method not found": no tools/call, resources/*, prompts/*, sampling, no
// ui/open-link, ui/download-file, ui/message, ui/update-model-context or
// ui/request-display-mode. The host advertises no capabilities and sends no
// credential, tenant or user.

import { boundedMcpAppInlineHeight, MCP_APP_SANDBOX } from './host'

export const MCP_APPS_PROTOCOL_VERSION = '2026-01-26'
export const MCP_APP_HOST_INFO = { name: 'Railgrid Agents', version: '0.1.0' } as const
export const METHOD_NOT_FOUND = -32601

/** The presentation protocol: all the app learns of the host. */
export interface McpAppHostContext {
  theme: 'light' | 'dark'
  displayMode: 'inline'
  availableDisplayModes: ['inline']
  containerDimensions: { width: number; maxHeight: number }
}

export interface McpAppBridgeOptions {
  /** Posts one message to the proxy frame's window. */
  post: (message: unknown) => void
  /** The app's HTML, already constrained (constrainMcpAppHTML). */
  html: string
  /** The call's result text, exactly as verified. */
  result: string
  /** The call's arguments, filtered (safeMcpAppToolInput). */
  input?: Record<string, unknown>
  hostContext: () => McpAppHostContext
  /** The app asked for a height, clamped. */
  onSize?: (height: number) => void
  /** The app has its input and result. */
  onReady?: () => void
  /** A request the bridge refused, by method: for tests and diagnostics. */
  onRefused?: (method: string) => void
}

type RPC = { jsonrpc: '2.0'; id?: string | number; method?: string; params?: unknown; result?: unknown; error?: unknown }

function rpcOf(value: unknown): RPC | null {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return null
  const message = value as RPC
  if (message.jsonrpc !== '2.0') return null
  const hasID = typeof message.id === 'string' || typeof message.id === 'number'
  if (typeof message.method !== 'string' && !hasID) return null
  return message
}

function paramsOf(message: RPC): Record<string, unknown> {
  const params = message.params
  return params !== null && typeof params === 'object' && !Array.isArray(params) ? params as Record<string, unknown> : {}
}

export class ReadOnlyMcpAppBridge {
  private resourceSent = false
  private dataSent = false
  private closed = false
  private nextID = 1
  private lastContext = ''
  private readonly pending = new Map<string | number, (ok: boolean) => void>()

  constructor(private readonly opts: McpAppBridgeOptions) {}

  /** One message from the proxy frame's window; the caller checked event.source. */
  handle(value: unknown): void {
    if (this.closed) return
    const message = rpcOf(value)
    if (!message) return
    const isRequest = typeof message.method === 'string' && message.id !== undefined
    const isNotification = typeof message.method === 'string' && message.id === undefined
    if (!isRequest && !isNotification) {
      // A response to a request of the host's (ui/resource-teardown).
      const settle = this.pending.get(message.id!)
      if (settle) {
        this.pending.delete(message.id!)
        settle(message.error === undefined)
      }
      return
    }
    const method = message.method!
    if (isNotification) {
      switch (method) {
        case 'ui/notifications/sandbox-proxy-ready':
          if (this.resourceSent) return
          this.resourceSent = true
          this.opts.post({ jsonrpc: '2.0', method: 'ui/notifications/sandbox-resource-ready', params: { html: this.opts.html, sandbox: MCP_APP_SANDBOX } })
          return
        case 'ui/notifications/initialized':
          this.sendData()
          return
        case 'ui/notifications/size-changed': {
          const height = boundedMcpAppInlineHeight(paramsOf(message).height)
          if (height !== null) this.opts.onSize?.(height)
          return
        }
        default:
          // Anything else an app announces changes nothing here.
          return
      }
    }
    switch (method) {
      case 'ui/initialize': {
        const asked = paramsOf(message).protocolVersion
        this.respond(message.id!, {
          protocolVersion: typeof asked === 'string' && asked === MCP_APPS_PROTOCOL_VERSION ? asked : MCP_APPS_PROTOCOL_VERSION,
          hostInfo: { ...MCP_APP_HOST_INFO },
          hostCapabilities: {},
          hostContext: this.context(),
        })
        return
      }
      case 'ping':
        this.respond(message.id!, {})
        return
      default:
        this.opts.onRefused?.(method)
        this.opts.post({ jsonrpc: '2.0', id: message.id, error: { code: METHOD_NOT_FOUND, message: `${method} is not available in this read-only view` } })
    }
  }

  /** Tells the app of a changed theme or size; unchanged context is not resent. */
  setHostContext(): void {
    if (this.closed || !this.dataSent) return
    const context = this.opts.hostContext()
    const key = JSON.stringify(context)
    if (key === this.lastContext) return
    this.lastContext = key
    this.opts.post({ jsonrpc: '2.0', method: 'ui/notifications/host-context-changed', params: context })
  }

  /** Asks the app to tear down, waiting at most timeoutMs, then stops relaying. */
  async teardown(timeoutMs = 700): Promise<void> {
    if (this.closed) return
    if (this.dataSent) {
      const id = `teardown-${this.nextID++}`
      const answered = new Promise<boolean>(resolve => {
        this.pending.set(id, resolve)
        setTimeout(() => { this.pending.delete(id); resolve(false) }, timeoutMs)
      })
      this.opts.post({ jsonrpc: '2.0', id, method: 'ui/resource-teardown', params: {} })
      await answered
    }
    this.closed = true
    this.pending.clear()
  }

  private context(): McpAppHostContext {
    const context = this.opts.hostContext()
    this.lastContext = JSON.stringify(context)
    return context
  }

  private sendData(): void {
    if (this.dataSent) return
    this.dataSent = true
    this.opts.post({ jsonrpc: '2.0', method: 'ui/notifications/tool-input', params: this.opts.input ? { arguments: this.opts.input } : {} })
    // The exact result text is the one content block: parsing it into
    // structuredContent could round large JSON numbers.
    this.opts.post({ jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { content: [{ type: 'text', text: this.opts.result }] } })
    this.opts.onReady?.()
  }

  private respond(id: string | number, result: unknown): void {
    this.opts.post({ jsonrpc: '2.0', id, result })
  }
}
