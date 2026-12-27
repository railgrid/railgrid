import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, reactive, ref } from 'vue'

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

test('resolveSkillVisual maps build-addon, build-app, build-skill, learn, and railgrid-auth to colorful Railgrid icon and assigns distinct monochrome presets', () => {
  for (const id of ['system:build-addon', 'system:build-app', 'system:build-skill', 'system:learn', 'system:railgrid-auth', 'build-app']) {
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

test('attachment strip uses unified 48px tiles, hover preview card, consistent Add Context menu, and removes legacy preview cards', async () => {
  const attachments = await loadTS('composerAttachments.ts')
  assert.equal(attachments.assistantAttachmentTypeLabel('test.txt', 'text/plain'), 'TXT')
  assert.equal(attachments.assistantAttachmentTypeLabel('archive.tar.gz', 'application/gzip'), 'GZ')
  assert.equal(attachments.assistantAttachmentTypeLabel('photo', 'image/png'), 'PNG')
  assert.equal(attachments.assistantAttachmentTypeLabel('blob', 'application/octet-stream'), 'FILE')
  assert.equal(attachments.assistantAttachmentMetaLabel('test.txt', 'text/plain', 12), 'TXT · 12 B')
  assert.equal(attachments.assistantAttachmentMetaLabel('notes.md', 'text/markdown', undefined), 'MD')

  const previewSource = await readFile(path.join(here, 'AgentKitAttachmentPreview.vue'), 'utf8')
  const receiptSource = await readFile(path.join(here, 'AIAttachmentReceipts.vue'), 'utf8')
  const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')

  assert.doesNotMatch(composerSource, /AgentKitAttachmentTextPreview/)
  assert.doesNotMatch(composerSource, /Ready to attach/)
  assert.doesNotMatch(composerSource, /Stored file; contents unavailable for analysis/)
  assert.doesNotMatch(composerSource, /directFilePickerOnly/)
  assert.match(composerSource, /k-ai-composer__chips-wrap/)
  assert.match(composerSource, /k-ai-attachment-dismiss/)
  assert.match(composerSource, /aria-haspopup="menu"/)
  assert.match(composerSource, /:aria-expanded="attachmentMenuOpen"/)
  assert.match(composerSource, /kind:\s*'attachment'/)

  assert.match(previewSource, /k-agentkit-attachment-preview__frame/)
  assert.match(previewSource, /k-ai-attachment-dismiss/)
  assert.doesNotMatch(receiptSource, /Stored file; contents unavailable for analysis/)

  assert.doesNotMatch(cssSource, /k-agentkit-attachment-preview--ready/)
  assert.doesNotMatch(cssSource, /k-ai-composer__file-chip--ready/)
  assert.match(cssSource, /\.k-ai-composer__file-chip\s*\{[\s\S]*height:\s*48px;/)
  assert.match(cssSource, /\.k-agentkit-attachment-preview\s*\{[\s\S]*width:\s*48px;[\s\S]*height:\s*48px;/)
})

test('Add Context trigger always opens the popover when attachmentsAvailable is true and commands is empty (0-agent Home view)', () => {
  const triggerComputedSlice = composerSource.match(
    /const singleSkillCommand = computed\([\s\S]*?const addMenuTriggerLabel = computed\([\s\S]*?\n\}\)/,
  )
  const toggleSlice = composerSource.match(
    /function toggleAttachmentMenu\(\) \{[\s\S]*?\n\}/,
  )
  assert.ok(triggerComputedSlice && toggleSlice, 'expected Add Context trigger computeds and toggleAttachmentMenu in AIConversationComposer.vue')
  assert.doesNotMatch(toggleSlice[0], /openAttachmentPicker/)

  const { outputText } = ts.transpileModule(
    `${triggerComputedSlice[0]}\n${toggleSlice[0]}`,
    { compilerOptions: { target: ts.ScriptTarget.ES2022 } },
  )

  const props = reactive({
    attachmentsAvailable: true,
    attachmentsUnavailableReason: '',
    commands: [],
  })
  const attachmentMenuOpen = ref(false)
  let pickerOpened = 0
  let paletteClosed = 0

  const state = new Function(
    'computed', 'props', 'attachmentMenuOpen', 'attachmentsBlocked', 'closePalette', 'openAttachmentPicker',
    `${outputText}\nreturn { addMenuTriggerTitle, addMenuTriggerLabel, toggleAttachmentMenu }`,
  )(
    computed,
    props,
    attachmentMenuOpen,
    () => false,
    () => { paletteClosed += 1 },
    () => { pickerOpened += 1 },
  )

  // 0-agent Home case: attachments available, no slash commands yet.
  assert.equal(state.addMenuTriggerTitle.value, 'Add context')
  assert.equal(state.addMenuTriggerLabel.value, 'Add context')

  state.toggleAttachmentMenu()
  assert.equal(attachmentMenuOpen.value, true)
  assert.equal(pickerOpened, 0, 'clicking + must open Add Context popover rather than bypassing to file picker')
  assert.equal(paletteClosed, 1)

  state.toggleAttachmentMenu()
  assert.equal(attachmentMenuOpen.value, false)
  assert.equal(pickerOpened, 0)

  // With skill command available, labels reflect files + skill.
  props.commands = [{ id: 'skill', label: 'Skill', description: 'Attach a skill' }]
  assert.equal(state.addMenuTriggerTitle.value, 'Add files or skill')
  assert.equal(state.addMenuTriggerLabel.value, 'Add files or skill')

  // Template renders the Files item inside Add Context when attachmentsAvailable is true even with empty commands.
  assert.match(composerSource, /v-if="attachmentsAvailable \|\| hasUnavailableContextNote \|\| commands\.length"/)
  assert.match(composerSource, /v-if="attachmentsAvailable"[\s\S]*?data-testid="composer-add-files"[\s\S]*?@click="openAttachmentPicker"/)
  assert.match(composerSource, /class="k-agentkit-touch-target k-ai-composer__add-trigger"[\s\S]*?aria-haspopup="menu"[\s\S]*?:aria-expanded="attachmentMenuOpen"[\s\S]*?@click="toggleAttachmentMenu"/)
})

test('expanded text attachment policy allows 10 MiB and common UTF-8 config, data, log, and source formats', async () => {
  const attachments = await loadTS('composerAttachments.ts')
  assert.equal(attachments.MAX_ASSISTANT_TEXT_ATTACHMENT_BYTES, 10 << 20)

  for (const file of [
    { name: 'config.json', type: 'application/json' },
    { name: 'deploy.yaml', type: 'application/yaml' },
    { name: 'main.go', type: '' },
    { name: 'app.ts', type: 'video/mp2t' },
    { name: 'script.py', type: 'application/octet-stream' },
    { name: 'server.log', type: 'text/plain' },
    { name: 'rows.csv', type: 'text/csv' },
    { name: 'Dockerfile', type: '' },
    { name: '.gitignore', type: '' },
  ]) {
    assert.equal(attachments.assistantAttachmentIsText(file), true, `${file.name} should be text`)
    assert.equal(attachments.assistantAttachmentKind(file), 'text', `${file.name} kind should be text`)
  }

  for (const opaque of [
    { name: 'report.pdf', type: 'application/pdf' },
    { name: 'archive.zip', type: 'application/zip' },
  ]) {
    assert.equal(attachments.assistantAttachmentIsText(opaque), false, `${opaque.name} should stay opaque`)
    assert.equal(attachments.assistantAttachmentKind(opaque), 'file', `${opaque.name} kind should be file`)
  }

  assert.equal(attachments.assistantAttachmentContentTypeKind('application/json', 10 << 20), 'text')
  assert.equal(attachments.assistantAttachmentContentTypeKind('application/json', (10 << 20) + 1), 'file')
  assert.equal(attachments.assistantAttachmentContentTypeKind('application/pdf', 1024), 'file')
  assert.equal(attachments.assistantAttachmentContentTypeKind('text/csv', 512), 'text')

  assert.equal(attachments.assistantAttachmentValidationError({ name: 'big.log', type: 'text/plain', size: 2 << 20 }), null)
  assert.match(
    attachments.assistantAttachmentValidationError({ name: 'huge.log', type: 'text/plain', size: 11 << 20 }),
    /10 MiB/,
  )
})

test('inline command chips render inside the composer input and show active badge in palette', async () => {
  const cssSource = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  assert.match(paletteSource, /if \(command\.inline\) return commitSelection\(\(\) => emit\('invokeCommand', command\), true\)/)
  assert.match(paletteSource, /v-if="command\.active"[^>]*>Active</)
  assert.match(paletteSource, /<Terminal v-else-if="command\.icon === 'harness'"/)
  assert.match(paletteSource, /v-else-if="command\.badge"[^>]*>\{\{\s*command\.badge\s*\}\}</)
  assert.match(paletteSource, /data-testid="palette-section-railgrid"/)
  assert.match(paletteSource, /data-testid="palette-section-harness"/)
  assert.match(paletteSource, /directPaletteSections\.skillStartIndex/)
  assert.match(composerSource, /chip\.className = 'assistant-composer-chip assistant-composer-chip--command'/)
  assert.match(composerSource, /chip\.dataset\.commandID = part\.commandID/)
  assert.match(composerSource, /if \(command\.inline\)/)
  assert.match(composerSource, /insertLeadingHarnessCommandChip\(/)
  assert.match(composerSource, /part\.type === 'quote' \|\| part\.type === 'command'/)
  assert.match(cssSource, /\.assistant-composer-chip--command\s*\{/)
  assert.match(cssSource, /\.k-ai-command-palette__section-label--divided\s*\{/)
})

test('buildAgentKitDirectPaletteSections groups Railgrid above Harness, keeps collisions visible with Railgrid first, and hides headers on non-harness agents', () => {
  const planCmd = { id: 'plan', label: 'plan', description: 'Toggle plan mode', action: true, inline: true, icon: 'plan', source: 'railgrid' }
  const btwCmd = { id: 'btw', label: 'btw', description: 'Side question', action: true, icon: 'side-question', source: 'railgrid' }
  const harnessGrill = { id: 'grill-me', label: 'grill-me', description: 'Antigravity interview', action: true, inline: true, icon: 'harness', source: 'harness', group: 'Antigravity', badge: 'Antigravity' }
  const harnessCompact = { id: 'compact', label: 'compact', description: 'Compact context', action: true, inline: true, icon: 'harness', source: 'harness', group: 'Antigravity', badge: 'Antigravity' }
  const allSkills = [
    { id: 'workspace:deploy', name: 'deploy', description: 'Deploy service', scope: 'workspace', enabled: true },
    { id: 'system:grill-me', name: 'grill-me', description: 'Built-in interview', scope: 'system', enabled: true },
  ]

  // Non-harness agent: no section headers rendered.
  const modelAll = composer.buildAgentKitDirectPaletteSections([planCmd, btwCmd], [planCmd, btwCmd], allSkills)
  assert.equal(modelAll.hasHarnessCommands, false)
  assert.equal(modelAll.showRailgridHeader, false)
  assert.equal(modelAll.showHarnessHeader, false)
  assert.equal(modelAll.skillStartIndex, 2)
  assert.deepEqual(
    modelAll.entries.map((entry) => (entry.kind === 'command' ? `cmd:${entry.command.id}` : `skill:${entry.skill.id}`)),
    ['cmd:plan', 'cmd:btw', 'skill:workspace:deploy', 'skill:system:grill-me'],
  )

  // Harness agent with unfiltered list: Railgrid section (UI commands + skills) above Antigravity section.
  const allAction = [planCmd, btwCmd, harnessGrill, harnessCompact]
  const harnessAll = composer.buildAgentKitDirectPaletteSections(allAction, allAction, allSkills)
  assert.equal(harnessAll.hasHarnessCommands, true)
  assert.equal(harnessAll.harnessLabel, 'Antigravity')
  assert.equal(harnessAll.showRailgridHeader, true)
  assert.equal(harnessAll.showHarnessHeader, true)
  assert.equal(harnessAll.skillStartIndex, 2)
  assert.equal(harnessAll.harnessStartIndex, 4)
  assert.deepEqual(
    harnessAll.entries.map((entry) => `${entry.section}:${entry.kind}:${entry.kind === 'command' ? entry.command.id : entry.skill.id}`),
    [
      'railgrid:command:plan',
      'railgrid:command:btw',
      'railgrid:skill:workspace:deploy',
      'railgrid:skill:system:grill-me',
      'harness:command:grill-me',
      'harness:command:compact',
    ],
  )

  // Collision query ("grill-me"): both stay visible, Railgrid skill is index 0 (default Enter match), Antigravity command is index 1.
  const grillFilteredCmds = composer.filterAgentKitSlashCommands('grill-me', allAction)
  const grillFilteredSkills = skillsSearch.filterAssistantSkills(allSkills, 'grill-me')
  const grillSections = composer.buildAgentKitDirectPaletteSections(allAction, grillFilteredCmds, grillFilteredSkills)
  assert.equal(grillSections.showRailgridHeader, true)
  assert.equal(grillSections.showHarnessHeader, true)
  assert.equal(grillSections.skillStartIndex, 0)
  assert.equal(grillSections.harnessStartIndex, 1)
  assert.deepEqual(
    grillSections.entries.map((entry) => `${entry.section}:${entry.kind}:${entry.kind === 'command' ? entry.command.id : entry.skill.id}`),
    ['railgrid:skill:system:grill-me', 'harness:command:grill-me'],
  )

  // Harness-only query ("compact"): only Antigravity header shown.
  const compactFilteredCmds = composer.filterAgentKitSlashCommands('compact', allAction)
  const compactFilteredSkills = skillsSearch.filterAssistantSkills(allSkills, 'compact')
  const compactSections = composer.buildAgentKitDirectPaletteSections(allAction, compactFilteredCmds, compactFilteredSkills)
  assert.equal(compactSections.showRailgridHeader, false)
  assert.equal(compactSections.showHarnessHeader, true)
  assert.deepEqual(
    compactSections.entries.map((entry) => `${entry.section}:${entry.kind}:${entry.kind === 'command' ? entry.command.id : entry.skill.id}`),
    ['harness:command:compact'],
  )
})

test('parseAgentKitActionCommand skips inline commands by default and sanitizeAgentKitCommandPart validates/normalizes parts', () => {
  const planCmd = { id: 'plan', label: 'plan', description: 'Toggle plan mode', action: true, inline: true, icon: 'plan', source: 'railgrid' }
  const btwCmd = { id: 'btw', label: 'btw', description: 'Side question', action: true, icon: 'side-question', source: 'railgrid' }
  const harnessCmd = { id: 'grill-me', label: 'grill-me', description: 'Interview', action: true, inline: true, icon: 'harness', source: 'harness' }
  const all = [planCmd, btwCmd, harnessCmd]

  assert.deepEqual(composer.parseAgentKitActionCommand('/btw quick check', all), { id: 'btw', argument: 'quick check' })
  assert.equal(composer.parseAgentKitActionCommand('/grill-me design auth', all), null)
  assert.equal(composer.parseAgentKitActionCommand('/plan design auth', all), null)
  assert.deepEqual(composer.parseAgentKitActionCommand('/plan design auth', all, { includeInline: true }), { id: 'plan', argument: 'design auth' })

  assert.equal('applyInlineCommandPart' in composer, false)
  assert.deepEqual(
    composer.sanitizeAgentKitCommandPart({ type: 'command', commandID: ' /grill-me ', label: ` ${'x'.repeat(80)} ` }),
    { type: 'command', commandID: 'grill-me', label: 'x'.repeat(64) },
  )
  assert.equal(composer.sanitizeAgentKitCommandPart({ type: 'command', commandID: '/plan', label: 'plan' }), null)
  assert.deepEqual(
    composer.sanitizeAgentKitCommandPart({ type: 'command', commandID: '/plan', label: 'plan' }, { allowPlan: true }),
    { type: 'command', commandID: 'plan', label: 'plan' },
  )
  assert.equal(composer.sanitizeAgentKitCommandPart({ type: 'command', commandID: '///' }), null)
  assert.equal(composer.sanitizeAgentKitCommandPart({ type: 'command', commandID: 'bad cmd' }), null)
  assert.equal(composer.sanitizeAgentKitCommandPart({ type: 'text', text: 'nope' }), null)
})

test('normalizeAgentKitCommandID strips leading slashes, rejects invalid/overlong IDs, and identifies /plan', () => {
  assert.equal(composer.normalizeAgentKitCommandID(' grill-me '), 'grill-me')
  assert.equal(composer.normalizeAgentKitCommandID('///grill-me'), 'grill-me')
  assert.equal(composer.normalizeAgentKitCommandID('/plan'), 'plan')
  assert.equal(composer.isPlanCommandID('/plan'), true)
  assert.equal(composer.isPlanCommandID('///PLAN'), true)
  assert.equal(composer.normalizeAgentKitCommandID('///'), '')
  assert.equal(composer.normalizeAgentKitCommandID('   '), '')
  assert.equal(composer.normalizeAgentKitCommandID('bad cmd'), '')
  assert.equal(composer.normalizeAgentKitCommandID('bad\ncmd'), '')
  assert.equal(composer.normalizeAgentKitCommandID('bad\u0000cmd'), '')
  assert.equal(composer.normalizeAgentKitCommandID('a'.repeat(64)), 'a'.repeat(64))
  assert.equal(composer.normalizeAgentKitCommandID('a'.repeat(65)), '')
  assert.equal(composer.normalizeAgentKitCommandID(null), '')
})

test('planLeadingHarnessCommandInsert never produces inverted ranges and keeps single spaces between /plan, harness chip, and text', () => {
  const applyPlan = (visibleText, chipText, plan) => {
    assert.ok(plan.replaceStart <= plan.replaceEnd, `inverted range: ${plan.replaceStart} > ${plan.replaceEnd}`)
    const inserted = `${plan.needsLeadingSpace ? ' ' : ''}${chipText}${plan.needsTrailingSpace ? ' ' : ''}`
    return visibleText.slice(0, plan.replaceStart) + inserted + visibleText.slice(plan.replaceEnd)
  }

  // Scenario: [/plan] world -> user types /com after [/plan]  -> deleting /com at 6..10 leaves "/plan  world" (removedTokenStart=6).
  const betweenPlanAndText = composer.planLeadingHarnessCommandInsert({
    visibleText: '/plan  world',
    planEndOffset: 5,
    removedTokenStart: 6,
    chipLength: '/compact'.length,
  })
  assert.equal(betweenPlanAndText.replaceStart, 6)
  assert.equal(betweenPlanAndText.replaceEnd, 7)
  assert.equal(applyPlan('/plan  world', '/compact', betweenPlanAndText), '/plan /compact world')
  assert.equal(betweenPlanAndText.nextCaret, '/plan /compact '.length)

  // Scenario: [/plan]/com world (no space before /com) -> deleting /com at 5..9 leaves "/plan world" (removedTokenStart=5).
  const tightPlanAndText = composer.planLeadingHarnessCommandInsert({
    visibleText: '/plan world',
    planEndOffset: 5,
    removedTokenStart: 5,
    chipLength: '/compact'.length,
  })
  assert.equal(applyPlan('/plan world', '/compact', tightPlanAndText), '/plan /compact world')
  assert.equal(tightPlanAndText.nextCaret, '/plan /compact '.length)

  // Scenario: [/plan]/com (nothing after, no space) -> adds both leading and trailing single spaces.
  const bareAfterTightPlan = composer.planLeadingHarnessCommandInsert({
    visibleText: '/plan',
    planEndOffset: 5,
    removedTokenStart: 5,
    chipLength: '/compact'.length,
  })
  assert.equal(applyPlan('/plan', '/compact', bareAfterTightPlan), '/plan /compact ')
  assert.equal(bareAfterTightPlan.nextCaret, '/plan /compact '.length)

  // Scenario: [/plan] check auth /com -> deleting /com at 17..21 leaves "/plan check auth " (removedTokenStart=17).
  const trailingSlashAfterPlan = composer.planLeadingHarnessCommandInsert({
    visibleText: '/plan check auth ',
    planEndOffset: 5,
    removedTokenStart: 17,
    chipLength: '/compact'.length,
  })
  assert.equal(applyPlan('/plan check auth ', '/compact', trailingSlashAfterPlan), '/plan /compact check auth ')
  assert.equal(trailingSlashAfterPlan.nextCaret, '/plan /compact check auth '.length)

  // Scenario: /com world (no /plan) -> deleting /com at 0..4 leaves " world" (removedTokenStart=0).
  const leadingNoPlan = composer.planLeadingHarnessCommandInsert({
    visibleText: ' world',
    planEndOffset: 0,
    removedTokenStart: 0,
    chipLength: '/compact'.length,
  })
  assert.equal(applyPlan(' world', '/compact', leadingNoPlan), '/compact world')
  assert.equal(leadingNoPlan.nextCaret, '/compact '.length)

  assert.match(composerSource, /planLeadingHarnessCommandInsert\(/)
  assert.match(composerSource, /if \(start > end\) return null/)
  assert.match(composerSource, /if \(start > end\) return false/)
  assert.match(composerSource, /const to = start === end \? from : boundaryAt\(end, true\)/)
})

test('rangeForOffsets collapses zero-length ranges so leading non-plan chips are preserved on leading harness command insert', () => {
  const sliceMatch = composerSource.match(
    /interface Segment \{[\s\S]*?(?=\nfunction setCaretOffset)/,
  )
  const rangeMatch = composerSource.match(
    /function rangeForOffsets\(start: number, end: number\): Range \| null \{[\s\S]*?\n\}/,
  )
  assert.ok(sliceMatch && rangeMatch, 'expected Segment/boundaryAt and rangeForOffsets in AIConversationComposer.vue')

  const { outputText } = ts.transpileModule(
    `${sliceMatch[0]}\n${rangeMatch[0]}`,
    { compilerOptions: { target: ts.ScriptTarget.ES2022 } },
  )

  class FakeNode {
    constructor(nodeType, nodeName, textContent = '') {
      this.nodeType = nodeType
      this.nodeName = nodeName
      this.textContent = textContent
      this.parentNode = null
      this.childNodes = []
    }
    get lastChild() {
      return this.childNodes[this.childNodes.length - 1] ?? null
    }
    append(...nodes) {
      for (const n of nodes) {
        n.parentNode = this
        this.childNodes.push(n)
      }
    }
  }
  class FakeElement extends FakeNode {
    constructor(tagName, dataset = {}, textContent = '') {
      super(1, tagName.toUpperCase(), textContent)
      this.dataset = dataset
    }
  }
  const makeText = text => new FakeNode(3, '#text', text)
  const fakeDocument = {
    createTextNode: makeText,
    createRange() {
      const range = {
        startContainer: null,
        startOffset: 0,
        endContainer: null,
        endOffset: 0,
        get collapsed() {
          return this.startContainer === this.endContainer && this.startOffset === this.endOffset
        },
        setStart(node, offset) {
          this.startContainer = node
          this.startOffset = offset
        },
        setEnd(node, offset) {
          this.endContainer = node
          this.endOffset = offset
        },
        deleteContents() {
          if (this.collapsed) return
          if (this.startContainer === this.endContainer && this.startContainer.nodeType === 1) {
            this.startContainer.childNodes.splice(this.startOffset, this.endOffset - this.startOffset)
            this.endOffset = this.startOffset
          }
        },
        insertNode(nodes) {
          const list = Array.isArray(nodes) ? nodes : [nodes]
          if (this.startContainer.nodeType === 1) {
            for (const n of list) n.parentNode = this.startContainer
            this.startContainer.childNodes.splice(this.startOffset, 0, ...list)
          }
        },
      }
      return range
    },
  }

  // Composer starts with a leading skill chip: [skill:deploy] + " check auth "
  const editor = new FakeElement('div')
  const skillChip = new FakeElement('span', { assistantChip: 'skill', skillID: 'workspace:deploy' }, 'deploy')
  const trailingText = makeText(' check auth ')
  editor.append(skillChip, trailingText)

  const helpers = new Function(
    'editorRef', 'Node', 'HTMLElement', 'document',
    `${outputText}\nreturn { visibleTextFromDOM, rangeForOffsets }`,
  )({ value: editor }, { TEXT_NODE: 3 }, FakeElement, fakeDocument)

  const plan = composer.planLeadingHarnessCommandInsert({
    visibleText: helpers.visibleTextFromDOM(),
    planEndOffset: 0,
    removedTokenStart: 'deploy check auth '.length,
    chipLength: '/compact'.length,
  })
  assert.equal(plan.replaceStart, 0)
  assert.equal(plan.replaceEnd, 0)
  assert.equal(plan.needsLeadingSpace, false)
  assert.equal(plan.needsTrailingSpace, true)

  const range = helpers.rangeForOffsets(plan.replaceStart, plan.replaceEnd)
  assert.ok(range)
  assert.equal(range.collapsed, true, 'rangeForOffsets(0, 0) must be collapsed so it never spans a leading chip')
  assert.equal(range.startContainer, editor)
  assert.equal(range.startOffset, 0)
  assert.equal(range.endContainer, editor)
  assert.equal(range.endOffset, 0)

  range.deleteContents()
  const cmdChip = new FakeElement('span', { assistantChip: 'command', commandID: 'compact' }, '/compact')
  range.insertNode([cmdChip, makeText(' ')])

  assert.equal(editor.childNodes.includes(skillChip), true, 'leading skill chip must be preserved')
  assert.equal(helpers.visibleTextFromDOM(), '/compact deploy check auth ')
  assert.equal(plan.nextCaret, '/compact deploy check auth '.length)
})

test('insertLeadingHarnessCommandChip DOM path inserts, replaces, skips same-command re-select, and keeps /plan independent', () => {
  const segSlice = composerSource.match(/interface Segment \{[\s\S]*?(?=\nfunction partsFromDOM)/)
  const boundarySlice = composerSource.match(/function boundaryAt\(offset: number, preferAfter = false\)[\s\S]*?(?=\nfunction setCaretOffset)/)
  const rangeSlice = composerSource.match(/function rangeForOffsets\(start: number, end: number\): Range \| null \{[\s\S]*?(?=\nfunction closePalette)/)
  const insertSlice = composerSource.match(/function leadingPlanEndOffset\(\): number \{[\s\S]*?(?=\nfunction handleInvokeCommand)/)
  assert.ok(segSlice && boundarySlice && rangeSlice && insertSlice, 'expected DOM helper slices in AIConversationComposer.vue')

  const { outputText } = ts.transpileModule(
    `${segSlice[0]}\n${boundarySlice[0]}\n${rangeSlice[0]}\n${insertSlice[0]}`,
    { compilerOptions: { target: ts.ScriptTarget.ES2022 } },
  )

  class FakeNode {
    constructor(nodeType, nodeName, textContent = '') {
      this.nodeType = nodeType
      this.nodeName = nodeName
      this.textContent = textContent
      this.parentNode = null
      this.childNodes = []
    }
    get lastChild() {
      return this.childNodes[this.childNodes.length - 1] ?? null
    }
    append(...nodes) {
      for (const raw of nodes) {
        const list = raw?.nodeType === 11 ? [...raw.childNodes] : [raw]
        for (const n of list) {
          n.parentNode = this
          this.childNodes.push(n)
        }
      }
    }
    remove() {
      if (!this.parentNode) return
      const idx = this.parentNode.childNodes.indexOf(this)
      if (idx >= 0) this.parentNode.childNodes.splice(idx, 1)
      this.parentNode = null
    }
    replaceWith(node) {
      if (!this.parentNode) return
      const parent = this.parentNode
      const idx = parent.childNodes.indexOf(this)
      if (idx < 0) return
      node.parentNode = parent
      parent.childNodes.splice(idx, 1, node)
      this.parentNode = null
    }
    after(...nodes) {
      if (!this.parentNode) return
      const parent = this.parentNode
      const idx = parent.childNodes.indexOf(this)
      if (idx < 0) return
      for (const n of nodes) n.parentNode = parent
      parent.childNodes.splice(idx + 1, 0, ...nodes)
    }
  }
  class FakeElement extends FakeNode {
    constructor(tagName, dataset = {}, textContent = '') {
      super(1, tagName.toUpperCase(), textContent)
      this.dataset = dataset
    }
    querySelectorAll(selector) {
      if (selector !== '[data-assistant-chip="command"]') return []
      return this.childNodes.filter(n => n instanceof FakeElement && n.dataset.assistantChip === 'command')
    }
  }
  const makeText = text => new FakeNode(3, '#text', text)
  const makeFragment = () => new FakeNode(11, '#document-fragment', '')
  const fakeDocument = {
    createTextNode: makeText,
    createDocumentFragment: makeFragment,
    createRange() {
      const range = {
        startContainer: null,
        startOffset: 0,
        endContainer: null,
        endOffset: 0,
        get collapsed() {
          return this.startContainer === this.endContainer && this.startOffset === this.endOffset
        },
        setStart(node, offset) {
          this.startContainer = node
          this.startOffset = offset
        },
        setEnd(node, offset) {
          this.endContainer = node
          this.endOffset = offset
        },
        deleteContents() {
          if (this.collapsed) return
          if (this.startContainer === this.endContainer) {
            if (this.startContainer.nodeType === 3) {
              const t = this.startContainer.textContent
              this.startContainer.textContent = t.slice(0, this.startOffset) + t.slice(this.endOffset)
              this.endOffset = this.startOffset
            } else if (this.startContainer.nodeType === 1) {
              this.startContainer.childNodes.splice(this.startOffset, this.endOffset - this.startOffset)
              this.endOffset = this.startOffset
            }
            return
          }
          if (this.startContainer.nodeType === 3 && this.endContainer.nodeType === 3 && this.startContainer.parentNode === this.endContainer.parentNode) {
            const parent = this.startContainer.parentNode
            const startIdx = parent.childNodes.indexOf(this.startContainer)
            const endIdx = parent.childNodes.indexOf(this.endContainer)
            this.startContainer.textContent = this.startContainer.textContent.slice(0, this.startOffset)
            this.endContainer.textContent = this.endContainer.textContent.slice(this.endOffset)
            if (endIdx > startIdx + 1) parent.childNodes.splice(startIdx + 1, endIdx - startIdx - 1)
            this.endContainer = this.startContainer
            this.endOffset = this.startOffset
          }
        },
        insertNode(node) {
          const items = node.nodeType === 11 ? [...node.childNodes] : [node]
          if (this.startContainer.nodeType === 1) {
            for (const item of items) item.parentNode = this.startContainer
            this.startContainer.childNodes.splice(this.startOffset, 0, ...items)
            return
          }
          if (this.startContainer.nodeType === 3 && this.startContainer.parentNode) {
            const parent = this.startContainer.parentNode
            const idx = parent.childNodes.indexOf(this.startContainer)
            const before = this.startContainer.textContent.slice(0, this.startOffset)
            const after = this.startContainer.textContent.slice(this.startOffset)
            const replacement = []
            if (before) replacement.push(makeText(before))
            replacement.push(...items)
            if (after) replacement.push(makeText(after))
            for (const item of replacement) item.parentNode = parent
            parent.childNodes.splice(idx, 1, ...replacement)
          }
        },
      }
      return range
    },
  }

  function createHarnessDOM(initialNodes) {
    const editor = new FakeElement('div')
    editor.append(...initialNodes)
    let caret = 0
    const slashTokenRef = { value: null }
    let emitCount = 0
    let closeCount = 0
    const createChip = part => new FakeElement(
      'span',
      { assistantChip: 'command', commandID: part.commandID, ...(part.label ? { commandLabel: part.label } : {}) },
      `/${part.label || part.commandID}`,
    )
    const helpers = new Function(
      'editorRef', 'slashTokenRef', 'Node', 'HTMLElement', 'document',
      'isPlanCommandID', 'normalizeAgentKitCommandID', 'planLeadingHarnessCommandInsert',
      'createChip', 'setCaretOffset', 'caretOffset', 'saveSelection', 'emitState', 'closePalette',
      `${outputText}\nreturn { visibleTextFromDOM, insertLeadingHarnessCommandChip }`,
    )(
      { value: editor },
      slashTokenRef,
      { TEXT_NODE: 3 },
      FakeElement,
      fakeDocument,
      composer.isPlanCommandID,
      composer.normalizeAgentKitCommandID,
      composer.planLeadingHarnessCommandInsert,
      createChip,
      offset => { caret = offset },
      () => caret,
      () => {},
      () => { emitCount++ },
      () => { closeCount++ },
    )
    const commandIDs = () => editor.querySelectorAll('[data-assistant-chip="command"]').map(el => el.dataset.commandID)
    return {
      editor,
      slashTokenRef,
      getCaret: () => caret,
      getEmitCount: () => emitCount,
      getCloseCount: () => closeCount,
      commandIDs,
      ...helpers,
    }
  }

  // 1. Insert leading harness command before existing prose (no slash token).
  const dom = createHarnessDOM([makeText('design auth')])
  dom.insertLeadingHarnessCommandChip({ id: 'grill-me', label: 'grill-me', description: 'Interview', action: true, inline: true })
  assert.deepEqual(dom.commandIDs(), ['grill-me'])
  assert.equal(dom.visibleTextFromDOM(), '/grill-me design auth')
  assert.equal(dom.getCaret(), '/grill-me '.length)

  // 2. Selecting a second harness command replaces the first (never stacks) and consumes its slash token.
  dom.editor.append(makeText(' /com'))
  const tokenStart = dom.visibleTextFromDOM().indexOf('/com')
  dom.slashTokenRef.value = { start: tokenStart, end: tokenStart + 4, query: 'com' }
  dom.insertLeadingHarnessCommandChip({ id: 'compact', label: 'compact', description: 'Compact', action: true, inline: true })
  assert.deepEqual(dom.commandIDs(), ['compact'])
  assert.equal(dom.visibleTextFromDOM(), '/compact design auth ')
  assert.equal(dom.getCaret(), '/compact design auth '.length)

  // 3. Re-selecting the same harness command consumes its slash token without duplicating or replacing the chip.
  const existingChip = dom.editor.querySelectorAll('[data-assistant-chip="command"]')[0]
  dom.editor.append(makeText('/com'))
  const sameStart = dom.visibleTextFromDOM().lastIndexOf('/com')
  dom.slashTokenRef.value = { start: sameStart, end: sameStart + 4, query: 'com' }
  dom.insertLeadingHarnessCommandChip({ id: 'compact', label: 'compact', description: 'Compact', action: true, inline: true })
  assert.deepEqual(dom.commandIDs(), ['compact'])
  assert.equal(dom.editor.querySelectorAll('[data-assistant-chip="command"]')[0], existingChip)
  assert.equal(dom.visibleTextFromDOM(), '/compact design auth ')

  // 4. /plan stays independent when inserting and then replacing a harness command chip.
  const planChip = new FakeElement('span', { assistantChip: 'command', commandID: 'plan', commandLabel: 'plan' }, '/plan')
  const withPlan = createHarnessDOM([planChip, makeText(' check auth')])
  withPlan.insertLeadingHarnessCommandChip({ id: 'grill-me', label: 'grill-me', description: 'Interview', action: true, inline: true })
  assert.deepEqual(withPlan.commandIDs(), ['plan', 'grill-me'])
  assert.equal(withPlan.visibleTextFromDOM(), '/plan /grill-me check auth')
  assert.equal(withPlan.getCaret(), '/plan /grill-me '.length)

  withPlan.slashTokenRef.value = null
  withPlan.insertLeadingHarnessCommandChip({ id: 'review', label: 'review', description: 'Review', action: true, inline: true })
  assert.deepEqual(withPlan.commandIDs(), ['plan', 'review'])
  assert.equal(withPlan.editor.querySelectorAll('[data-assistant-chip="command"]')[0], planChip)
  assert.equal(withPlan.visibleTextFromDOM(), '/plan /review check auth')
})
