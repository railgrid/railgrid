import { describe, expect, it } from 'vitest'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }

const styleSource = readFileSync(new URL('./style.css', import.meta.url), 'utf8')
const agentUISource = readFileSync(new URL('../../../../../portal/src/agentkit/agent-ui.css', import.meta.url), 'utf8')

describe('agents addon stylesheet focus cascade', () => {
  it('wraps the blanket :focus-visible fallback in @layer base', () => {
    expect(styleSource).toMatch(
      /@layer\s+base\s*\{\s*railgrid-addon-agents\s+:focus-visible\s*\{[^}]*outline:\s*2px\s+solid\s+var\(--color-accent,\s*#8b6bff\)[^}]*\}\s*\}/,
    )
  })

  it('leaves no unlayered blanket railgrid-addon-agents :focus or :focus-visible rule', () => {
    const withoutBaseLayers = styleSource.replace(
      /@layer\s+base\s*\{(?:[^{}]|\{[^{}]*\})*\}/g,
      '',
    )
    expect(withoutBaseLayers).not.toMatch(/railgrid-addon-agents\s+:focus(?:-visible)?\s*\{/)
  })

  it('keeps AgentKit rich composer focus-visible outline cleared', () => {
    expect(agentUISource).toMatch(
      /\.k-ai-composer\s+\.assistant-rich-composer:focus-visible\s*\{[^}]*outline:\s*none;/,
    )
  })
})

describe('agents addon stylesheet code cascade', () => {
  it('wraps the blanket railgrid-addon-agents code fallback in @layer base', () => {
    expect(styleSource).toMatch(
      /@layer\s+base\s*\{\s*railgrid-addon-agents\s+code\s*\{[^}]*background:\s*var\(--color-surface-overlay,\s*#171927\)[^}]*\}\s*\}/,
    )
  })

  it('leaves no unlayered blanket railgrid-addon-agents code rule', () => {
    const withoutBaseLayers = styleSource.replace(
      /@layer\s+base\s*\{(?:[^{}]|\{[^{}]*\})*\}/g,
      '',
    )
    expect(withoutBaseLayers).not.toMatch(/(?:^|[,;\n}])\s*railgrid-addon-agents\s+code\s*(?:,|\{)/)
    expect(withoutBaseLayers).not.toMatch(/\.agents-body\s+code\b/)
  })
})
