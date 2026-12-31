<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import {
  AlertCircle,
  Check,
  ChevronDown,
  ChevronUp,
  ClipboardType,
  Copy,
  Download,
  FileCode2,
  FileText,
  Hash,
  Loader2,
  RotateCcw,
  Search,
  WrapText,
  X,
} from 'lucide-vue-next'
import Tabs from '../portalkit/Tabs.vue'
import type { AgentKitAttachmentReceipt } from './composer'
import { assistantAttachmentSizeLabel } from './composerAttachments'
import { attachCodeCopy, sanitizedDocumentMarkdown } from './markdown'
import { createRichMarkdownHydrator } from './richMarkdown'
import { ensureAgentUIStyles } from './styles'
import {
  attachmentDisplayLabel,
  findMarkdownHeadingByAnchor,
  findTextMatches,
  formatAttachmentReaderStats,
  isMarkdownTextAttachment,
  isMonospaceTextAttachment,
  isPastedTextAttachment,
  MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES,
  MAX_TEXT_ATTACHMENT_READER_BYTES,
  saveBlobAsDownload,
  splitLineByMatches,
  splitTextAttachmentLines,
  summarizeTextAttachment,
} from './textAttachment'
import { copyTextToClipboard } from '../portalkit/clipboard'

ensureAgentUIStyles()

const props = withDefaults(defineProps<{
  receipt: AgentKitAttachmentReceipt
  loadAttachment: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  variant?: 'workbench' | 'modal'
}>(), {
  variant: 'workbench',
})

const emit = defineEmits<{
  close: []
}>()

const panelId = `${useId()}-panel`
const viewModeTabs = [
  { id: 'formatted', label: 'Formatted', controls: panelId },
  { id: 'raw', label: 'Raw', controls: panelId },
] as const

const loading = ref(true)
const error = ref('')
const textContent = ref('')
const loadedBlob = ref<Blob | null>(null)
const truncatedToLimit = ref(false)
const query = ref('')
const effectiveQuery = ref('')
const showLines = ref(isMonospaceTextAttachment(props.receipt.filename, props.receipt.contentType))
const softWrap = ref(!isMonospaceTextAttachment(props.receipt.filename, props.receipt.contentType))
const viewMode = ref<'formatted' | 'raw'>(isMarkdownTextAttachment(props.receipt.filename, props.receipt.contentType) ? 'formatted' : 'raw')
const activeMatchIndex = ref(0)
const copying = ref(false)
const copied = ref(false)
const downloading = ref(false)
const downloaded = ref(false)
const actionError = ref('')
const bodyRef = ref<HTMLElement | null>(null)
const markdownRef = ref<HTMLElement | null>(null)
const richMarkdownHydrator = createRichMarkdownHydrator()

let loadController: AbortController | null = null
let copyController: AbortController | null = null
let downloadController: AbortController | null = null
let copyResetTimer: ReturnType<typeof setTimeout> | undefined
let downloadResetTimer: ReturnType<typeof setTimeout> | undefined
let queryDebounceTimer: ReturnType<typeof setTimeout> | undefined
let unmounted = false

const isPaste = computed(() => isPastedTextAttachment(props.receipt))
const isMarkdown = computed(() => isMarkdownTextAttachment(props.receipt.filename, props.receipt.contentType))
const isFormattedMarkdown = computed(() => isMarkdown.value && viewMode.value === 'formatted')
const isMono = computed(() => isMonospaceTextAttachment(props.receipt.filename, props.receipt.contentType))
const displayTitle = computed(() => attachmentDisplayLabel(props.receipt))
const renderedMarkdown = computed(() => (isMarkdown.value && textContent.value ? sanitizedDocumentMarkdown(textContent.value) : ''))

function selectViewMode(id: string): void {
  viewMode.value = id === 'raw' ? 'raw' : 'formatted'
}

function syncMarkdownEnhancements(): void {
  if (unmounted || !isFormattedMarkdown.value || !markdownRef.value) return
  attachCodeCopy(markdownRef.value, '.k-ai-markdown pre')
  richMarkdownHydrator.sync(markdownRef.value)
}

