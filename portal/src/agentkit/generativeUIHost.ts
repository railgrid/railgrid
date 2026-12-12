// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Sandboxed host for render_ui artifacts inside AgentThread and AgentGenerativeUIView.
// Frames AI-authored HTML inside an opaque-origin sandbox proxy with strict CSP.

import type { ToolUIPlacement } from './thread/types'

export const AGENT_UI_SANDBOX_PROXY_URL = '/services/portal/mcp-app-sandbox.html'
export const AGENT_UI_SANDBOX_ATTR = 'allow-scripts'
export const AGENT_UI_SANDBOX_CSP = [
  "default-src 'none'",
  "script-src 'unsafe-inline'",
  "style-src 'unsafe-inline'",
  'img-src data: blob:',
  'font-src data:',
  "connect-src 'none'",
  "media-src 'none'",
  "object-src 'none'",
  "frame-src 'none'",
  "child-src 'none'",
  "worker-src 'none'",
  "manifest-src 'none'",
  "form-action 'none'",
  "base-uri 'none'",
].join('; ')

export const GENERATIVE_UI_INLINE_MIN_HEIGHT = 96
export const GENERATIVE_UI_INLINE_MAX_HEIGHT_DESKTOP = 800
export const GENERATIVE_UI_INLINE_MAX_HEIGHT_MOBILE = 450

export function boundedGenerativeUIHeight(value: unknown, narrowViewport: boolean): number | null {
  if (typeof value !== 'number' || !Number.isFinite(value)) return null
  const maxHeight = narrowViewport
    ? GENERATIVE_UI_INLINE_MAX_HEIGHT_MOBILE
    : GENERATIVE_UI_INLINE_MAX_HEIGHT_DESKTOP
  return Math.max(GENERATIVE_UI_INLINE_MIN_HEIGHT, Math.min(maxHeight, Math.ceil(value)))
}

function hostThemeStyles(placement: ToolUIPlacement): string {
  const bodyRule = placement === 'inline'
    ? 'html { margin: 0; padding: 0; background: transparent; height: auto; min-height: 0; overflow-x: hidden; } body { display: flow-root; margin: 0; padding: 0; background: transparent; height: auto; min-height: 0; overflow-x: hidden; color: var(--foreground); font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; font-size: 14px; line-height: 1.5; -webkit-font-smoothing: antialiased; }'
    : 'html { height: 100%; } body { margin: 0; padding: 0; min-height: 100%; background: var(--background); color: var(--foreground); font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; font-size: 14px; line-height: 1.5; -webkit-font-smoothing: antialiased; }'
  return `<style data-railgrid-ui-host>
:root {
  color-scheme: dark;
  --background: #0a0b12;
  --content: #0e101a;
  --card: #111320;
  --sidebar: #111320;
  --border: rgba(255, 255, 255, 0.11);
  --card-border: rgba(255, 255, 255, 0.08);
  --foreground: #e9e9f2;
  --muted-foreground: #8a8ca6;
  --placeholder: #8587a1;
  --code-foreground: #d8d9ec;
  --primary: #8b6bff;
  --primary-foreground: #0a0b12;
  --secondary: #171927;
  --secondary-foreground: #e9e9f2;
  --accent: #a18aff;
  --link: #a18aff;
  --success: #2fd6a0;
  --warning: #f0a63a;
  --error: #ff5d5d;
  --chart-1: #8b6bff;
  --chart-2: #2fd6a0;
  --chart-3: #38bdf8;
  --chart-4: #f59e0b;
  --chart-5: #f472b6;
  --chart-6: #a78bfa;
}
html.light {
  color-scheme: light;
  --background: #f1f1f6;
  --content: #f8f8fc;
  --card: #ffffff;
  --sidebar: #ffffff;
  --border: #dfdeeb;
  --card-border: #e7e6f1;
  --foreground: #14152a;
  --muted-foreground: #565975;
  --placeholder: #60637b;
  --code-foreground: #262840;
  --primary: #6b48e8;
  --primary-foreground: #ffffff;
  --secondary: #eaeaf2;
  --secondary-foreground: #14152a;
  --accent: #5a38d6;
  --link: #5a38d6;
  --success: #067246;
  --warning: #8f5500;
  --error: #b22a32;
  --chart-1: #6b48e8;
  --chart-2: #0c9c66;
  --chart-3: #0284c7;
  --chart-4: #b45309;
  --chart-5: #db2777;
  --chart-6: #7c3aed;
}
*, *::before, *::after { box-sizing: border-box; }
${bodyRule}
</style>`
}

