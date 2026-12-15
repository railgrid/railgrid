import ts from 'typescript'
import { computed } from 'vue'
import { describe, expect, it } from 'vitest'
import richComposerSource from '../components/AgentRichComposer.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import chatSource from './AgentChat.vue?raw'
import threadsWorkspaceSource from './ThreadsWorkspace.vue?raw'
import { splitPageContext } from '@portal/addons/pageContext'

const userInlineSlice = chatMessageSource.match(
  /\/\/ A message sent from the console's Agents overlay[\s\S]*?(?=\nconst root = ref)/,
)?.[0] ?? ''
const compiledUserInline = ts.transpileModule(userInlineSlice, { compilerOptions: { target: ts.ScriptTarget.ES2020 } }).outputText

function evalChatMessageInline(message: Record<string, unknown>, skillLabels: Record<string, string> = {}) {
  const props = { message, skillLabels }
  return new Function(
    'computed', 'props', 'splitPageContext',
    `${compiledUserInline}
    return { userText: userText.value, userInlineParts: userInlineParts.value, userHasBubbleContent: userHasBubbleContent.value }`,
  )(computed, props, splitPageContext) as {
    userText: string
    userInlineParts: Array<{ type: 'text'; text: string } | { type: 'skill'; skillID: string } | { type: 'quote'; text: string }>
    userHasBubbleContent: boolean
  }
}

describe('Chat assistant selection quote & side-question flow', () => {
  it('renders inline quote parts inside user messages in ChatMessage', () => {
    const res = evalChatMessageInline({
      id: 'm-1',
      role: 'user',
      content: 'Why "host-managed auth"?',
      contentParts: [
        { type: 'text', text: 'Why ' },
        { type: 'quote', text: '  host-managed auth  ' },
        { type: 'text', text: '?' },
      ],
    })
    expect(res.userHasBubbleContent).toBe(true)
    expect(res.userInlineParts).toEqual([
      { type: 'text', text: 'Why ' },
      { type: 'quote', text: 'host-managed auth' },
      { type: 'text', text: '?' },
    ])
  })

  it('marks assistant prose as quote source and wires AITextSelectionMenu, AgentRichComposer.insertQuote, and ThreadsWorkspace side-question quotes', () => {
    expect(chatMessageSource).toContain('data-quote-source="assistant"')
    expect(chatMessageSource).toContain('agents-inline-quote')
    expect(chatMessageSource).toContain('data-testid="message-inline-quote"')

    expect(richComposerSource).toContain('function insertQuote(text: string): boolean')
    expect(richComposerSource).toContain('defineExpose({ focus, insertQuote,')

    expect(chatSource).toContain('<AITextSelectionMenu')
    expect(chatSource).toContain("@quote=\"handleQuoteSelection\"")
    expect(chatSource).toContain("@side-question=\"handleSideQuestionSelection\"")
    expect(chatSource).toContain('props.sideQuestion.initialDraftParts')

    expect(threadsWorkspaceSource).toContain("@side-question-quote=\"openSideQuestionWithQuote\"")
    expect(threadsWorkspaceSource).toContain('function openSideQuestionWithQuote(quoteText: string): void')
    expect(threadsWorkspaceSource).toContain('initialDraftParts:')
  })

  it('centers the side-question empty state after base welcome rules', async () => {
    const fsSpec = ['node', 'fs'].join(':')
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')
    const baseIdx = styleSource.indexOf('railgrid-addon-agents .agents-chat-welcome {')
    const sideIdx = styleSource.indexOf('railgrid-addon-agents .agents-chat-welcome--side-question {')
    expect(baseIdx).toBeGreaterThan(-1)
    expect(sideIdx).toBeGreaterThan(baseIdx)
    const sideRule = styleSource.slice(sideIdx, styleSource.indexOf('}', sideIdx) + 1)
    expect(sideRule).toContain('display: flex;')
    expect(sideRule).toContain('align-items: center;')
    expect(sideRule).toContain('justify-content: center;')
  })
})
