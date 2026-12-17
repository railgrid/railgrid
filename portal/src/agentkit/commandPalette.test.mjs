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
const skillsSearch = await loadTS('composerSkillsSearch.ts')
const skillIcons = await loadTS('skillIcons.ts')
const attachmentDrag = await loadTS('attachmentDrag.ts')
const paletteSource = await readFile(path.join(here, 'AICommandPalette.vue'), 'utf8')
const composerSource = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')
const popoverSource = await readFile(path.join(here, '../portalkit/useAnchoredPopover.ts'), 'utf8')

test('assistantSlashToken supports colons, underscores, digits, and hyphens for qualified skills', () => {
  assert.deepEqual(composer.assistantSlashToken('/'), { start: 0, end: 1, query: '' })
  assert.deepEqual(composer.assistantSlashToken('/workspace:build_v2-app'), { start: 0, end: 23, query: 'workspace:build_v2-app' })
  assert.deepEqual(composer.assistantSlashToken('run /system:build'), { start: 4, end: 17, query: 'system:build' })
  assert.equal(composer.consumeAssistantSlashToken('run /system:build'), 'run ')
})

test('resolveSkillVisual maps build-addon, build-app, and railgrid-auth to colorful Railgrid icon and assigns distinct monochrome presets', () => {
  for (const id of ['system:build-addon', 'system:build-app', 'system:railgrid-auth', 'build-app']) {
    assert.deepEqual(skillIcons.resolveSkillVisual({ id, scope: 'system' }), {
      preset: 'railgrid',
      colorful: true,
      badge: 'Railgrid',
      sourceLabel: 'Railgrid · Built-in',
    })
  }
  assert.equal(skillIcons.resolveSkillVisual({ id: 'workspace:automation', scope: 'workspace' }).preset, 'clock')
  assert.equal(skillIcons.resolveSkillVisual({ id: 'workspace:mcp-helper', scope: 'workspace' }).preset, 'wrench')
  assert.equal(skillIcons.resolveSkillVisual({ id: 'workspace:custom', scope: 'workspace' }).preset, 'book')
  assert.equal(skillIcons.resolveSkillVisual({ id: 'workspace:custom', scope: 'workspace', icon: 'rocket' }).preset, 'rocket')
  assert.equal(skillIcons.resolveSkillVisual({ id: 'system:generative-ui', scope: 'system' }).preset, 'layout')
})

test('AICommandPalette supports directSkillsMode, per-skill icons, hover detail card, top popover anchoring, and footer outside listbox', () => {
  assert.match(popoverSource, /placement\?: 'bottom' \| 'top'/)
  assert.match(popoverSource, /matchTriggerWidth\?: boolean/)

  assert.match(paletteSource, /const directSkillsMode = computed\(\(\) => props\.commands\.length > 0 && props\.commands\.every\(\(command\) => command\.id === 'skill' \|\| command\.action === true\)\)/)
  assert.match(paletteSource, /placement: 'top', matchTriggerWidth: true/)
  assert.match(paletteSource, /view\.value = directSkillsMode\.value \? 'skills' : 'commands'/)
  assert.match(paletteSource, /if \(view\.value === 'skills' && directSkillsMode\.value\) return emit\('close'\)/)
  assert.match(paletteSource, /<AISkillIcon :skill="skill" :size="15"/)
  assert.match(paletteSource, /class="k-ai-command-palette-preview"/)
  assert.match(paletteSource, /function updatePreviewPosition\(\)/)
  assert.match(paletteSource, /<\/div>\s*<footer v-if="view === 'skills' && hasSkillCommand && manageSkillsLabel"/)

  assert.match(composerSource, /:anchor="rootRef"/)
  assert.match(composerSource, /manageSkillsLabel\?: string/)
  assert.match(composerSource, /@manage-skills="emit\('manageSkills'\)"/)
})

