import { describe, expect, it, vi } from 'vitest'
import { METHOD_NOT_FOUND, MCP_APPS_PROTOCOL_VERSION, ReadOnlyMcpAppBridge, type McpAppHostContext } from './bridge'

const resultText = '{"amount":9007199254740993.0000000000000001,"rate":1.2300}'

function setup(input: Record<string, unknown> | null = { query: 'select 1', nested: { count: 2 } }) {
  const posted: Array<Record<string, any>> = []
  const sizes: number[] = []
  const refused: string[] = []
  let context: McpAppHostContext = { theme: 'dark', displayMode: 'inline', availableDisplayModes: ['inline'], containerDimensions: { width: 640, maxHeight: 1600 } }
  const ready = vi.fn()
  const bridge = new ReadOnlyMcpAppBridge({
    post: message => posted.push(message as Record<string, any>),
    html: '<!doctype html><main>app</main>',
    result: resultText,
    input: input ?? undefined,
    hostContext: () => context,
    onSize: height => sizes.push(height),
    onReady: ready,
    onRefused: method => refused.push(method),
  })
  return { bridge, posted, sizes, refused, ready, setContext: (next: McpAppHostContext) => { context = next } }
}

const rpc = (message: Record<string, unknown>) => ({ jsonrpc: '2.0', ...message })

describe('the read-only MCP Apps bridge', () => {
  it('sends the HTML once, with allow-scripts only', () => {
    const { bridge, posted } = setup()
    bridge.handle(rpc({ method: 'ui/notifications/sandbox-proxy-ready', params: {} }))
    bridge.handle(rpc({ method: 'ui/notifications/sandbox-proxy-ready', params: {} }))
    expect(posted).toEqual([{ jsonrpc: '2.0', method: 'ui/notifications/sandbox-resource-ready', params: { html: '<!doctype html><main>app</main>', sandbox: 'allow-scripts' } }])
  })

  it('initializes with no capabilities and only presentation context', () => {
    const { bridge, posted } = setup()
    bridge.handle(rpc({ id: 1, method: 'ui/initialize', params: { protocolVersion: MCP_APPS_PROTOCOL_VERSION, appInfo: { name: 'a', version: '1' }, appCapabilities: {} } }))
    const answer = posted[0]!
    expect(answer.id).toBe(1)
    expect(answer.result.hostCapabilities).toEqual({})
    expect(answer.result.hostInfo).toEqual({ name: 'Railgrid Agents', version: '0.1.0' })
    expect(answer.result.hostContext).toEqual({ theme: 'dark', displayMode: 'inline', availableDisplayModes: ['inline'], containerDimensions: { width: 640, maxHeight: 1600 } })
    expect(JSON.stringify(answer)).not.toMatch(/tenant|token|authorization|secret|user|cluster|workspace/i)
  })

  it('sends the filtered arguments and the exact result text once the app is initialized', () => {
    const { bridge, posted, ready } = setup()
    bridge.handle(rpc({ method: 'ui/notifications/initialized' }))
    bridge.handle(rpc({ method: 'ui/notifications/initialized' }))
    expect(posted).toEqual([
      { jsonrpc: '2.0', method: 'ui/notifications/tool-input', params: { arguments: { query: 'select 1', nested: { count: 2 } } } },
      { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { content: [{ type: 'text', text: resultText }] } },
    ])
    expect(JSON.stringify(posted)).not.toContain('structuredContent')
    expect(ready).toHaveBeenCalledOnce()
  })

  it('refuses every request beyond showing: tools, resources, prompts, sampling, navigation, downloads, messages, model context', () => {
    const { bridge, posted, refused } = setup()
    const methods = [
      'tools/call', 'tools/list', 'resources/read', 'resources/list', 'resources/templates/list', 'prompts/list', 'prompts/get',
      'sampling/createMessage', 'ui/open-link', 'ui/download-file', 'ui/message', 'ui/update-model-context',
      'ui/request-display-mode', 'notifications/message', 'logging/setLevel', 'completion/complete', 'anything/else',
    ]
    methods.forEach((method, i) => bridge.handle(rpc({ id: 100 + i, method, params: { url: 'https://evil.example', name: 'delete_all', uri: 'file:///etc/passwd' } })))
    expect(refused).toEqual(methods)
    expect(posted).toHaveLength(methods.length)
    posted.forEach((answer, i) => {
      expect(answer).toEqual({ jsonrpc: '2.0', id: 100 + i, error: { code: METHOD_NOT_FOUND, message: `${methods[i]} is not available in this read-only view` } })
      expect(answer).not.toHaveProperty('result')
    })
  })

  it('answers a ping and ignores what is not JSON-RPC', () => {
    const { bridge, posted } = setup()
    bridge.handle(rpc({ id: 'p', method: 'ping' }))
    bridge.handle({ method: 'tools/call', id: 1 })
    bridge.handle('tools/call')
    bridge.handle(null)
    bridge.handle(rpc({ method: 'ui/notifications/request-teardown' }))
    expect(posted).toEqual([{ jsonrpc: '2.0', id: 'p', result: {} }])
  })

  it('clamps the size an app asks for', () => {
    const { bridge, sizes } = setup()
    bridge.handle(rpc({ method: 'ui/notifications/size-changed', params: { width: 320, height: 40 } }))
    bridge.handle(rpc({ method: 'ui/notifications/size-changed', params: { width: 320, height: 9_000_000 } }))
    bridge.handle(rpc({ method: 'ui/notifications/size-changed', params: { width: 320, height: Number.NaN } }))
    bridge.handle(rpc({ method: 'ui/notifications/size-changed', params: { height: '500' } }))
    expect(sizes).toEqual([96, 1600])
  })

  it('tells the app of a changed theme, once per change, after it has its data', () => {
    const { bridge, posted, setContext } = setup()
    bridge.setHostContext()
    expect(posted).toHaveLength(0)
    bridge.handle(rpc({ id: 1, method: 'ui/initialize', params: { protocolVersion: MCP_APPS_PROTOCOL_VERSION } }))
    bridge.handle(rpc({ method: 'ui/notifications/initialized' }))
    posted.length = 0
    bridge.setHostContext()
    expect(posted).toHaveLength(0)
    setContext({ theme: 'light', displayMode: 'inline', availableDisplayModes: ['inline'], containerDimensions: { width: 640, maxHeight: 1600 } })
    bridge.setHostContext()
    bridge.setHostContext()
    expect(posted).toEqual([{ jsonrpc: '2.0', method: 'ui/notifications/host-context-changed', params: expect.objectContaining({ theme: 'light' }) }])
  })

  it('asks the app to tear down and then stops relaying', async () => {
    const { bridge, posted } = setup()
    bridge.handle(rpc({ method: 'ui/notifications/initialized' }))
    posted.length = 0
    const done = bridge.teardown(1_000)
    const request = posted[0]!
    expect(request.method).toBe('ui/resource-teardown')
    bridge.handle(rpc({ id: request.id, result: {} }))
    await done
    bridge.handle(rpc({ id: 9, method: 'tools/call' }))
    expect(posted).toHaveLength(1)
  })

  it('sends no arguments when there are none', () => {
    const { bridge, posted } = setup(null)
    bridge.handle(rpc({ method: 'ui/notifications/initialized' }))
    expect(posted[0]).toEqual({ jsonrpc: '2.0', method: 'ui/notifications/tool-input', params: {} })
  })
})
