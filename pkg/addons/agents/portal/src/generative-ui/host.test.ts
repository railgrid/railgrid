import { describe, expect, it, vi } from 'vitest'
import {
  GENERATIVE_UI_INLINE_MAX_HEIGHT_DESKTOP,
  GENERATIVE_UI_INLINE_MAX_HEIGHT_MOBILE,
  GENERATIVE_UI_INLINE_MIN_HEIGHT,
  GenerativeUIBridge,
  boundedGenerativeUIHeight,
  buildGenerativeUIHTML,
} from './host'

describe('generative-ui host and bridge', () => {
  it('injects CSP, semantic theme tokens, themechange script, and inline ResizeObserver', () => {
    const fragmentHtml = buildGenerativeUIHTML('<div id="app">Widget</div>', {
      theme: 'light',
      placement: 'inline',
    })
    expect(fragmentHtml).toContain('http-equiv="Content-Security-Policy"')
    expect(fragmentHtml).toContain("connect-src 'none'")
    expect(fragmentHtml).toContain('--background:')
    expect(fragmentHtml).toContain('--card:')
    expect(fragmentHtml).toContain('--chart-6:')
    expect(fragmentHtml).toContain('html.light')
    expect(fragmentHtml).toContain('themechange')
    expect(fragmentHtml).toContain('ui/notifications/size-changed')
    expect(fragmentHtml).toContain('height: auto; min-height: 0;')

    const fullDoc = buildGenerativeUIHTML('<!doctype html><html lang="en"><head data-x="1"><style>.a{}</style></head><body><script>const x = "</body>";</script><main>Mock</main></body></html>', {
      theme: 'light',
      placement: 'workbench',
    })
    expect(fullDoc.match(/<!doctype html>/gi)).toHaveLength(1)
    expect(fullDoc.startsWith('<!doctype html><html class="light"><head><meta charset="utf-8">')).toBe(true)
    expect(fullDoc).toContain('<script data-railgrid-ui-theme>')
    expect(fullDoc).toContain('data-railgrid-ui-host')
    expect(fullDoc.indexOf('<meta http-equiv="Content-Security-Policy"')).toBeLessThan(fullDoc.indexOf('<html lang="en">'))
    expect(fullDoc.indexOf('data-railgrid-ui-host')).toBeLessThan(fullDoc.indexOf('</head><html lang="en">'))
    expect(fullDoc).toContain("document.documentElement.classList.toggle('light',true)")
    expect(fullDoc).toContain('const x = "</body>";</script><main>Mock</main>')
    expect(fullDoc).not.toContain('ui/notifications/size-changed')

    const noHeadDoc = buildGenerativeUIHTML('<html lang="en"><body><p>Body</p></body></html>', {
      theme: 'light',
      placement: 'inline',
    })
    expect(noHeadDoc.startsWith('<!doctype html><html class="light"><head><meta charset="utf-8">')).toBe(true)
    expect(noHeadDoc.indexOf('data-railgrid-ui-host')).toBeLessThan(noHeadDoc.indexOf('</head><html lang="en">'))
    expect(noHeadDoc).toContain('display: flow-root;')
    expect(noHeadDoc).toContain('body.scrollHeight > window.innerHeight')
  })

  it('clamps inline heights differently for desktop and mobile viewports', () => {
    expect(boundedGenerativeUIHeight(40, false)).toBe(GENERATIVE_UI_INLINE_MIN_HEIGHT)
    expect(boundedGenerativeUIHeight(1200, false)).toBe(GENERATIVE_UI_INLINE_MAX_HEIGHT_DESKTOP)
    expect(boundedGenerativeUIHeight(1200, true)).toBe(GENERATIVE_UI_INLINE_MAX_HEIGHT_MOBILE)
    expect(boundedGenerativeUIHeight(Number.NaN, false)).toBeNull()
  })

  it('completes sandbox handshake, relays size changes, and pushes live theme switches', () => {
    const posted: unknown[] = []
    const sizes: number[] = []
    const onReady = vi.fn()
    const bridge = new GenerativeUIBridge({
      post: msg => posted.push(msg),
      html: '<!doctype html><div>ok</div>',
      theme: 'dark',
      onSize: h => sizes.push(h),
      onReady,
    })

    bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/sandbox-proxy-ready' })
    expect(posted).toHaveLength(1)
    expect(posted[0]).toEqual({
      jsonrpc: '2.0',
      method: 'ui/notifications/sandbox-resource-ready',
      params: { html: '<!doctype html><div>ok</div>', sandbox: 'allow-scripts' },
    })

    bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/initialized' })
    expect(onReady).toHaveBeenCalledTimes(1)
    expect(posted).toHaveLength(1)

    bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/size-changed', params: { height: 312 } })
    expect(sizes).toEqual([312])

    bridge.setTheme('light')
    expect(posted[1]).toEqual({
      jsonrpc: '2.0',
      method: 'ui/notifications/host-context-changed',
      params: { theme: 'light' },
    })

    // If setTheme runs before iframe finishes initializing, flush new theme on initialized.
    const preInitPosted: unknown[] = []
    const preInitBridge = new GenerativeUIBridge({
      post: msg => preInitPosted.push(msg),
      html: '<!doctype html><div>ok</div>',
      theme: 'dark',
    })
    preInitBridge.setTheme('light')
    expect(preInitPosted).toHaveLength(0)
    preInitBridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/initialized' })
    expect(preInitPosted).toEqual([{
      jsonrpc: '2.0',
      method: 'ui/notifications/host-context-changed',
      params: { theme: 'light' },
    }])
  })
})
