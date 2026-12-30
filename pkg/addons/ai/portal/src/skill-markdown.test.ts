import { describe, expect, it, vi } from 'vitest'

const { sanitizeSpy } = vi.hoisted(() => ({
  sanitizeSpy: vi.fn((html: string, _cfg?: unknown) =>
    html
      .replace(/<script[\s\S]*?<\/script>/gi, '')
      .replace(/\son\w+="[^"]*"/gi, ''),
  ),
}))

vi.mock('dompurify', () => ({
  default: {
    addHook: vi.fn(),
    sanitize: sanitizeSpy,
  },
}))

import { renderSkillMarkdown } from './skill-markdown'

describe('renderSkillMarkdown', () => {
  it('renders headings, lists, and inline code cleanly via shared markdown sanitizer', () => {
    const html = renderSkillMarkdown([
      '## Build an add-on',
      '',
      'Follow these steps:',
      '',
      '1. Run `make generate`.',
      '2. Verify tests.',
      '',
      '- Item A',
      '- Item B',
    ].join('\n'))

    expect(html).toContain('<h2>Build an add-on</h2>')
    expect(html).toContain('<ol>')
    expect(html).toContain('<code>make generate</code>')
    expect(html).toContain('<ul>')
    expect(html).toContain('<li>Item A</li>')
    expect(sanitizeSpy).toHaveBeenCalledWith(expect.any(String), { USE_PROFILES: { html: true } })
  })

  it('strips leading YAML frontmatter before rendering', () => {
    const html = renderSkillMarkdown([
      '---',
      'name: build-addon',
      'description: Build a Railgrid add-on',
      '---',
      '# Heading',
      '',
      'Body text.',
    ].join('\n'))

    expect(html).not.toContain('<hr')
    expect(html).not.toContain('name: build-addon')
    expect(html).toContain('<h1>Heading</h1>')
    expect(html).toContain('<p>Body text.</p>')
  })

  it('strips unsafe markup and event handlers', () => {
    const html = renderSkillMarkdown(
      '[Docs](https://railgrid.ai) <script>alert(1)</script> <img src="x" onerror="alert(2)">',
    )
    expect(html).toContain('href="https://railgrid.ai"')
    expect(html).not.toContain('<script')
    expect(html).not.toContain('onerror')
  })

  it('reflows hard-wrapped paragraphs and keeps inline filenames as plain code', () => {
    const html = renderSkillMarkdown([
      'An add-on is served with',
      '`AGENTS.md` and `main.go`',
      'in one paragraph.',
    ].join('\n'))

    expect(html).not.toContain('<br')
    expect(html).toContain('<code>AGENTS.md</code>')
    expect(html).toContain('<code>main.go</code>')
    expect(html).not.toContain('k-ai-entity')
  })

  it('renders GFM tables with semantic thead and tbody markup', () => {
    const html = renderSkillMarkdown([
      '| File | Purpose |',
      '| --- | --- |',
      '| `main.go` | Entrypoint |',
    ].join('\n'))

    expect(html).toContain('<table>')
    expect(html).toContain('<thead>')
    expect(html).toContain('<th>File</th>')
    expect(html).toContain('<th>Purpose</th>')
    expect(html).toContain('<tbody>')
    expect(html).toContain('<td><code>main.go</code></td>')
    expect(html).toContain('<td>Entrypoint</td>')
  })

  it('returns empty string for blank or frontmatter-only content', () => {
    expect(renderSkillMarkdown('')).toBe('')
    expect(renderSkillMarkdown('   \n  ')).toBe('')
    expect(renderSkillMarkdown('---\nname: empty\n---\n')).toBe('')
  })
})