test('AIConversationComposer uses shared skill icon helper with inline styling and no @ prefix', async () => {
  const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  assert.match(composerSource, /chip\.className = 'assistant-composer-chip assistant-composer-chip--skill'/)
  assert.doesNotMatch(composerSource, /chipKind\(part\) === 'skill' \? '@'/)
  assert.match(composerSource, /createSkillIconSVG\(visual, 14\)/)
  assert.match(cssSource, /\.assistant-composer-chip--skill\s*\{/)
  assert.match(cssSource, /\.k-ai-command-palette-preview\s*\{/)
  assert.match(cssSource, /\.k-ai-skill-icon\s*\{/)
})

test('AIConversationComposer renders a minimal Add Context popover matching the compact menu layout', async () => {
  const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  assert.match(composerSource, /useAnchoredPopover\(\{\s*width:\s*156,\s*gap:\s*6\s*\}\)/)
  assert.match(composerSource, /data-testid="composer-add-menu"/)
  assert.match(composerSource, /class="k-ai-composer__add-heading">Add Context<\/div>/)
  assert.match(composerSource, /data-testid="composer-add-files"[\s\S]*<Paperclip[\s\S]*<span>Files<\/span>/)
  assert.match(composerSource, /data-testid="composer-add-skill"[\s\S]*<SquareSlash[\s\S]*<span>\{\{\s*singleSkillCommand \? 'Skills' : 'Commands'\s*\}\}<\/span>/)
  assert.doesNotMatch(composerSource, /other files are stored/)
  assert.doesNotMatch(composerSource, /k-ai-composer__add-desc/)
  assert.match(cssSource, /\.k-ai-composer__add-menu\s*\{[\s\S]*width:\s*156px;/)
})

test('parseAgentKitActionCommand and unified palette support /btw action commands alongside skills', () => {
  const btwCmd = { id: 'btw', label: 'btw', description: 'Ask a quick question without interrupting the main conversation.', action: true, icon: 'side-question' }
  const skillCmd = { id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' }
  assert.deepEqual(composer.filterAgentKitSlashCommands('btw', [btwCmd, skillCmd]), [btwCmd])
  assert.deepEqual(composer.parseAgentKitActionCommand('/btw why did this fail?', [btwCmd, skillCmd]), {
    id: 'btw',
    argument: 'why did this fail?',
  })
  assert.deepEqual(composer.parseAgentKitActionCommand('/btw', [btwCmd, skillCmd]), {
    id: 'btw',
    argument: '',
  })
  assert.equal(composer.parseAgentKitActionCommand('/build-app foo', [btwCmd, skillCmd]), null)
  assert.match(paletteSource, /@click="chooseCommand\(command\)"/)
  assert.match(paletteSource, /hoveredSkillIndex\.value = null\n\s*const count = optionCount\.value/)
  assert.match(paletteSource, /if \(command\.action\) return commitSelection\(\(\) => emit\('invokeCommand', command\), false\)/)
  assert.match(composerSource, /const effectiveCommands = computed\(\(\) => \(props\.activeRun \? actionCommands\.value : props\.commands\)\)/)
  assert.match(composerSource, /:disabled="disabled \|\| activeRun"/)
  assert.match(composerSource, /@invoke-command="handleInvokeCommand"/)
})

test('attachmentDrag policy preserves drop events for unavailable reasons, suppresses drop highlights, and handles paste fallback', async () => {
  const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const harnessPolicy = {
    blocked: false,
    attachmentsAvailable: false,
    unavailableReason: '  A harness agent cannot receive files or skill packages yet.  ',
  }
  // Browser dropEffect must remain 'copy' when unavailable with a reason so Chrome/Firefox fire the drop event.
  assert.equal(attachmentDrag.fileDragDropEffect(harnessPolicy), 'copy')
  assert.equal(attachmentDrag.shouldHighlightFileDrop(harnessPolicy), false)
  assert.equal(
    attachmentDrag.unavailableAttachmentFeedback(harnessPolicy),
    'A harness agent cannot receive files or skill packages yet.',
  )
  assert.equal(attachmentDrag.unavailableAttachmentFeedback(harnessPolicy, { hasPlainText: true }), '')

  // Without a reason (e.g. home composer) or while blocked, dropEffect stays 'none' and silent.
  assert.equal(attachmentDrag.fileDragDropEffect({ blocked: false, attachmentsAvailable: false, unavailableReason: '   ' }), 'none')
  assert.equal(attachmentDrag.fileDragDropEffect({ blocked: true, attachmentsAvailable: false, unavailableReason: 'nope' }), 'none')
  assert.equal(attachmentDrag.fileDragDropEffect({ blocked: false, attachmentsAvailable: true }), 'copy')
  assert.equal(attachmentDrag.shouldHighlightFileDrop({ blocked: false, attachmentsAvailable: true }), true)
  assert.equal(attachmentDrag.shouldHighlightFileDrop({ blocked: true, attachmentsAvailable: true }), false)
  assert.equal(attachmentDrag.unavailableAttachmentFeedback({ blocked: false, attachmentsAvailable: true, unavailableReason: 'ignored' }), '')
  assert.equal(attachmentDrag.unavailableAttachmentFeedback({ blocked: true, attachmentsAvailable: false, unavailableReason: 'blocked' }), '')

  assert.match(composerSource, /data-testid="composer-add-files-unavailable"/)
  assert.match(composerSource, /:style="attachmentMenuStyle"/)
  assert.doesNotMatch(composerSource, /attachmentMenuPanelStyle/)
  assert.match(composerSource, /shouldHighlightFileDrop\(attachmentDropPolicy\(\)\)/)
  assert.match(composerSource, /fileDragDropEffect\(attachmentDropPolicy\(\)\)/)
  assert.match(composerSource, /unavailableAttachmentFeedback\(/)
  assert.match(cssSource, /\.k-ai-composer__add-menu--note\s*\{/)
  assert.match(cssSource, /\.k-ai-composer__add-unavailable-reason\s*\{/)
})

test('skills are searched by their tags, and #tag is a tag filter', () => {
  const skills = [
    { id: 'system:humanizer', name: 'humanizer', description: 'Rewrite prose', scope: 'system', tags: ['writing'] },
    { id: 'addon:worksuite/worksuite-slides', name: 'worksuite-slides', description: 'Design decks', scope: 'addon', tags: ['slides', 'design'], pinned: true },
    { id: 'workspace:design-notes', name: 'design-notes', description: 'House style', scope: 'workspace' },
  ]
  const ids = query => skillsSearch.filterAssistantSkills(skills, query).map(skill => skill.id)
  assert.deepEqual(ids(''), skills.map(skill => skill.id))
  assert.deepEqual(ids('writing'), ['system:humanizer'])
  assert.deepEqual(ids('design'), ['addon:worksuite/worksuite-slides', 'workspace:design-notes'])
  assert.deepEqual(ids('#design'), ['addon:worksuite/worksuite-slides'])
  assert.deepEqual(ids('#Design decks'), ['addon:worksuite/worksuite-slides'])
  assert.deepEqual(ids('#des'), [])
  assert.deepEqual(skillsSearch.assistantSkillTags(skills), ['design', 'slides', 'writing'])
  assert.equal(skillsSearch.toggleSkillTagQuery('decks', 'design'), 'decks #design')
  assert.equal(skillsSearch.toggleSkillTagQuery('decks #design', 'Design'), 'decks')
  assert.equal(skillsSearch.toggleSkillTagQuery('', 'slides'), '#slides')
})

test('the palette and the catalog list mark a pinned skill and show its tags', async () => {
  assert.match(paletteSource, /v-else-if="skill\.pinned"[^>]*>Pinned</)
  assert.match(paletteSource, /previewSkill\.tags\?\.length/)
  const listSource = await readFile(path.join(here, 'AISkillCatalogList.vue'), 'utf8')
  assert.match(listSource, /skill\.pinned/)
  assert.match(listSource, /aria-label="Filter skills by tag"/)
  assert.match(listSource, /toggleSkillTagQuery\(query, tag\)/)
})
