// Host-only lazy registration for KaTeX math and Mermaid diagrams.
// Dynamically imported on first use so the main Console bundle stays lean and
// all JS, CSS, and font assets remain strictly same-origin ('self').

import DOMPurify from 'dompurify'
import { registerMarkdownRuntime, type MarkdownRichRuntime, type MarkdownTheme } from '../agentkit/markdownRuntime'

type KatexAPI = (typeof import('katex'))['default']
type MermaidAPI = (typeof import('mermaid'))['default']

let katexPromise: Promise<KatexAPI> | null = null
let mermaidPromise: Promise<MermaidAPI> | null = null
let mermaidQueue: Promise<void> = Promise.resolve()

function loadKatex(): Promise<KatexAPI> {
  if (!katexPromise) {
    katexPromise = Promise.all([
      import('katex'),
      import('katex/dist/katex.min.css'),
    ]).then(([mod]) => mod.default)
  }
  return katexPromise
}

function loadMermaid(): Promise<MermaidAPI> {
  if (!mermaidPromise) {
    mermaidPromise = import('mermaid').then(mod => mod.default)
  }
  return mermaidPromise
}

function mermaidThemeVariables(theme: MarkdownTheme): Record<string, unknown> {
  if (theme === 'light') {
    return {
      darkMode: false,
      background: 'transparent',
      fontFamily: '"Instrument Sans Variable", ui-sans-serif, system-ui, sans-serif',
      fontSize: '13px',
      primaryColor: '#f1f1f6',
      primaryTextColor: '#14152a',
      primaryBorderColor: '#6b48e8',
      lineColor: '#60637b',
      secondaryColor: '#eaeaf2',
      tertiaryColor: '#ffffff',
      textColor: '#14152a',
      mainBkg: '#ffffff',
      nodeBorder: '#dfdeeb',
      clusterBkg: 'rgba(107, 72, 232, 0.05)',
      clusterBorder: 'rgba(107, 72, 232, 0.3)',
      edgeLabelBackground: '#ffffff',
      actorBkg: '#f1f1f6',
      actorBorder: '#6b48e8',
      actorTextColor: '#14152a',
      signalColor: '#60637b',
      signalTextColor: '#14152a',
      labelBoxBkgColor: '#eaeaf2',
      labelBoxBorderColor: '#dfdeeb',
      labelTextColor: '#14152a',
      noteBkgColor: '#fdf2e0',
      noteBorderColor: 'rgba(143, 85, 0, 0.35)',
      noteTextColor: '#14152a',
      xyChart: {
        backgroundColor: 'transparent',
        titleColor: '#14152a',
        xAxisLabelColor: '#454866',
        yAxisLabelColor: '#454866',
        xAxisTitleColor: '#454866',
        yAxisTitleColor: '#454866',
        xAxisLineColor: '#dfdeeb',
        yAxisLineColor: '#dfdeeb',
        plotColorPalette: '#6b48e8,#067246,#0284c7,#b45309,#db2777',
      },
    }
  }
  return {
    darkMode: true,
    background: 'transparent',
    fontFamily: '"Instrument Sans Variable", ui-sans-serif, system-ui, sans-serif',
    fontSize: '13px',
    primaryColor: '#171927',
    primaryTextColor: '#e9e9f2',
    primaryBorderColor: '#8b6bff',
    lineColor: '#8587a1',
    secondaryColor: '#1e2033',
    tertiaryColor: '#111320',
    textColor: '#e9e9f2',
    mainBkg: '#171927',
    nodeBorder: 'rgba(255, 255, 255, 0.16)',
    clusterBkg: 'rgba(139, 107, 255, 0.06)',
    clusterBorder: 'rgba(139, 107, 255, 0.35)',
    edgeLabelBackground: '#111320',
    actorBkg: '#171927',
    actorBorder: '#8b6bff',
    actorTextColor: '#e9e9f2',
    signalColor: '#8587a1',
    signalTextColor: '#e9e9f2',
    labelBoxBkgColor: '#1e2033',
    labelBoxBorderColor: 'rgba(255, 255, 255, 0.14)',
    labelTextColor: '#e9e9f2',
    noteBkgColor: 'rgba(240, 166, 58, 0.14)',
    noteBorderColor: 'rgba(240, 166, 58, 0.4)',
    noteTextColor: '#e9e9f2',
    xyChart: {
      backgroundColor: 'transparent',
      titleColor: '#e9e9f2',
      xAxisLabelColor: '#a7a9c2',
      yAxisLabelColor: '#a7a9c2',
      xAxisTitleColor: '#a7a9c2',
      yAxisTitleColor: '#a7a9c2',
      xAxisLineColor: 'rgba(255, 255, 255, 0.14)',
      yAxisLineColor: 'rgba(255, 255, 255, 0.14)',
      plotColorPalette: '#8b6bff,#2fd6a0,#38bdf8,#f0a63a,#f472b6',
    },
  }
}

function sanitizeRenderID(raw: string): string {
  const cleaned = raw.replace(/[^A-Za-z0-9_-]/g, '')
  return cleaned ? `rg-mmd-${cleaned}` : `rg-mmd-${Date.now().toString(36)}`
}

function removeStrayMermaidNodes(safeId: string): void {
  if (typeof document === 'undefined') return
  document.getElementById(`d${safeId}`)?.remove()
  document.getElementById(safeId)?.remove()
}

export function createHostMarkdownRuntime(): MarkdownRichRuntime {
  return {
    async renderMath(tex: string, displayMode: boolean): Promise<string> {
      const katex = await loadKatex()
      const raw = katex.renderToString(tex, {
        displayMode,
        throwOnError: false,
        strict: 'ignore',
        trust: false,
        maxSize: 10,
        maxExpand: 300,
      })
      return DOMPurify.sanitize(raw, {
        USE_PROFILES: { html: true, svg: true, mathMl: true },
        ADD_ATTR: ['style', 'aria-hidden', 'xmlns'],
      })
    },

    renderMermaid(definition: string, options: { theme: MarkdownTheme; id: string }): Promise<string> {
      const task = mermaidQueue.then(async () => {
        const mermaid = await loadMermaid()
        const safeId = sanitizeRenderID(options.id)
        try {
          mermaid.initialize({
            startOnLoad: false,
            securityLevel: 'strict',
            suppressErrorRendering: true,
            secure: ['theme', 'themeVariables', 'darkMode', 'fontFamily', 'fontSize'],
            theme: 'base',
            themeVariables: mermaidThemeVariables(options.theme),
          })
          await mermaid.parse(definition)
          const rendered = await mermaid.render(safeId, definition)
          return DOMPurify.sanitize(rendered.svg, {
            USE_PROFILES: { svg: true, svgFilters: true, html: true },
            ADD_TAGS: ['style'],
            ADD_ATTR: ['dominant-baseline', 'text-anchor', 'marker-end', 'marker-start', 'xmlns', 'xmlns:xlink'],
            FORBID_TAGS: ['script', 'iframe', 'object', 'embed', 'form'],
            FORBID_ATTR: ['onload', 'onerror', 'onclick', 'onmouseover', 'onfocus'],
          })
        } finally {
          removeStrayMermaidNodes(safeId)
        }
      })
      mermaidQueue = task.then(() => undefined, () => undefined)
      return task
    },
  }
}

export function installMarkdownRuntime(): void {
  registerMarkdownRuntime(createHostMarkdownRuntime())
}
