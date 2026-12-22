import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'

const here = path.dirname(new URL(import.meta.url).pathname)

test('composer image previews stay clean, avoid nested ARIA controls, and only open gallery when ready', async () => {
  const previewSrc = await readFile(path.join(here, 'AgentKitAttachmentPreview.vue'), 'utf8')
  const composerSrc = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')

  // Outer wrapper remains role="group"; interactive trigger lives on inner __frame with no nested controls.
  assert.match(previewSrc, /canOpenGallery = computed\(\(\) => props\.status === 'ready' && Boolean\(previewURL\.value\) && !previewLoadError\.value\)/)
  assert.match(previewSrc, /role="group"/)
  assert.match(previewSrc, /k-agentkit-attachment-preview__frame--interactive/)
  assert.match(previewSrc, /@error="previewLoadError = true"/)
  assert.match(previewSrc, /@dblclick="onDblClick"/)
  assert.match(previewSrc, /@click="onClick"/)
  assert.match(previewSrc, /@keydown="onKeydown"/)
  assert.doesNotMatch(previewSrc, /k-ai-image-expand/, '48x48 composer tile must stay visually clean')

  // Composer builds draft-only gallery from ready local image files, mounts shared viewer, and closes on scope/submit.
  assert.match(composerSrc, /import ImageGalleryViewer from '\.\.\/portalkit\/ImageGalleryViewer\.vue'/)
  assert.match(composerSrc, /readyComposerGalleryImages/)
  assert.match(composerSrc, /chip\.status === 'ready' && chip\.file !== undefined && assistantAttachmentIsImage\(chip\.file\)/)
  assert.match(composerSrc, /sourceLabel:\s*'Composer draft'/)
  assert.match(composerSrc, /watch\(\(\) => props\.draftScopeKey/)
  assert.match(composerSrc, /watch\(\(\) => props\.submitting/)
  assert.match(composerSrc, /@open="openComposerGallery\(chip\)"/)
  assert.match(composerSrc, /<ImageGalleryViewer/)
})

test('whole-thread gallery wires receipts, markdown images, and AITranscript delegation without nested controls', async () => {
  const receiptsSrc = await readFile(path.join(here, 'AIAttachmentReceipts.vue'), 'utf8')
  const markdownTs = await readFile(path.join(here, 'markdown.ts'), 'utf8')
  const agentMarkdownSrc = await readFile(path.join(here, 'AgentMarkdown.vue'), 'utf8')
  const transcriptSrc = await readFile(path.join(here, 'AITranscript.vue'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const stylesTs = await readFile(path.join(here, 'styles.ts'), 'utf8')

  assert.match(receiptsSrc, /data-k-gallery-ready/)
  assert.match(receiptsSrc, /data-k-gallery-image="user"/)
  assert.match(receiptsSrc, /k-ai-image-expand/)
  assert.match(receiptsSrc, /@error="markPreviewError\(attachment\)"/)
  assert.doesNotMatch(receiptsSrc, /:role="[^"]*\?\s*'button'/, 'receipt wrapper must remain role="group"')

  assert.match(markdownTs, /export function attachMarkdownImages\(/)
  assert.match(markdownTs, /\.agents-trace-commentary, \.agents-trace-reasoning/)
  assert.match(markdownTs, /img\.closest\('a\[href\]'\)/)
  assert.match(markdownTs, /sanitizeGalleryImageURL\(rawSrc\)/)
  assert.match(markdownTs, /createElementNS\(ns, 'svg'\)/)
  assert.doesNotMatch(markdownTs, /frame\.setAttribute\('role',\s*'button'\)/, 'markdown image frame must stay a plain span')
  assert.doesNotMatch(markdownTs, /innerHTML\s*=\s*['"]<svg/)

  assert.match(agentMarkdownSrc, /attachMarkdownImages\(wrapRef\.value, '\.k-ai-markdown img'\)/)

  assert.match(transcriptSrc, /collectTranscriptGalleryItems/)
  assert.match(transcriptSrc, /MutationObserver/)
  assert.match(transcriptSrc, /@dblclick="onDblClick"/)
  assert.match(transcriptSrc, /@click="onClick"/)
  assert.doesNotMatch(transcriptSrc, /@keydown="onKeydown"/, 'expand button provides native keyboard activation')
  assert.match(transcriptSrc, /<ImageGalleryViewer/)

  assert.match(agentUICss, /--railgrid-agent-ui-version:\s*88;/)
  assert.match(stylesTs, /export const AGENT_UI_VERSION = 88\b/)
  assert.match(agentUICss, /\.k-agentkit-attachment-preview--interactive\b/)
  assert.match(agentUICss, /\.k-agentkit-attachment-preview__frame--interactive\b/)
  assert.match(agentUICss, /\.k-ai-attachment-receipt--interactive\b/)
  assert.match(agentUICss, /\.k-ai-markdown-image-frame\b/)
  assert.match(agentUICss, /\.k-ai-image-expand\b/)
})
