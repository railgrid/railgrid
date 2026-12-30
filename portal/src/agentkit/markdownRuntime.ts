// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Host-provided lazy runtime registry for rich markdown features (KaTeX math
// and Mermaid diagrams). Keeping this registry free of npm dependencies lets
// add-on IIFE bundles reuse the Console host's code-split chunks without
// bundling KaTeX or Mermaid into every add-on's main.js.

export type MarkdownTheme = 'light' | 'dark'

export interface MarkdownRichRuntime {
  renderMath(tex: string, displayMode: boolean): Promise<string>
  renderMermaid(definition: string, options: { theme: MarkdownTheme; id: string }): Promise<string>
}

const RUNTIME_KEY = Symbol.for('railgrid.agentkit.markdownRuntime.v1')

export function registerMarkdownRuntime(runtime: MarkdownRichRuntime | null): void {
  const store = globalThis as Record<PropertyKey, unknown>
  if (runtime) {
    store[RUNTIME_KEY] = runtime
  } else {
    delete store[RUNTIME_KEY]
  }
}

export function getMarkdownRuntime(): MarkdownRichRuntime | null {
  const store = globalThis as Record<PropertyKey, unknown>
  const candidate = store[RUNTIME_KEY]
  if (
    candidate
    && typeof candidate === 'object'
    && typeof (candidate as MarkdownRichRuntime).renderMath === 'function'
    && typeof (candidate as MarkdownRichRuntime).renderMermaid === 'function'
  ) {
    return candidate as MarkdownRichRuntime
  }
  return null
}
