import ts from 'typescript'
import { computed, reactive, ref } from 'vue'
import { describe, expect, it } from 'vitest'
import chatSource from './AgentChat.vue?raw'
import zeroSource from '../components/ThreadsZeroAgentsState.vue?raw'

function mountHeroWelcomeHazeState(options: {
  compact?: boolean
  sideQuestion?: Record<string, unknown> | undefined
  messagesHasSnapshot?: boolean
  messages?: Array<Record<string, unknown>>
  showBlockedCard?: boolean
  blockedRecovery?: Record<string, unknown> | null
  modelCatalogPending?: boolean
  agent?: Record<string, unknown> | undefined
  agentReady?: boolean
} = {}) {
  const slice = chatSource.match(/const showHeroWelcomeHaze = computed\([\s\S]*?\n\)/)?.[0] ?? ''
  expect(slice).toContain('showHeroWelcomeHaze')

  const compiled = ts.transpileModule(slice, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const props = reactive({
    compact: options.compact ?? false,
    sideQuestion: options.sideQuestion,
  })
  const messagesHasSnapshot = ref(options.messagesHasSnapshot ?? true)
  const messages = ref(options.messages ?? [])
  const showBlockedCard = ref(options.showBlockedCard ?? false)
  const blockedRecovery = ref(options.blockedRecovery ?? null)
  const modelCatalogPending = ref(options.modelCatalogPending ?? false)
  const agent = ref(options.agent === undefined && !('agent' in options) ? { metadata: { name: 'assistant' } } : options.agent)
  const agentReady = ref(options.agentReady ?? true)

  const showHeroWelcomeHaze = new Function(
    'computed', 'props', 'messagesHasSnapshot', 'messages', 'showBlockedCard', 'blockedRecovery', 'modelCatalogPending', 'agent', 'agentReady',
    `${compiled}\nreturn showHeroWelcomeHaze`,
  )(
    computed, props, messagesHasSnapshot, messages, showBlockedCard, blockedRecovery, modelCatalogPending, agent, agentReady,
  )

  return {
    props,
    messagesHasSnapshot,
    messages,
    showBlockedCard,
    blockedRecovery,
    modelCatalogPending,
    agent,
    agentReady,
    showHeroWelcomeHaze,
  }
}

describe('AgentChat hero welcome haze', () => {
  it('activates only for full-page empty ready threads and turns off for compact, side-question, loading, blocked, or active threads', () => {
    const state = mountHeroWelcomeHazeState()
    expect(state.showHeroWelcomeHaze.value).toBe(true)

    state.messages.value = [{ id: 'm1' }]
    expect(state.showHeroWelcomeHaze.value).toBe(false)
    state.messages.value = []
    expect(state.showHeroWelcomeHaze.value).toBe(true)

    state.messagesHasSnapshot.value = false
    expect(state.showHeroWelcomeHaze.value).toBe(false)
    state.messagesHasSnapshot.value = true

    state.props.compact = true
    expect(state.showHeroWelcomeHaze.value).toBe(false)
    state.props.compact = false

    state.props.sideQuestion = { id: 'sq-1' }
    expect(state.showHeroWelcomeHaze.value).toBe(false)
    state.props.sideQuestion = undefined

    state.showBlockedCard.value = true
    state.blockedRecovery.value = { kind: 'no-models' }
    expect(state.showHeroWelcomeHaze.value).toBe(false)
    state.showBlockedCard.value = false
    state.blockedRecovery.value = null

    state.modelCatalogPending.value = true
    expect(state.showHeroWelcomeHaze.value).toBe(false)
    state.modelCatalogPending.value = false

    state.agentReady.value = false
    expect(state.showHeroWelcomeHaze.value).toBe(false)

    state.agent.value = undefined
    expect(state.showHeroWelcomeHaze.value).toBe(true)
  })

  it('wires welcome haze classes in AgentChat and ThreadsZeroAgentsState and defines dark/light, tab-hidden, and reduced-motion rules in style.css', async () => {
    const fsSpec = 'node:fs'
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')

    expect(chatSource).toContain('ref="conversationColumn"')
    expect(chatSource).toContain("'agents-conversation-column--welcome-haze': showHeroWelcomeHaze")
    expect(chatSource).toContain(':style="heroHazeStyle"')
    expect(zeroSource).toContain(":class=\"{ 'agents-zero-welcome-haze': !compact }\"")

    expect(styleSource).toContain('@keyframes agents-welcome-haze-outer')
    expect(styleSource).toContain('@keyframes agents-welcome-haze-core')
    expect(styleSource).toContain('var(--agents-haze-x, 50%) var(--agents-haze-y, 30%)')
    expect(styleSource).toContain('var(--agents-haze-x, 50%) var(--agents-haze-core-y, 28%)')
    expect(styleSource).toContain('var(--agents-haze-secondary-y, 37%)')
    expect(styleSource).toMatch(/railgrid-addon-agents \.agents-conversation-column--welcome-haze,\s*railgrid-addon-agents \.agents-zero-welcome-haze\s*\{[\s\S]*?position:\s*relative;[\s\S]*?isolation:\s*isolate;/)
    expect(styleSource).toMatch(/railgrid-addon-agents \.agents-conversation-column--welcome-haze::before,\s*railgrid-addon-agents \.agents-zero-welcome-haze::before\s*\{[\s\S]*?animation:\s*agents-welcome-haze-outer 7s ease-in-out infinite;/)
    expect(styleSource).toMatch(/railgrid-addon-agents \.agents-conversation-column--welcome-haze::after,\s*railgrid-addon-agents \.agents-zero-welcome-haze::after\s*\{[\s\S]*?animation:\s*agents-welcome-haze-core 5\.2s ease-in-out infinite;/)
    expect(styleSource).toContain('html.light railgrid-addon-agents .agents-conversation-column--welcome-haze::before')
    expect(styleSource).toContain('html.light railgrid-addon-agents .agents-zero-welcome-haze::before')
    expect(styleSource).toContain('html.light railgrid-addon-agents .agents-conversation-column--welcome-haze::after')
    expect(styleSource).toContain('html.light railgrid-addon-agents .agents-zero-welcome-haze::after')
    expect(styleSource).toMatch(/html\.is-tab-hidden railgrid-addon-agents \.agents-conversation-column--welcome-haze::before,[\s\S]*?html\.is-tab-hidden railgrid-addon-agents \.agents-zero-welcome-haze::after\s*\{[\s\S]*?animation-play-state:\s*paused;/)
    expect(styleSource).toMatch(/@media \(prefers-reduced-motion: reduce\)\s*\{\s*railgrid-addon-agents \.agents-conversation-column--welcome-haze::before,[\s\S]*?railgrid-addon-agents \.agents-zero-welcome-haze::after\s*\{[\s\S]*?animation:\s*none\s*!important;[\s\S]*?opacity:\s*0\.85;/)
    expect(styleSource).toMatch(/railgrid-addon-agents :is\(\.agents-conversation-column--welcome-haze,\s*\.agents-zero-welcome-haze\) \.k-ai-welcome-hero:not\(\.k-ai-welcome-hero--compact\) \.k-ai-welcome-hero__mark\s*\{[\s\S]*?drop-shadow\(/)
    expect(styleSource).toMatch(/html\.light railgrid-addon-agents :is\(\.agents-conversation-column--welcome-haze,\s*\.agents-zero-welcome-haze\) \.k-ai-welcome-hero:not\(\.k-ai-welcome-hero--compact\) \.k-ai-welcome-hero__mark\s*\{[\s\S]*?drop-shadow\(/)
  })

  it('centers the threads haze dynamically behind the hero icon and heading and clears it when inactive', () => {
    const centerSlice = chatSource.match(/const conversationColumn = ref[\s\S]*?\nfunction syncHeroHazeCenter\(\): void \{[\s\S]*?\n\}/)?.[0] ?? ''
    expect(centerSlice).toContain('syncHeroHazeCenter')

    const compiled = ts.transpileModule(centerSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText

    const showHeroWelcomeHaze = ref(true)
    const state = new Function(
      'ref', 'showHeroWelcomeHaze',
      `${compiled}\nreturn { conversationColumn, heroHazeStyle, syncHeroHazeCenter }`,
    )(ref, showHeroWelcomeHaze)

    const mockHero = {
      getBoundingClientRect: () => ({ left: 400, right: 600, top: 200, bottom: 320 }),
      querySelector: (selector: string) => {
        if (selector.includes('__mark')) {
          return { getBoundingClientRect: () => ({ left: 474, right: 526, top: 200, bottom: 252 }) }
        }
        if (selector.includes('__heading')) {
          return { getBoundingClientRect: () => ({ left: 380, right: 620, top: 268, bottom: 300 }) }
        }
        return null
      },
    }
    state.conversationColumn.value = {
      getBoundingClientRect: () => ({ left: 100, top: 100, width: 800, height: 600 }),
      querySelector: (selector: string) => (selector.includes('k-ai-welcome-hero') ? mockHero : null),
    }

    state.syncHeroHazeCenter()
    // Mark center X = (474 + 526)/2 = 500 -> (500 - 100) / 800 = 50.00%
    // Icon top..heading bottom midpoint = (200 + 300)/2 = 250 -> (250 - 100) / 600 = 25.00%
    const firstStyle = state.heroHazeStyle.value
    expect(firstStyle).toEqual({
      '--agents-haze-x': '50.00%',
      '--agents-haze-y': '25.00%',
      '--agents-haze-core-y': '23.00%',
      '--agents-haze-secondary-y': '32.00%',
    })

    state.syncHeroHazeCenter()
    expect(state.heroHazeStyle.value).toBe(firstStyle)

    showHeroWelcomeHaze.value = false
    state.syncHeroHazeCenter()
    expect(state.heroHazeStyle.value).toBeUndefined()
  })
})
