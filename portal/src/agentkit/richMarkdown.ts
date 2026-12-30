// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Hydrates math equations (KaTeX) and Mermaid diagrams inside sanitized
// assistant markdown using the Console host's lazy markdown runtime.
// Deliberately kept separate from markdown.ts so markdown.ts stays free of
// runtime/DOM hydration dependencies.

import { copyTextToClipboard } from '../portalkit/clipboard'
import { getMarkdownRuntime, type MarkdownTheme } from './markdownRuntime'

const MAX_MATH_CACHE = 200
const MAX_MERMAID_CACHE = 64
const MERMAID_RENDER_DEBOUNCE_MS = 120

interface CachedMermaidEntry {
  svg: string
  idPrefix: string
}

const mathCache = new Map<string, string>()
const mermaidCache = new Map<string, CachedMermaidEntry>()
const inFlightMath = new Map<string, Promise<string>>()
const inFlightMermaid = new Map<string, Promise<CachedMermaidEntry>>()
let nextMermaidSeq = 0

function lruGet<T>(cache: Map<string, T>, key: string): T | undefined {
  const value = cache.get(key)
  if (value === undefined) return undefined
  cache.delete(key)
  cache.set(key, value)
  return value
}

function lruSet<T>(cache: Map<string, T>, key: string, value: T, max: number): void {
  cache.delete(key)
  cache.set(key, value)
  if (cache.size > max) {
    const oldest = cache.keys().next().value
    if (oldest !== undefined) cache.delete(oldest)
  }
}

function rewriteSvgIDPrefix(svg: string, fromPrefix: string, toPrefix: string): string {
  if (!fromPrefix || fromPrefix === toPrefix || !svg.includes(fromPrefix)) return svg
  const escaped = fromPrefix.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return svg.replace(new RegExp(`${escaped}(?![0-9])`, 'g'), toPrefix)
}

function extractSvgIDPrefix(svg: string, fallback: string): string {
  return /\bid="(rg-mmd-[A-Za-z0-9_-]+)"/.exec(svg)?.[1] ?? fallback
}

export function clearRichMarkdownCachesForTest(): void {
  mathCache.clear()
  mermaidCache.clear()
  inFlightMath.clear()
  inFlightMermaid.clear()
}

export function resolveDocumentTheme(): MarkdownTheme {
  if (typeof document === 'undefined' || !document.documentElement) return 'dark'
  return document.documentElement.classList.contains('light') ? 'light' : 'dark'
}

export interface RichMarkdownSyncOptions {
  theme?: MarkdownTheme
}

export interface RichMarkdownHydrator {
  sync(root: ParentNode, options?: RichMarkdownSyncOptions): void
  dispose(): void
}

function applyMermaidView(card: HTMLElement, view: 'diagram' | 'source', toggleBtn: HTMLButtonElement | null): void {
  const stage = card.querySelector<HTMLElement>('.k-ai-mermaid__stage')
  const sourcePre = card.querySelector<HTMLElement>('pre.k-ai-mermaid__source')
  card.dataset.mermaidView = view
  if (stage) stage.hidden = view !== 'diagram'
  if (sourcePre) sourcePre.hidden = view === 'diagram'
  if (toggleBtn) {
    toggleBtn.setAttribute('aria-pressed', view === 'source' ? 'true' : 'false')
    toggleBtn.textContent = view === 'source' ? 'Diagram' : 'Source'
    toggleBtn.setAttribute('aria-label', view === 'source' ? 'Show diagram' : 'Show Mermaid source')
  }
}

