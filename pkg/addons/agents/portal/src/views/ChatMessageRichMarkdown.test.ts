// @vitest-environment jsdom
import DOMPurify from 'dompurify'
import { beforeEach, describe, expect, it } from 'vitest'
import agentMarkdownSource from '@portal/agentkit/AgentMarkdown.vue?raw'
import {
  clearSanitizedMarkdownCacheForTest,
  renderAssistantReply,
  sanitizedMarkdown,
} from '@portal/agentkit/markdown'
import chatMessageSource from './ChatMessage.vue?raw'
import runDetailSource from './RunDetail.vue?raw'
import vueChatSource from '../vue/chat.ts?raw'

function parseHTML(html: string): HTMLElement {
  const doc = new DOMParser().parseFromString(`<body>${html}</body>`, 'text/html')
  return doc.body
}

describe('Rich markdown hydrator wiring', () => {
  it('re-exports attachRichMarkdown and createRichMarkdownHydrator from @portal/agentkit/richMarkdown', () => {
    expect(vueChatSource).toContain('attachRichMarkdown')
    expect(vueChatSource).toContain('createRichMarkdownHydrator')
  })

  it('wires createRichMarkdownHydrator and dispose into ChatMessage, RunDetail, and AgentMarkdown', () => {
    expect(chatMessageSource).toContain('createRichMarkdownHydrator')
    expect(chatMessageSource).toContain('richMarkdownHydrator.sync(root.value)')
    expect(chatMessageSource).toContain('richMarkdownHydrator.dispose()')

    expect(runDetailSource).toContain('createRichMarkdownHydrator')
    expect(runDetailSource).toContain('richMarkdownHydrator.sync(root.value)')
    expect(runDetailSource).toContain('richMarkdownHydrator.dispose()')

    expect(agentMarkdownSource).toContain('createRichMarkdownHydrator')
    expect(agentMarkdownSource).toContain('richMarkdownHydrator.sync(wrapRef.value)')
    expect(agentMarkdownSource).toContain('richMarkdownHydrator.dispose()')
  })

  beforeEach(() => {
    clearSanitizedMarkdownCacheForTest()
  })

  it('sanitizes rich markdown features, math, shell variables, and links through real DOMPurify', () => {
    expect(DOMPurify.isSupported).toBe(true)

    // 1. Real XSS payloads are stripped.
    const xssRoot = parseHTML(sanitizedMarkdown('<p>safe</p><script>alert(1)</script><img src="x" onerror="alert(1)">'))
    expect(xssRoot.textContent).toBe('safe')
    expect(xssRoot.querySelector('script')).toBeNull()
    expect(xssRoot.querySelector('img')?.hasAttribute('onerror')).toBe(false)

    // 2. GFM pipe table alignments survive DOMPurify HTML profile; invalid align is stripped; currency stays literal.
    const tableMd = [
      '| Rank | Account | Total | Center |',
      '| ---: | --- | ---: | :---: |',
      '| 1 | [Northstar](https://example.com) | \\$420,000 | Q4 |',
      '| 2 | Helios | $285,000 | Q1 |',
    ].join('\n')
    const tableRoot = parseHTML(renderAssistantReply(tableMd).html)
    const headers = tableRoot.querySelectorAll('th')
    expect(headers[0]?.getAttribute('align')).toBe('right')
    expect(headers[2]?.getAttribute('align')).toBe('right')
    expect(headers[3]?.getAttribute('align')).toBe('center')
    const link = tableRoot.querySelector('td a')
    expect(link?.getAttribute('href')).toBe('https://example.com')
    expect(link?.getAttribute('target')).toBe('_blank')
    expect(link?.getAttribute('rel')).toBe('noopener noreferrer')
    const cells = tableRoot.querySelectorAll('td')
    expect(cells[2]?.textContent).toBe('$420,000')
    expect(cells[6]?.textContent).toBe('$285,000')
    expect(tableRoot.querySelectorAll('.k-ai-math').length).toBe(0)

    const badAlignRoot = parseHTML(sanitizedMarkdown('<table><tr><th align="justify">Bad</th></tr></table>'))
    expect(badAlignRoot.querySelector('th')?.hasAttribute('align')).toBe(false)

    // 3. Disabled task checkboxes survive real DOMPurify; mixed lists do not get ul.k-ai-task-list.
    const taskRoot = parseHTML(sanitizedMarkdown('- [x] Done\n- [ ] Open'))
    expect(taskRoot.querySelector('ul')?.classList.contains('k-ai-task-list')).toBe(true)
    const boxes = taskRoot.querySelectorAll<HTMLInputElement>('input.k-ai-task-checkbox[type="checkbox"]')
    expect(boxes.length).toBe(2)
    expect(boxes[0]?.hasAttribute('checked')).toBe(true)
    expect(boxes[1]?.hasAttribute('checked')).toBe(false)
    for (const box of boxes) {
      expect(box.hasAttribute('disabled')).toBe(true)
      expect(box.getAttribute('tabindex')).toBe('-1')
    }
    const mixedRoot = parseHTML(sanitizedMarkdown('- Plain\n- [x] Task'))
    expect(mixedRoot.querySelector('ul')?.classList.contains('k-ai-task-list')).toBe(false)
    expect(mixedRoot.querySelectorAll('li.k-ai-task-item').length).toBe(1)

    // 4. Callouts (all 5 types), hunk-aware diff blocks, and Mermaid cards render through real DOMPurify.
    const calloutTypes = ['NOTE', 'TIP', 'IMPORTANT', 'WARNING', 'CAUTION']
    const calloutMd = calloutTypes.map(t => `> [!${t}]\n> Body ${t}`).join('\n\n')
    const calloutRoot = parseHTML(sanitizedMarkdown(calloutMd))
    const callouts = calloutRoot.querySelectorAll('.k-ai-callout')
    expect(callouts.length).toBe(5)
    calloutTypes.forEach((t, i) => {
      expect(callouts[i]?.getAttribute('data-callout')).toBe(t.toLowerCase())
    })

    const diffMd = [
      '```diff',
      '--- a/notes.md',
      '+++ b/notes.md',
      '@@ -1,2 +1,2 @@',
      '--- old line',
      '+++ new line',
      '```',
    ].join('\n')
    const diffPre = parseHTML(sanitizedMarkdown(diffMd)).querySelector('pre.k-ai-diff')
    expect(diffPre?.getAttribute('data-diff-add')).toBe('1')
    expect(diffPre?.getAttribute('data-diff-del')).toBe('1')
    expect(diffPre?.querySelectorAll('.k-ai-diff-line--meta').length).toBe(2)

    const mmdCard = parseHTML(sanitizedMarkdown('```mermaid\nflowchart LR\n  A --> B\n```')).querySelector('.k-ai-mermaid')
    expect(mmdCard?.getAttribute('data-mermaid-label')).toBe('Flowchart')

    // 5. Shell variables stay literal text; real inline math still renders alongside them.
    const shellSamples = [
      'set PATH=$HOME:$PATH now',
      '$VAR/$VAR',
      '$A:$B',
      '${HOME}:${PATH}',
      'Outer$Inner$Leaf',
      'Costs $5, regex `^foo$`',
    ]
    for (const sample of shellSamples) {
      const root = parseHTML(sanitizedMarkdown(sample))
      expect(root.querySelectorAll('.k-ai-math').length).toBe(0)
      expect(root.textContent).toContain(sample.replace(/`/g, ''))
    }
    const mixedMathRoot = parseHTML(sanitizedMarkdown('Set PATH=$HOME:$PATH where $x = 1$.'))
    expect(mixedMathRoot.querySelectorAll('.k-ai-math--inline').length).toBe(1)
    expect(mixedMathRoot.querySelector('.k-ai-math--inline')?.getAttribute('data-math-tex')).toBe('x = 1')
    expect(mixedMathRoot.textContent).toContain('PATH=$HOME:$PATH')

    // 6. Math inside Markdown links stays inside one intact <a> with zero <div> children.
    // Confirm HTML5 parser genuinely splits nested <a> tags.
    expect(parseHTML('<a href="https://e.com">a <a href="#x">b</a></a>').querySelectorAll('a').length).toBe(2)
    for (const tc of [
      { md: '[link $x$](https://e.com)', text: 'link x', texs: ['x'] },
      { md: '[see $x$ and $y$ here](https://e.com)', text: 'see x and y here', texs: ['x', 'y'] },
      { md: '[see $$x^2$$](https://e.com)', text: 'see x^2', texs: ['x^2'] },
    ]) {
      const root = parseHTML(sanitizedMarkdown(tc.md))
      const anchors = root.querySelectorAll('a')
      expect(anchors.length).toBe(1)
      expect(anchors[0]?.getAttribute('href')).toBe('https://e.com')
      expect(anchors[0]?.getAttribute('target')).toBe('_blank')
      expect(anchors[0]?.getAttribute('rel')).toBe('noopener noreferrer')
      expect(anchors[0]?.textContent).toBe(tc.text)
      expect(anchors[0]?.querySelectorAll('a').length).toBe(0)
      expect(anchors[0]?.querySelectorAll('div').length).toBe(0)
      expect(Array.from(anchors[0]!.querySelectorAll('.k-ai-math--inline')).map(el => el.getAttribute('data-math-tex'))).toEqual(tc.texs)
      expect(root.querySelectorAll('[data-railgrid-math]').length).toBe(0)
    }

    // 7. Forged rich attributes and data-railgrid-math placeholders are stripped even alongside real math.
    const forgedMd = [
      'Real $y$.',
      '<span data-railgrid-math="fake-0">forged</span>',
      '<div data-railgrid-math="fake-0">forged</div>',
      '<span class="k-ai-math" data-math-tex="1+1" data-math-display="1">fake</span>',
      '<div class="k-ai-callout k-ai-callout--tip" data-callout="tip">fake</div>',
    ].join('\n\n')
    const forgedRoot = parseHTML(sanitizedMarkdown(forgedMd))
    expect(forgedRoot.querySelectorAll('[data-railgrid-math]').length).toBe(0)
    const realMaths = forgedRoot.querySelectorAll('.k-ai-math')
    expect(realMaths.length).toBe(1)
    expect(realMaths[0]?.getAttribute('data-math-tex')).toBe('y')
    expect(forgedRoot.querySelector('.k-ai-callout')).toBeNull()
  })
})