function onMarkdownClick(event: MouseEvent): void {
  const anchor = event.target instanceof Element
    ? event.target.closest<HTMLAnchorElement>('a[href]')
    : null
  if (!anchor) return
  const href = (anchor.getAttribute('href') || '').trim()
  if (!href.startsWith('#')) return
  event.preventDefault()
  if (!markdownRef.value) return
  const headings = Array.from(markdownRef.value.querySelectorAll<HTMLElement>('h1, h2, h3, h4, h5, h6'))
  const idx = findMarkdownHeadingByAnchor(headings.map(heading => heading.textContent ?? ''), href)
  if (idx >= 0) {
    headings[idx].scrollIntoView?.({ block: 'start' })
  }
}

const iconComponent = computed(() => {
  if (isPaste.value) return ClipboardType
  if (isMono.value) return FileCode2
  return FileText
})

const lines = computed(() => splitTextAttachmentLines(textContent.value))

const summary = computed(() => summarizeTextAttachment(textContent.value))

const statsLabel = computed(() => {
  if (loading.value || error.value) return assistantAttachmentSizeLabel(props.receipt.sizeBytes)
  if (truncatedToLimit.value) {
    return formatAttachmentReaderStats(props.receipt.sizeBytes)
  }
  return formatAttachmentReaderStats(props.receipt.sizeBytes, summary.value.lineCount, summary.value.wordCount)
})

const matchResult = computed(() => findTextMatches(lines.value, effectiveQuery.value, MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES))

const matchCountLabel = computed(() => {
  if (!effectiveQuery.value.trim()) return ''
  const total = matchResult.value.matches.length
  if (total === 0) return '0 / 0'
  const suffix = matchResult.value.capped ? '+' : ''
  return `${activeMatchIndex.value + 1} / ${total}${suffix}`
})

const lineMatchOffsets = computed(() => {
  const offsets = new Map<number, number>()
  const matches = matchResult.value.matches
  for (let i = 0; i < matches.length; i++) {
    const lineIndex = matches[i].lineIndex
    if (!offsets.has(lineIndex)) offsets.set(lineIndex, i)
  }
  return offsets
})

interface RenderedSegment {
  text: string
  match: boolean
  matchIndex: number
}

function segmentsForLine(line: string, lineIndex: number): RenderedSegment[] {
  const q = effectiveQuery.value.trim()
  if (!q) return [{ text: line || ' ', match: false, matchIndex: -1 }]
  const startOffset = lineMatchOffsets.value.get(lineIndex)
  if (startOffset === undefined) {
    return [{ text: line || ' ', match: false, matchIndex: -1 }]
  }
  const raw = splitLineByMatches(line, q)
  let cursor = startOffset
  return raw.map((seg) => {
    if (!seg.match) return { text: seg.text, match: false, matchIndex: -1 }
    const idx = cursor++
    if (idx >= MAX_TEXT_ATTACHMENT_HIGHLIGHT_MATCHES) {
      return { text: seg.text, match: false, matchIndex: -1 }
    }
    return { text: seg.text, match: true, matchIndex: idx }
  })
}

function lineHasMatch(lineIndex: number): boolean {
  return lineMatchOffsets.value.has(lineIndex)
}

function scrollActiveMatchIntoView(): void {
  if (isFormattedMarkdown.value) return
  void nextTick(() => {
    const root = bodyRef.value
    if (!root) return
    const target = root.querySelector<HTMLElement>('.k-ai-text-reader__match.is-current')
    if (target && typeof target.scrollIntoView === 'function') {
      target.scrollIntoView({ block: 'nearest' })
    }
  })
}

function stepMatch(delta: number): void {
  const total = matchResult.value.matches.length
  if (!total) return
  activeMatchIndex.value = (activeMatchIndex.value + delta + total) % total
  scrollActiveMatchIntoView()
}

function flushQuery(): void {
  if (queryDebounceTimer) {
    clearTimeout(queryDebounceTimer)
    queryDebounceTimer = undefined
  }
  if (effectiveQuery.value !== query.value) {
    effectiveQuery.value = query.value
    activeMatchIndex.value = 0
  }
}

function onSearchKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter') {
    event.preventDefault()
    if (effectiveQuery.value !== query.value) {
      flushQuery()
      scrollActiveMatchIntoView()
      return
    }
    stepMatch(event.shiftKey ? -1 : 1)
  }
}

function clearTimers(): void {
  if (copyResetTimer) {
    clearTimeout(copyResetTimer)
    copyResetTimer = undefined
  }
  if (downloadResetTimer) {
    clearTimeout(downloadResetTimer)
    downloadResetTimer = undefined
  }
  if (queryDebounceTimer) {
    clearTimeout(queryDebounceTimer)
    queryDebounceTimer = undefined
  }
}

