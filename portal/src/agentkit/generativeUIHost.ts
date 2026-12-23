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

const HOST_FONT_FAMILIES = new Set(['Instrument Sans Variable', 'IBM Plex Mono'])

let hostFontFaceCssPromise: Promise<string> | null = null

function normalizeFontFamilyName(raw: string): string {
  return raw.trim().replace(/^['"]|['"]$/g, '')
}

function bytesToBase64(bytes: Uint8Array): string {
  let binary = ''
  const chunkSize = 0x8000
  for (let i = 0; i < bytes.length; i += chunkSize) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunkSize))
  }
  return btoa(binary)
}

function isSameOriginFontUrl(rawUrl: string, baseUrl: string): string | null {
  try {
    const resolved = new URL(rawUrl, baseUrl)
    if (resolved.origin !== window.location.origin) return null
    if (!/\.woff2(?:$|[?#])/i.test(resolved.pathname + resolved.search)) return null
    return resolved.href
  } catch {
    return null
  }
}

function isLatinUnicodeRange(range: string): boolean {
  const trimmed = range.trim()
  if (!trimmed) return true
  return /U\+0+-0*FF\b/i.test(trimmed)
}

/**
 * Clears the cached font-face CSS promise (used by unit tests).
 */
export function resetHostFontFaceCssCache(): void {
  hostFontFaceCssPromise = null
}

/**
 * Resolves host `@font-face` rules for Instrument Sans Variable and IBM Plex
 * Mono (Latin subsets) into base64 `data:font/woff2` rules so opaque-origin
 * GenUI iframes (`font-src data:`) render with the same fonts on Windows and
 * macOS instead of falling back to Segoe UI / SF Pro.
 */
export function resolveHostFontFaceCss(): Promise<string> {
  if (typeof document === 'undefined' || typeof window === 'undefined' || typeof fetch !== 'function' || typeof btoa !== 'function') {
    return Promise.resolve('')
  }
  if (hostFontFaceCssPromise) return hostFontFaceCssPromise

  hostFontFaceCssPromise = (async () => {
    const matched: Array<{
      family: string
      style: string
      weight: string
      stretch: string
      display: string
      unicodeRange: string
      format: string
      url: string
    }> = []

    for (const sheet of Array.from(document.styleSheets)) {
      let rules: CSSRuleList
      try {
        rules = sheet.cssRules
      } catch {
        continue
      }
      const baseUrl = sheet.href || window.location.href
      for (const rule of Array.from(rules)) {
        if (typeof CSSFontFaceRule === 'undefined' || !(rule instanceof CSSFontFaceRule)) continue
        const style = rule.style
        const family = normalizeFontFamilyName(style.getPropertyValue('font-family'))
        if (!HOST_FONT_FAMILIES.has(family)) continue
        const unicodeRange = style.getPropertyValue('unicode-range') || ''
        if (!isLatinUnicodeRange(unicodeRange)) continue
        const src = style.getPropertyValue('src')
        const urlMatch = src.match(/url\(\s*(['"]?)([^'")]+)\1\s*\)\s*format\(\s*['"]?(woff2(?:-variations)?)['"]?\s*\)/i)
          ?? src.match(/url\(\s*(['"]?)([^'"()]+\.woff2(?:[?#][^'")]*)?)\1\s*\)/i)
        if (!urlMatch?.[2]) continue
        const sameOriginUrl = isSameOriginFontUrl(urlMatch[2], baseUrl)
        if (!sameOriginUrl) continue
        matched.push({
          family,
          style: style.getPropertyValue('font-style') || 'normal',
          weight: style.getPropertyValue('font-weight') || '400',
          stretch: style.getPropertyValue('font-stretch') || '',
          display: style.getPropertyValue('font-display') || 'swap',
          unicodeRange,
          format: (urlMatch[3] || 'woff2').toLowerCase(),
          url: sameOriginUrl,
        })
      }
    }

    if (!matched.length) {
      hostFontFaceCssPromise = null
      return ''
    }

    const dataUriByUrl = new Map<string, string>()
    await Promise.all(
      Array.from(new Set(matched.map(entry => entry.url))).map(async (url) => {
        try {
          const response = await fetch(url)
          if (!response.ok) return
          const buffer = await response.arrayBuffer()
          dataUriByUrl.set(url, `data:font/woff2;base64,${bytesToBase64(new Uint8Array(buffer))}`)
        } catch {
          // Gracefully fall back to system fonts when a font asset cannot be read.
        }
      }),
    )

    const rulesOut: string[] = []
    for (const entry of matched) {
      const dataUri = dataUriByUrl.get(entry.url)
      if (!dataUri) continue
      const declarations = [
        `font-family: "${entry.family}"`,
        `font-style: ${entry.style}`,
        `font-weight: ${entry.weight}`,
        entry.stretch ? `font-stretch: ${entry.stretch}` : '',
        `font-display: ${entry.display}`,
        `src: url("${dataUri}") format("${entry.format}")`,
        entry.unicodeRange ? `unicode-range: ${entry.unicodeRange}` : '',
      ].filter(Boolean)
      rulesOut.push(`@font-face { ${declarations.join('; ')}; }`)
    }
    if (!rulesOut.length) {
      hostFontFaceCssPromise = null
      return ''
    }
    return rulesOut.join('\n')
  })()

  return hostFontFaceCssPromise
}

function hostThemeStyles(placement: ToolUIPlacement, fontFaceCss = ''): string {
  const bodyRule = placement === 'inline'
    ? 'html { margin: 0; padding: 0; background: transparent; height: auto; min-height: 0; overflow-x: hidden; } body { display: flow-root; margin: 0; padding: 0; background: transparent; height: auto; min-height: 0; overflow-x: hidden; color: var(--foreground); font-family: var(--font-sans); font-size: 14px; line-height: 1.5; -webkit-font-smoothing: antialiased; }'
    : 'html { height: 100%; } body { margin: 0; padding: 0; min-height: 100%; background: var(--background); color: var(--foreground); font-family: var(--font-sans); font-size: 14px; line-height: 1.5; -webkit-font-smoothing: antialiased; }'
  const safeFontFaceCss = fontFaceCss.replace(/<\/style/gi, '<\\/style')
  const embeddedFonts = safeFontFaceCss ? `${safeFontFaceCss}\n` : ''
  return `<style data-railgrid-ui-host>
${embeddedFonts}:root {
  color-scheme: dark;
  --font-sans: "Instrument Sans Variable", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
  --font-mono: "IBM Plex Mono", ui-monospace, "SF Mono", Menlo, Consolas, monospace;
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
code, pre { font-family: var(--font-mono); }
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

export function buildGenerativeUIHTML(
  rawHtml: string,
  opts: { theme: 'light' | 'dark'; placement: ToolUIPlacement; fontFaceCss?: string },
): string {
  const cspMeta = `<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><meta http-equiv="Content-Security-Policy" content="${AGENT_UI_SANDBOX_CSP}">`
  const themeStyle = hostThemeStyles(opts.placement, opts.fontFaceCss)
  const themeHeadScript = injectInitialThemeScript(opts.theme)
  const headPrefix = `${cspMeta}${themeStyle}${themeHeadScript}`
  const runtimeScript = hostRuntimeScript(opts.theme, opts.placement)
  const bodyContent = rawHtml
    .replace(/^\uFEFF+/, '')
    .replace(/^(?:\s*<!doctype\b[^>]*>)+/i, '')

  return `<!doctype html><html class="${opts.theme}"><head>${headPrefix}${runtimeScript}</head>${bodyContent}`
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
