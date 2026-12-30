import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const here = path.dirname(fileURLToPath(import.meta.url))
const welcomeSrc = await readFile(path.join(here, 'welcome.ts'), 'utf8')
const welcomeMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(welcomeSrc, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(welcomeMod, welcomeMod.exports)

const { welcomeFirstName, welcomeGreeting } = welcomeMod.exports

test('welcomeFirstName prefers displayName first token and falls back cleanly to email prefix', () => {
  assert.equal(welcomeFirstName('Craig Wilhite', 'craig@railgrid.ai'), 'Craig')
  assert.equal(welcomeFirstName('  Ada Lovelace ', null), 'Ada')
  assert.equal(welcomeFirstName('craig@railgrid.ai', 'craig.wilhite@railgrid.ai'), 'Craig')
  assert.equal(welcomeFirstName('', 'jordan+dev@railgrid.ai'), 'Jordan')
  assert.equal(welcomeFirstName('', '12345@railgrid.ai'), '')
  assert.equal(welcomeFirstName('', ''), '')
  assert.equal(welcomeFirstName(null, null), '')
})

test('welcomeGreeting formats personalized and generic greetings with optional prompt', () => {
  assert.equal(welcomeGreeting('Craig'), "Good to see you, Craig. What's next?")
  assert.equal(welcomeGreeting(''), "Good to see you. What's next?")
  assert.equal(welcomeGreeting('Craig', { prompt: '' }), 'Good to see you, Craig.')
  assert.equal(welcomeGreeting('', { prompt: '' }), 'Good to see you.')
  assert.equal(welcomeGreeting('Craig', { prompt: 'Ready when you are.' }), 'Good to see you, Craig. Ready when you are.')
})

test('shared welcome ancestors and conversation CSS export consistent structure and version', async () => {
  const [heroSrc, canvasSrc, setupSrc, cssSrc, stylesSrc] = await Promise.all([
    readFile(path.join(here, 'AIWelcomeHero.vue'), 'utf8'),
    readFile(path.join(here, 'AIWelcomeCanvas.vue'), 'utf8'),
    readFile(path.join(here, 'AINoModelsSetupCard.vue'), 'utf8'),
    readFile(path.join(here, 'conversation.css'), 'utf8'),
    readFile(path.join(here, 'styles.ts'), 'utf8'),
  ])

  assert.match(heroSrc, /ensureAgentUIStyles\(\)/)
  assert.match(heroSrc, /class="k-ai-welcome-hero"/)
  assert.match(heroSrc, /class="k-ai-welcome-hero__mark"/)
  assert.match(canvasSrc, /<AIWelcomeHero/)
  assert.match(canvasSrc, /class="k-ai-welcome-canvas"/)
  assert.doesNotMatch(canvasSrc, /contour-grid/)
  assert.doesNotMatch(cssSrc, /k-ai-welcome-canvas__contour/)
  assert.match(setupSrc, /<AIComposer/)
  assert.match(setupSrc, /class="k-ai-model-setup"/)
  assert.doesNotMatch(setupSrc, /k-card k-card--flat/)
  assert.match(cssSrc, /\.k-ai-welcome-canvas\s*\{[\s\S]*?box-sizing:\s*border-box;/)
  assert.match(cssSrc, /\.k-ai-welcome-canvas--setup\s*\{[\s\S]*?justify-content:\s*safe center;/)
  assert.match(cssSrc, /\.k-ai-welcome-hero\s*\{/)
  assert.match(cssSrc, /\.k-ai-model-setup\s*\{/)
  assert.match(stylesSrc, /export const AGENT_UI_VERSION = 107\b/)
})