async function fetchContent(): Promise<void> {
  loadController?.abort()
  const controller = new AbortController()
  loadController = controller
  loading.value = true
  error.value = ''
  actionError.value = ''
  textContent.value = ''
  loadedBlob.value = null
  truncatedToLimit.value = false
  try {
    const blob = await props.loadAttachment(props.receipt, controller.signal)
    if (loadController !== controller || controller.signal.aborted) return
    loadedBlob.value = blob
    const isOverLimit = blob.size > MAX_TEXT_ATTACHMENT_READER_BYTES
    truncatedToLimit.value = isOverLimit
    const slice = isOverLimit ? blob.slice(0, MAX_TEXT_ATTACHMENT_READER_BYTES) : blob
    const decoded = await slice.text()
    if (loadController !== controller || controller.signal.aborted) return
    textContent.value = decoded
  } catch (err) {
    if (controller.signal.aborted || loadController !== controller) return
    error.value = err instanceof Error && err.message ? err.message : 'Could not load attachment.'
  } finally {
    if (loadController === controller) {
      loadController = null
      loading.value = false
    }
  }
}

async function copyAll(): Promise<void> {
  if (copying.value || (!textContent.value && !loadedBlob.value)) return
  copyController?.abort()
  const controller = new AbortController()
  copyController = controller
  copying.value = true
  actionError.value = ''
  try {
    const fullText = loadedBlob.value ? await loadedBlob.value.text() : textContent.value
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    const ok = await copyTextToClipboard(fullText)
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    if (!ok) throw new Error('Clipboard unavailable')
    copied.value = true
    if (copyResetTimer) clearTimeout(copyResetTimer)
    copyResetTimer = setTimeout(() => { copied.value = false }, 1800)
  } catch {
    if (unmounted || controller.signal.aborted || copyController !== controller) return
    actionError.value = 'Could not copy text. Select the content and copy manually.'
  } finally {
    if (copyController === controller) {
      copyController = null
      if (!unmounted) copying.value = false
    }
  }
}

async function downloadFile(): Promise<void> {
  if (downloading.value) return
  downloadController?.abort()
  const controller = new AbortController()
  downloadController = controller
  downloading.value = true
  actionError.value = ''
  try {
    const blob = loadedBlob.value ?? await props.loadAttachment(props.receipt, controller.signal)
    if (unmounted || controller.signal.aborted || downloadController !== controller) return
    saveBlobAsDownload(blob, props.receipt.filename)
    if (unmounted || controller.signal.aborted || downloadController !== controller) return
    downloaded.value = true
    if (downloadResetTimer) clearTimeout(downloadResetTimer)
    downloadResetTimer = setTimeout(() => { downloaded.value = false }, 1800)
  } catch (err) {
    if (unmounted || controller.signal.aborted || downloadController !== controller) return
    actionError.value = `Could not download ${props.receipt.filename}: ${err instanceof Error ? err.message : 'Download failed'}`
  } finally {
    if (downloadController === controller) {
      downloadController = null
      if (!unmounted) downloading.value = false
    }
  }
}

watch(query, (nextQuery) => {
  if (queryDebounceTimer) {
    clearTimeout(queryDebounceTimer)
    queryDebounceTimer = undefined
  }
  if (!nextQuery.trim() || lines.value.length <= 500) {
    effectiveQuery.value = nextQuery
    activeMatchIndex.value = 0
    if (nextQuery.trim()) scrollActiveMatchIntoView()
    return
  }
  queryDebounceTimer = setTimeout(() => {
    queryDebounceTimer = undefined
    if (unmounted) return
    effectiveQuery.value = nextQuery
    activeMatchIndex.value = 0
    scrollActiveMatchIntoView()
  }, 80)
})

watch(
  () => `${props.receipt.id}:${props.receipt.sha256}`,
  () => {
    copyController?.abort()
    copyController = null
    downloadController?.abort()
    downloadController = null
    clearTimers()
    copying.value = false
    downloading.value = false
    query.value = ''
    effectiveQuery.value = ''
    activeMatchIndex.value = 0
    copied.value = false
    downloaded.value = false
    showLines.value = isMonospaceTextAttachment(props.receipt.filename, props.receipt.contentType)
    softWrap.value = !isMonospaceTextAttachment(props.receipt.filename, props.receipt.contentType)
    viewMode.value = isMarkdownTextAttachment(props.receipt.filename, props.receipt.contentType) ? 'formatted' : 'raw'
    void fetchContent()
  },
  { immediate: true },
)