function wireMermaidControls(card: HTMLElement, source: string): {
  toggleBtn: HTMLButtonElement | null
  statusEl: HTMLElement | null
} {
  const header = card.querySelector<HTMLElement>('.k-ai-mermaid__header')
  const actions = card.querySelector<HTMLElement>('.k-ai-mermaid__actions')
  const statusEl = header?.querySelector<HTMLElement>('.k-ai-mermaid__status') ?? null
  let toggleBtn = actions?.querySelector<HTMLButtonElement>('.k-ai-mermaid__toggle') ?? null

  if (card.dataset.mermaidControlsWired === '1' || !actions) {
    return { toggleBtn, statusEl }
  }
  card.dataset.mermaidControlsWired = '1'

  toggleBtn = document.createElement('button')
  toggleBtn.type = 'button'
  toggleBtn.className = 'k-ai-mermaid__btn k-ai-mermaid__toggle'
  toggleBtn.textContent = 'Source'
  toggleBtn.setAttribute('aria-pressed', 'false')
  toggleBtn.setAttribute('aria-label', 'Show Mermaid source')
  toggleBtn.hidden = true
  toggleBtn.addEventListener('click', () => {
    if (card.dataset.mermaidState !== 'rendered') return
    const current = card.dataset.mermaidView === 'source' ? 'source' : 'diagram'
    applyMermaidView(card, current === 'source' ? 'diagram' : 'source', toggleBtn)
  })
  actions.appendChild(toggleBtn)

  const copyBtn = document.createElement('button')
  copyBtn.type = 'button'
  copyBtn.className = 'k-ai-mermaid__btn k-ai-mermaid__copy'
  copyBtn.textContent = 'Copy'
  copyBtn.setAttribute('aria-label', 'Copy Mermaid source')
  const feedback = document.createElement('span')
  feedback.className = 'agents-code-copy-feedback'
  feedback.setAttribute('role', 'status')
  feedback.setAttribute('aria-live', 'polite')
  let timer: ReturnType<typeof setTimeout> | undefined
  let attempt = 0
  copyBtn.addEventListener('click', async () => {
    const current = ++attempt
    clearTimeout(timer)
    copyBtn.textContent = 'Copy'
    feedback.textContent = ''
    const latestSource = card.querySelector('pre.k-ai-mermaid__source code')?.textContent ?? source
    try {
      const ok = await copyTextToClipboard(latestSource)
      if (!ok) throw new Error('Clipboard unavailable')
      if (current !== attempt) return
      copyBtn.textContent = 'Copied'
      feedback.textContent = 'Copied'
      timer = setTimeout(() => {
        copyBtn.textContent = 'Copy'
        feedback.textContent = ''
      }, 2000)
    } catch {
      if (current !== attempt) return
      feedback.textContent = 'Could not copy. Select the source to copy it.'
    }
  })
  actions.appendChild(copyBtn)
  actions.appendChild(feedback)

  return { toggleBtn, statusEl }
}

function mountMermaidSVG(
  card: HTMLElement,
  entry: CachedMermaidEntry,
  theme: MarkdownTheme,
  source: string,
  toggleBtn: HTMLButtonElement | null,
  statusEl: HTMLElement | null,
): void {
  const stage = card.querySelector<HTMLElement>('.k-ai-mermaid__stage')
  if (!stage) return
  const mountPrefix = `rg-mmd-m${++nextMermaidSeq}`
  stage.innerHTML = rewriteSvgIDPrefix(entry.svg, entry.idPrefix, mountPrefix)
  card.dataset.mermaidState = 'rendered'
  card.dataset.mermaidRenderedTheme = theme
  card.dataset.mermaidRenderedSource = source
  if (statusEl) statusEl.textContent = ''
  if (toggleBtn) toggleBtn.hidden = false
  const preferredView = card.dataset.mermaidView === 'source' ? 'source' : 'diagram'
  applyMermaidView(card, preferredView, toggleBtn)
}