function hostRuntimeScript(initialTheme: 'light' | 'dark', placement: ToolUIPlacement): string {
  const inlineResize = placement === 'inline'
    ? `
    let scheduled = false;
    let lastHeight = 0;
    const measure = () => {
      scheduled = false;
      const body = document.body;
      if (!body) return;
      const rect = body.getBoundingClientRect();
      const overflowHeight = body.scrollHeight > window.innerHeight ? body.scrollHeight : 0;
      const next = Math.ceil(Math.max(rect.height, overflowHeight));
      if (next > 0 && next !== lastHeight) {
        lastHeight = next;
        window.parent.postMessage({ jsonrpc: '2.0', method: 'ui/notifications/size-changed', params: { height: next } }, '*');
      }
    };
    const scheduleMeasure = () => {
      if (scheduled) return;
      scheduled = true;
      requestAnimationFrame(measure);
    };
    if (typeof ResizeObserver !== 'undefined' && document.body) {
      new ResizeObserver(scheduleMeasure).observe(document.body);
    }
    if (typeof MutationObserver !== 'undefined' && document.body) {
      new MutationObserver(scheduleMeasure).observe(document.body, { childList: true, subtree: true, attributes: true, characterData: true });
    }
    window.addEventListener('load', scheduleMeasure);
    scheduleMeasure();`
    : ''

  return `<script data-railgrid-ui-host>
(() => {
  let currentTheme = '';
  const applyTheme = theme => {
    const normalized = theme === 'light' ? 'light' : 'dark';
    if (normalized === currentTheme) return;
    currentTheme = normalized;
    const isLight = normalized === 'light';
    document.documentElement.classList.toggle('light', isLight);
    document.documentElement.classList.toggle('dark', !isLight);
    window.dispatchEvent(new CustomEvent('themechange', { detail: { theme: normalized } }));
  };
  applyTheme(${JSON.stringify(initialTheme)});
  window.addEventListener('message', event => {
    const msg = event.data;
    if (!msg || typeof msg !== 'object' || msg.jsonrpc !== '2.0') return;
    if (msg.method === 'ui/notifications/host-context-changed' && msg.params && typeof msg.params.theme === 'string') {
      applyTheme(msg.params.theme);
    }
  });
  const init = () => {
    window.parent.postMessage({ jsonrpc: '2.0', method: 'ui/notifications/initialized', params: {} }, '*');${inlineResize}
  };
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init, { once: true });
  } else {
    init();
  }
})();
<` + `/script>`
}

function injectInitialThemeScript(initialTheme: 'light' | 'dark'): string {
  const isLight = initialTheme === 'light'
  return `<script data-railgrid-ui-theme>document.documentElement.classList.toggle('light',${isLight});document.documentElement.classList.toggle('dark',${!isLight});<` + `/script>`
}

function skipTagPastClose(doc: string, start: number): number {
  let quote: '"' | "'" | '' = ''
  for (let i = start; i < doc.length; i++) {
    const ch = doc[i]
    if (quote) {
      if (ch === quote) quote = ''
    } else if (ch === '"' || ch === "'") {
      quote = ch
    } else if (ch === '>') {
      return i + 1
    }
  }
  return doc.length
}