watch([renderedMarkdown, isFormattedMarkdown], () => {
  void nextTick(syncMarkdownEnhancements)
})

onMounted(() => {
  void nextTick(syncMarkdownEnhancements)
})

onBeforeUnmount(() => {
  unmounted = true
  loadController?.abort()
  loadController = null
  copyController?.abort()
  copyController = null
  downloadController?.abort()
  downloadController = null
  richMarkdownHydrator.dispose()
  clearTimers()
})
</script>

<template>
  <section
    class="k-ai-text-reader"
    :class="`k-ai-text-reader--${variant}`"
    :aria-label="`${displayTitle} attachment reader`"
    data-testid="text-attachment-reader"
  >
    <header class="k-ai-text-reader__header">
      <div class="k-ai-text-reader__heading">
        <div class="k-ai-text-reader__title-row">
          <component :is="iconComponent" class="k-ai-text-reader__icon" :size="15" :stroke-width="1.75" aria-hidden="true" />
          <h2 class="k-ai-text-reader__title">{{ displayTitle }}</h2>
          <span v-if="isPaste" class="k-ai-text-reader__filename">{{ receipt.filename }}</span>
        </div>
        <p v-if="statsLabel" class="k-ai-text-reader__stats">{{ statsLabel }}</p>
      </div>
      <div class="k-ai-text-reader__head-actions">
        <button
          type="button"
          class="k-ai-text-reader__btn"
          :class="{ 'is-done': copied }"
          :disabled="loading || !!error || copying || !textContent"
          :aria-label="copied ? 'Copied text' : `Copy ${displayTitle}`"
          @click="copyAll"
        >
          <Check v-if="copied" :size="14" :stroke-width="2" aria-hidden="true" />
          <Copy v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ copied ? 'Copied' : 'Copy' }}</span>
        </button>
        <button
          type="button"
          class="k-ai-text-reader__btn"
          :class="{ 'is-done': downloaded }"
          :disabled="downloading"
          :aria-busy="downloading || undefined"
          :aria-label="`Download ${receipt.filename}`"
          @click="downloadFile"
        >
          <Loader2 v-if="downloading" class="k-ai-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
          <Check v-else-if="downloaded" :size="14" :stroke-width="2" aria-hidden="true" />
          <Download v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ downloading ? 'Saving…' : downloaded ? 'Saved' : 'Download' }}</span>
        </button>
        <button
          v-if="variant === 'modal'"
          type="button"
          class="k-ai-text-reader__close"
          aria-label="Close attachment reader"
          @click="emit('close')"
        >
          <X :size="16" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </header>

    <div v-if="!loading && !error" class="k-ai-text-reader__toolbar">
      <Tabs
        v-if="isMarkdown"
        class="k-ai-text-reader__mode-tabs"
        :tabs="viewModeTabs"
        :active="viewMode"
        variant="secondary"
        mode="tablist"
        aria-label="Markdown view mode"
        @select="selectViewMode"
      />
      <template v-if="!isFormattedMarkdown">
        <div class="k-ai-text-reader__search">
          <Search class="k-ai-text-reader__search-icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
          <input
            v-model="query"
            type="text"
            class="k-ai-text-reader__search-input"
            placeholder="Find in file…"
            aria-label="Find in file"
            @keydown="onSearchKeydown"
          />
          <div v-if="effectiveQuery.trim()" class="k-ai-text-reader__search-nav">
            <span class="k-ai-text-reader__match-count" aria-live="polite">{{ matchCountLabel }}</span>
            <button
              type="button"
              class="k-ai-text-reader__nav-btn"
              :disabled="!matchResult.matches.length"
              aria-label="Previous match"
              title="Previous match"
              @click="stepMatch(-1)"
            >
              <ChevronUp :size="14" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="k-ai-text-reader__nav-btn"
              :disabled="!matchResult.matches.length"
              aria-label="Next match"
              title="Next match"
              @click="stepMatch(1)"
            >
              <ChevronDown :size="14" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="k-ai-text-reader__nav-btn"
              aria-label="Clear search"
              title="Clear search"
              @click="query = ''"
            >
              <X :size="13" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>
        </div>
        <div class="k-ai-text-reader__toggles">
          <button
            type="button"
            class="k-ai-text-reader__toggle"
            :aria-pressed="showLines"
            @click="showLines = !showLines"
          >
            <Hash :size="13" :stroke-width="1.75" aria-hidden="true" />
            <span>Lines</span>
          </button>
          <button
            type="button"
            class="k-ai-text-reader__toggle"
            :aria-pressed="softWrap"
            @click="softWrap = !softWrap"
          >
            <WrapText :size="13" :stroke-width="1.75" aria-hidden="true" />
            <span>Wrap</span>
          </button>
        </div>
      </template>
    </div>

    <div v-if="truncatedToLimit && !loading && !error" class="k-ai-text-reader__notice" role="status">
      Showing first {{ assistantAttachmentSizeLabel(MAX_TEXT_ATTACHMENT_READER_BYTES) }} of {{ assistantAttachmentSizeLabel(receipt.sizeBytes) }} — download the file for the full contents.
    </div>

    <div v-if="actionError" class="k-ai-text-reader__notice k-ai-text-reader__notice--error" role="alert">
      <AlertCircle :size="14" :stroke-width="1.75" aria-hidden="true" />
      <span>{{ actionError }}</span>
    </div>

    <div
      :id="isMarkdown && !loading && !error ? panelId : undefined"
      ref="bodyRef"
      tabindex="0"
      :role="isMarkdown && !loading && !error ? 'tabpanel' : 'region'"
      :aria-label="`${displayTitle} contents`"
      class="k-ai-text-reader__body"
      :class="{
        'k-ai-text-reader__body--mono': !isFormattedMarkdown && (isMono || showLines),
        'k-ai-text-reader__body--nowrap': !isFormattedMarkdown && !softWrap,
        'k-ai-text-reader__body--markdown': isFormattedMarkdown,
      }"
    >
      <div v-if="loading" class="k-ai-text-reader__skeleton" role="status" aria-label="Loading attachment">
        <div class="k-ai-text-reader__skel-line" style="width: 64%;" />
        <div class="k-ai-text-reader__skel-line" style="width: 88%;" />
        <div class="k-ai-text-reader__skel-line" style="width: 78%;" />
        <div class="k-ai-text-reader__skel-line" style="width: 52%;" />
        <div class="k-ai-text-reader__skel-line" style="width: 82%;" />
        <div class="k-ai-text-reader__skel-line" style="width: 71%;" />
      </div>

      <div v-else-if="error" class="k-ai-text-reader__error" role="alert">
        <div class="k-ai-text-reader__error-msg">
          <AlertCircle :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ error }}</span>
        </div>
        <div class="k-ai-text-reader__error-actions">
          <button type="button" class="k-ai-text-reader__btn" @click="fetchContent">
            <RotateCcw :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>Retry</span>
          </button>
          <button type="button" class="k-ai-text-reader__btn" :disabled="downloading" @click="downloadFile">
            <Download :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>Download</span>
          </button>
        </div>
      </div>

      <p v-else-if="!textContent" class="k-ai-text-reader__empty">This text attachment is empty.</p>

      <div
        v-else-if="isFormattedMarkdown"
        ref="markdownRef"
        class="k-ai-markdown k-ai-prose k-ai-text-reader__markdown"
        data-testid="text-attachment-markdown"
        @click="onMarkdownClick"
        v-html="renderedMarkdown"
      />

      <div v-else class="k-ai-text-reader__table">
        <div
          v-for="(line, lineIndex) in lines"
          :key="lineIndex"
          class="k-ai-text-reader__row"
          :class="{ 'is-hit': effectiveQuery.trim() && lineHasMatch(lineIndex) }"
        >
          <span v-if="showLines" class="k-ai-text-reader__ln">{{ lineIndex + 1 }}</span>
          <span class="k-ai-text-reader__tx"><template v-for="(seg, segIndex) in segmentsForLine(line, lineIndex)" :key="segIndex"><mark
            v-if="seg.match"
            class="k-ai-text-reader__match"
            :class="{ 'is-current': seg.matchIndex === activeMatchIndex }"
          >{{ seg.text }}</mark><template v-else>{{ seg.text }}</template></template></span>
        </div>
      </div>
    </div>
  </section>
</template>