export function createRichMarkdownHydrator(): RichMarkdownHydrator {
  let disposed = false
  let lastRoot: ParentNode | null = null
  let explicitTheme: MarkdownTheme | undefined
  let observedTheme: MarkdownTheme = resolveDocumentTheme()
  let controller: AbortController | null = null
  const pendingTimers = new Map<HTMLElement, ReturnType<typeof setTimeout>>()
  let observer: MutationObserver | null = null

  function ensureThemeObserver(): void {
    if (observer || disposed) return
    if (typeof MutationObserver === 'undefined' || typeof document === 'undefined' || !document.documentElement) return
    observer = new MutationObserver(() => {
      if (disposed || !lastRoot) return
      const nextTheme = resolveDocumentTheme()
      if (nextTheme === observedTheme) return
      observedTheme = nextTheme
      if (explicitTheme === undefined) {
        sync(lastRoot)
      }
    })
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
  }

  function clearPendingTimer(card: HTMLElement): void {
    const timer = pendingTimers.get(card)
    if (timer !== undefined) {
      clearTimeout(timer)
      pendingTimers.delete(card)
    }
  }

  function pruneDetachedTimers(): void {
    for (const card of Array.from(pendingTimers.keys())) {
      if (typeof card.isConnected === 'boolean' && !card.isConnected) {
        clearPendingTimer(card)
      }
    }
  }

  function hydrateMath(root: ParentNode, signal: AbortSignal): void {
    const nodes = root.querySelectorAll<HTMLElement>('[data-math-tex]')
    if (!nodes.length) return
    const runtime = getMarkdownRuntime()
    nodes.forEach((el) => {
      const tex = el.dataset.mathTex ?? ''
      if (!tex) return
      if (el.dataset.mathRendered === '1' && el.dataset.mathRenderedTex === tex) return
      const display = el.dataset.mathDisplay === '1'
      const cacheKey = `${display ? '1' : '0'}\0${tex}`
      const cached = lruGet(mathCache, cacheKey)
      if (cached !== undefined) {
        el.innerHTML = cached
        el.dataset.mathRendered = '1'
        el.dataset.mathRenderedTex = tex
        el.classList.add('is-rendered')
        return
      }
      if (!runtime) return

      let pending = inFlightMath.get(cacheKey)
      if (!pending) {
        pending = runtime.renderMath(tex, display).then((html) => {
          lruSet(mathCache, cacheKey, html, MAX_MATH_CACHE)
          return html
        }).finally(() => {
          inFlightMath.delete(cacheKey)
        })
        inFlightMath.set(cacheKey, pending)
      }
      void pending.then((html) => {
        if (disposed || signal.aborted) return
        if (typeof el.isConnected === 'boolean' && !el.isConnected) return
        if (el.dataset.mathTex !== tex) return
        el.innerHTML = html
        el.dataset.mathRendered = '1'
        el.dataset.mathRenderedTex = tex
        el.classList.add('is-rendered')
      }).catch(() => {
        // Leave fallback raw TeX visible if KaTeX fails to load or render.
      })
    })
  }

  function attachMermaidPromise(
    card: HTMLElement,
    promise: Promise<CachedMermaidEntry>,
    theme: MarkdownTheme,
    source: string,
    signal: AbortSignal,
    toggleBtn: HTMLButtonElement | null,
    statusEl: HTMLElement | null,
  ): void {
    void promise.then((entry) => {
      if (disposed || signal.aborted) return
      if (typeof card.isConnected === 'boolean' && !card.isConnected) return
      const currentSource = card.querySelector('pre.k-ai-mermaid__source code')?.textContent?.trim() ?? ''
      if (currentSource !== source) return
      mountMermaidSVG(card, entry, theme, source, toggleBtn, statusEl)
    }).catch(() => {
      if (disposed || signal.aborted) return
      if (typeof card.isConnected === 'boolean' && !card.isConnected) return
      const currentSource = card.querySelector('pre.k-ai-mermaid__source code')?.textContent?.trim() ?? ''
      if (currentSource !== source) return
      // Do not cache errors so streaming updates recover as soon as the diagram completes.
      card.dataset.mermaidState = 'error'
      const stage = card.querySelector<HTMLElement>('.k-ai-mermaid__stage')
      const sourcePre = card.querySelector<HTMLElement>('pre.k-ai-mermaid__source')
      if (stage) {
        stage.hidden = true
        stage.innerHTML = ''
      }
      if (sourcePre) sourcePre.hidden = false
      if (toggleBtn) toggleBtn.hidden = true
      if (statusEl) statusEl.textContent = 'Source view'
    })
  }

  function hydrateMermaid(root: ParentNode, theme: MarkdownTheme, signal: AbortSignal): void {
    pruneDetachedTimers()
    const cards = root.querySelectorAll<HTMLElement>('.k-ai-mermaid')
    if (!cards.length) return
    const runtime = getMarkdownRuntime()
    cards.forEach((card) => {
      const source = card.querySelector('pre.k-ai-mermaid__source code')?.textContent?.trim() ?? ''
      const { toggleBtn, statusEl } = wireMermaidControls(card, source)
      if (!source) return
      if (
        card.dataset.mermaidState === 'rendered'
        && card.dataset.mermaidRenderedTheme === theme
        && card.dataset.mermaidRenderedSource === source
      ) {
        return
      }

      const cacheKey = `${theme}\0${source}`
      const cached = lruGet(mermaidCache, cacheKey)
      if (cached !== undefined) {
        clearPendingTimer(card)
        mountMermaidSVG(card, cached, theme, source, toggleBtn, statusEl)
        return
      }

      const existing = inFlightMermaid.get(cacheKey)
      if (existing) {
        clearPendingTimer(card)
        attachMermaidPromise(card, existing, theme, source, signal, toggleBtn, statusEl)
        return
      }

      if (!runtime) return

      clearPendingTimer(card)
      const timer = setTimeout(() => {
        pendingTimers.delete(card)
        if (disposed || signal.aborted) return
        if (typeof card.isConnected === 'boolean' && !card.isConnected) return
        const latestSource = card.querySelector('pre.k-ai-mermaid__source code')?.textContent?.trim() ?? ''
        if (!latestSource || latestSource !== source) return

        const cachedNow = lruGet(mermaidCache, cacheKey)
        if (cachedNow !== undefined) {
          mountMermaidSVG(card, cachedNow, theme, source, toggleBtn, statusEl)
          return
        }

        let pending = inFlightMermaid.get(cacheKey)
        if (!pending) {
          const renderId = `m${++nextMermaidSeq}`
          pending = runtime.renderMermaid(source, { theme, id: renderId }).then((svg) => {
            const entry: CachedMermaidEntry = {
              svg,
              idPrefix: extractSvgIDPrefix(svg, `rg-mmd-${renderId}`),
            }
            // Always populate cache even if the initiating card detached mid-stream.
            lruSet(mermaidCache, cacheKey, entry, MAX_MERMAID_CACHE)
            return entry
          }).finally(() => {
            inFlightMermaid.delete(cacheKey)
          })
          inFlightMermaid.set(cacheKey, pending)
        }
        attachMermaidPromise(card, pending, theme, source, signal, toggleBtn, statusEl)
      }, MERMAID_RENDER_DEBOUNCE_MS)
      pendingTimers.set(card, timer)
    })
  }

  function sync(root: ParentNode, options?: RichMarkdownSyncOptions): void {
    if (disposed) return
    lastRoot = root
    explicitTheme = options?.theme
    const theme = options?.theme ?? resolveDocumentTheme()
    observedTheme = resolveDocumentTheme()
    ensureThemeObserver()
    if (!controller || controller.signal.aborted) {
      controller = new AbortController()
    }
    hydrateMath(root, controller.signal)
    hydrateMermaid(root, theme, controller.signal)
  }

  function dispose(): void {
    disposed = true
    if (controller) {
      controller.abort()
      controller = null
    }
    for (const timer of pendingTimers.values()) clearTimeout(timer)
    pendingTimers.clear()
    if (observer) {
      observer.disconnect()
      observer = null
    }
    lastRoot = null
  }

  return { sync, dispose }
}

export function attachRichMarkdown(root: ParentNode, options?: RichMarkdownSyncOptions): RichMarkdownHydrator {
  const hydrator = createRichMarkdownHydrator()
  hydrator.sync(root, options)
  return hydrator
}
