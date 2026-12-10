import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    throw new Error(`unexpected import ${name}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const composer = await loadTS('composer.ts')
const paletteSource = await readFile(path.join(here, 'AICommandPalette.vue'), 'utf8')
const composerSource = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')
const popoverSource = await readFile(path.join(here, '../portalkit/useAnchoredPopover.ts'), 'utf8')

test('assistantSlashToken supports colons, underscores, digits, and hyphens for qualified skills', () => {
  assert.deepEqual(composer.assistantSlashToken('/'), { start: 0, end: 1, query: '' })
  assert.deepEqual(composer.assistantSlashToken('/workspace:build_v2-app'), { start: 0, end: 23, query: 'workspace:build_v2-app' })
  assert.deepEqual(composer.assistantSlashToken('run /system:build'), { start: 4, end: 17, query: 'system:build' })
  assert.equal(composer.consumeAssistantSlashToken('run /system:build'), 'run ')
})

test('AICommandPalette supports directSkillsMode, compact single-line rows, top popover anchoring, and footer outside listbox', () => {
  assert.match(popoverSource, /placement\?: 'bottom' \| 'top'/)
  assert.match(popoverSource, /matchTriggerWidth\?: boolean/)

  assert.match(paletteSource, /const directSkillsMode = computed\(\(\) => props\.commands\.length === 1 && props\.commands\[0\]\?\.id === 'skill'\)/)
  assert.match(paletteSource, /placement: 'top', matchTriggerWidth: true/)
  assert.match(paletteSource, /view\.value = directSkillsMode\.value \? 'skills' : 'commands'/)
  assert.match(paletteSource, /if \(view\.value === 'skills' && directSkillsMode\.value\) return emit\('close'\)/)
  assert.match(paletteSource, /<BookOpen class="h-3\.5 w-3\.5 shrink-0 text-text-muted"/)
  assert.match(paletteSource, /<\/div>\s*<footer v-if="view === 'skills' && manageSkillsLabel"/)

  assert.match(composerSource, /:anchor="rootRef"/)
  assert.match(composerSource, /manageSkillsLabel\?: string/)
  assert.match(composerSource, /@manage-skills="emit\('manageSkills'\)"/)
})

test('AIConversationComposer renders skill tokens cleanly inline with muted icon and no @ prefix', async () => {
  const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  assert.match(composerSource, /chip\.className = 'assistant-composer-chip assistant-composer-chip--skill'/)
  assert.doesNotMatch(composerSource, /chipKind\(part\) === 'skill' \? '@'/)
  assert.match(composerSource, /M12 7v14/)
  assert.match(cssSource, /\.assistant-composer-chip--skill\s*\{/)
  assert.match(cssSource, /\.assistant-composer-chip--skill \.assistant-composer-chip-icon\s*\{/)
})