function skipHTMLTrivia(doc: string, start: number): { index: number; doctypeStart: number; doctypeEnd: number } {
  let i = start
  let doctypeStart = -1
  let doctypeEnd = -1
  if (i === 0 && doc.charCodeAt(0) === 0xfeff) i = 1
  while (i < doc.length) {
    const ws = /^\s+/.exec(doc.slice(i))
    if (ws) {
      i += ws[0].length
      continue
    }
    if (doc.startsWith('<!--', i)) {
      const end = doc.indexOf('-->', i + 4)
      i = end === -1 ? doc.length : end + 3
      continue
    }
    const dt = /^<!doctype\b[^>]*>/i.exec(doc.slice(i))
    if (dt) {
      if (doctypeStart === -1) {
        doctypeStart = i
        doctypeEnd = i + dt[0].length
      }
      i += dt[0].length
      continue
    }
    break
  }
  return { index: i, doctypeStart, doctypeEnd }
}

function matchOpenTagEnd(doc: string, pos: number, tagName: string): number {
  const open = new RegExp(`^<${tagName}(?=[\\s>])`, 'i').exec(doc.slice(pos))
  if (!open) return -1
  return skipTagPastClose(doc, pos + open[0].length)
}

function findLastBodyClose(doc: string, start: number): number {
  let i = start
  let last = -1
  while (i < doc.length) {
    const lt = doc.indexOf('<', i)
    if (lt === -1) break
    i = lt
    if (doc.startsWith('<!--', i)) {
      const end = doc.indexOf('-->', i + 4)
      if (end === -1) break
      i = end + 3
      continue
    }
    const tail = doc.slice(i)
    const bodyClose = /^<\/body\s*>/i.exec(tail)
    if (bodyClose) {
      last = i
      i += bodyClose[0].length
      continue
    }
    const rawTextTag = /^<(script|style)(?=[\s/>])/i.exec(tail)
    if (rawTextTag) {
      const tagEnd = skipTagPastClose(doc, i + rawTextTag[0].length)
      const closeRe = new RegExp(`<\\/${rawTextTag[1]}\\s*>`, 'i')
      const closeMatch = closeRe.exec(doc.slice(tagEnd))
      if (!closeMatch) break
      i = tagEnd + closeMatch.index + closeMatch[0].length
      continue
    }
    if (/^<[a-zA-Z!/]/.test(tail)) {
      i = skipTagPastClose(doc, i + 1)
    } else {
      i += 1
    }
  }
  return last
}

export function buildGenerativeUIHTML(
  rawHtml: string,
  opts: { theme: 'light' | 'dark'; placement: ToolUIPlacement },
): string {
  const cspMeta = `<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><meta http-equiv="Content-Security-Policy" content="${AGENT_UI_SANDBOX_CSP}">`
  const themeStyle = hostThemeStyles(opts.placement)
  const themeHeadScript = injectInitialThemeScript(opts.theme)
  const headPrefix = `${cspMeta}${themeStyle}${themeHeadScript}`
  const runtimeScript = hostRuntimeScript(opts.theme, opts.placement)

  const initialTrivia = skipHTMLTrivia(rawHtml, 0)
  const stripped = initialTrivia.doctypeStart !== -1
    ? `${rawHtml.slice(0, initialTrivia.doctypeStart)}${rawHtml.slice(initialTrivia.doctypeEnd)}`
    : rawHtml
  const { index: rootStart } = skipHTMLTrivia(stripped, 0)

  const htmlTagEnd = matchOpenTagEnd(stripped, rootStart, 'html')
  const headTagEnd = htmlTagEnd === -1 ? matchOpenTagEnd(stripped, rootStart, 'head') : -1
  const bodyTagEnd = htmlTagEnd === -1 && headTagEnd === -1 ? matchOpenTagEnd(stripped, rootStart, 'body') : -1

  if (htmlTagEnd === -1 && headTagEnd === -1 && bodyTagEnd === -1) {
    return `<!doctype html><html class="${opts.theme}"><head>${headPrefix}</head><body>${stripped}${runtimeScript}</body></html>`
  }

  let doc = stripped
  let scanFrom = rootStart
  if (htmlTagEnd !== -1) {
    const afterHtml = skipHTMLTrivia(doc, htmlTagEnd).index
    const nestedHeadEnd = matchOpenTagEnd(doc, afterHtml, 'head')
    if (nestedHeadEnd !== -1) {
      doc = `${doc.slice(0, nestedHeadEnd)}${headPrefix}${doc.slice(nestedHeadEnd)}`
      scanFrom = nestedHeadEnd + headPrefix.length
    } else {
      const injected = `<head>${headPrefix}</head>`
      doc = `${doc.slice(0, htmlTagEnd)}${injected}${doc.slice(htmlTagEnd)}`
      scanFrom = htmlTagEnd + injected.length
    }
  } else if (headTagEnd !== -1) {
    doc = `${doc.slice(0, headTagEnd)}${headPrefix}${doc.slice(headTagEnd)}`
    scanFrom = headTagEnd + headPrefix.length
  } else {
    const injected = `<head>${headPrefix}</head>`
    doc = `${doc.slice(0, rootStart)}${injected}${doc.slice(rootStart)}`
    scanFrom = rootStart + injected.length
  }

  const lastBodyClose = findLastBodyClose(doc, scanFrom)
  if (lastBodyClose !== -1) {
    doc = `${doc.slice(0, lastBodyClose)}${runtimeScript}${doc.slice(lastBodyClose)}`
  } else {
    doc = `${doc}${runtimeScript}`
  }

  return `<!doctype html>${doc}`
}

export interface GenerativeUIBridgeOptions {
  post: (message: unknown) => void
  html: string
  theme: 'light' | 'dark'
  onSize?: (height: number) => void
  onReady?: () => void
}

type RPC = { jsonrpc: '2.0'; id?: string | number; method?: string; params?: unknown }

function parseRPC(value: unknown): RPC | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const msg = value as RPC
  if (msg.jsonrpc !== '2.0' || typeof msg.method !== 'string') return null
  return msg
}

export class GenerativeUIBridge {
  private resourceSent = false
  private ready = false
  private closed = false
  private readonly initialTheme: 'light' | 'dark'
  private lastTheme: 'light' | 'dark'

  constructor(private readonly opts: GenerativeUIBridgeOptions) {
    this.initialTheme = opts.theme
    this.lastTheme = opts.theme
  }

  handle(value: unknown): void {
    if (this.closed) return
    const msg = parseRPC(value)
    if (!msg) return
    switch (msg.method) {
      case 'ui/notifications/sandbox-proxy-ready':
        if (this.resourceSent) return
        this.resourceSent = true
        this.opts.post({
          jsonrpc: '2.0',
          method: 'ui/notifications/sandbox-resource-ready',
          params: { html: this.opts.html, sandbox: AGENT_UI_SANDBOX_ATTR },
        })
        return
      case 'ui/notifications/initialized':
        this.ready = true
        if (this.lastTheme !== this.initialTheme) {
          this.opts.post({
            jsonrpc: '2.0',
            method: 'ui/notifications/host-context-changed',
            params: { theme: this.lastTheme },
          })
        }
        this.opts.onReady?.()
        return
      case 'ui/notifications/size-changed': {
        const params = msg.params && typeof msg.params === 'object' ? msg.params as Record<string, unknown> : {}
        if (typeof params.height === 'number' && Number.isFinite(params.height)) {
          this.opts.onSize?.(params.height)
        }
        return
      }
      default:
        if (msg.id !== undefined) {
          this.opts.post({
            jsonrpc: '2.0',
            id: msg.id,
            error: { code: -32601, message: `${msg.method} is not supported in Generative UI` },
          })
        }
    }
  }

  setTheme(theme: 'light' | 'dark'): void {
    if (this.closed || theme === this.lastTheme) return
    this.lastTheme = theme
    if (!this.ready) return
    this.opts.post({
      jsonrpc: '2.0',
      method: 'ui/notifications/host-context-changed',
      params: { theme },
    })
  }

  close(): void {
    this.closed = true
  }
}
