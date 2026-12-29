<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIExecutionDetails renders a provider-sanitized execution view. Providers
  retain admission, parsing, authorization, and lifecycle policy; this
  component only escapes text and applies the same-origin link guard.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Check, ChevronRight, Copy, CircleHelp, ExternalLink, Loader2, Maximize2, Minimize2, Terminal, WrapText, X } from 'lucide-vue-next'
import { ensureAgentUIStyles } from './styles'
import { copyTextToClipboard } from '../portalkit/clipboard'
import {
  executionStatusPresentation,
  safeExecutionURL,
} from './activity'
import type { AIExecutionVariant, AIExecutionView } from './activity'

const props = withDefaults(defineProps<{
  execution?: AIExecutionView
  variant?: AIExecutionVariant
}>(), {
  variant: 'activity',
})

ensureAgentUIStyles()

const view = computed(() => props.execution)
const detailURL = computed(() => safeExecutionURL(view.value?.detailURL))
const status = computed(() => executionStatusPresentation(view.value?.status, view.value?.exitCode))
const statusLabel = computed(() => {
  const current = view.value
  const label = status.value.known && current?.statusLabel ? current.statusLabel : status.value.label
  const suffix = current?.exitCode !== undefined && current?.exitCode !== null && !status.value.busy
    ? ` · exit ${current.exitCode}`
    : ''
  // The exit code is a receipt even when the provider's status is unverified
  // (for example, stale source). Keep that status label and show the code only
  // when one was reported for a non-running execution.
  return suffix && !label.endsWith(suffix) ? `${label}${suffix}` : label
})
const statusIcon = computed(() => {
  switch (status.value.state) {
    case 'running': return Loader2
    case 'succeeded': return Check
    case 'exited': return null
    case 'failed':
    case 'timed_out':
    case 'canceled':
    case 'blocked': return X
    default: return CircleHelp
  }
})

const wrapOutput = ref(true)
const expandedViewport = ref(false)
const showArguments = ref(false)
const viewportRef = ref<HTMLElement | null>(null)
const fadeTop = ref(false)
const fadeBottom = ref(false)
const isOverflowing = ref(false)
const copyState = ref('')
let copyTimer: ReturnType<typeof setTimeout> | undefined
let copyGeneration = 0
let resizeObserver: ResizeObserver | undefined

function resetCopy(): void {
  copyGeneration += 1
  clearTimeout(copyTimer)
  copyState.value = ''
}

function syncScrollFades(): void {
  const el = viewportRef.value
  if (!el) {
    fadeTop.value = false
    fadeBottom.value = false
    isOverflowing.value = expandedViewport.value
    return
  }
  const overflow = el.scrollHeight - el.clientHeight > 2
  isOverflowing.value = overflow || expandedViewport.value
  fadeTop.value = overflow && el.scrollTop > 2
  fadeBottom.value = overflow && (el.scrollHeight - el.scrollTop - el.clientHeight) > 2
}

watch(viewportRef, (el) => {
  resizeObserver?.disconnect()
  resizeObserver = undefined
  if (el && typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(syncScrollFades)
    resizeObserver.observe(el)
  }
  void nextTick(syncScrollFades)
}, { flush: 'post' })

onBeforeUnmount(() => {
  resetCopy()
  resizeObserver?.disconnect()
  resizeObserver = undefined
})

watch(
  [() => view.value?.command, () => view.value?.input],
  () => {
    expandedViewport.value = false
    showArguments.value = false
    resetCopy()
  },
)

const fullOutput = computed(() => outputLines(view.value).join('\n'))
const hasOutput = computed(() => outputLines(view.value).length > 0)
const hasError = computed(() => Boolean(view.value?.error))
const showTerminalStatus = computed(() => {
  const s = status.value
  const code = view.value?.exitCode
  return (!s.busy && !s.success && s.known && s.state !== 'exited')
    || (code !== undefined && code !== null && code !== 0)
})
const showMeta = computed(() => Boolean(
  view.value?.outputTruncated
  || view.value?.detail
  || detailURL.value
  || showTerminalStatus.value,
))

watch(
  [() => view.value?.command, () => view.value?.input, () => view.value?.fields?.length, fullOutput, () => view.value?.error, wrapOutput, expandedViewport, showArguments],
  () => {
    void nextTick(syncScrollFades)
  },
  { flush: 'post' },
)

async function copyExecution(): Promise<void> {
  resetCopy()
  const generation = copyGeneration
  try {
    const ok = await copyTextToClipboard([view.value?.command || view.value?.input, fullOutput.value, view.value?.error].filter(Boolean).join('\n\n'))
    if (!ok) throw new Error('clipboard unavailable')
    if (generation !== copyGeneration) return
    copyState.value = 'Copied'
    copyTimer = setTimeout(() => { copyState.value = '' }, 2000)
  } catch {
    if (generation === copyGeneration) copyState.value = 'Could not copy. Select the text to copy it.'
  }
}

function durationLabel(execution?: AIExecutionView): string {
  if (!execution) return ''
  if (execution.duration) return execution.duration
  if (execution.durationMs === undefined) return ''
  if (execution.durationMs < 1_000) return `${execution.durationMs} ms`
  const seconds = execution.durationMs / 1_000
  if (seconds < 60) return `${seconds.toFixed(seconds >= 10 ? 0 : 1)} s`
  const minutes = Math.floor(seconds / 60)
  return `${minutes}m ${Math.round(seconds % 60)}s`
}

function outputLines(execution?: AIExecutionView): readonly string[] {
  return execution?.output || []
}
</script>

<template>
  <div
    v-if="view"
    class="k-ai-execution-details"
    :class="`k-ai-execution-details--${variant}`"
  >
    <template v-if="variant === 'approval'">
      <div class="k-ai-execution-details__heading">
        <Terminal class="k-ai-execution-details__heading-icon" :stroke-width="1.75" aria-hidden="true" />
        Command execution
      </div>

      <div v-if="view.command" class="k-ai-execution-details__section">
        <div class="k-ai-execution-details__label">Command</div>
        <code class="k-ai-execution-details__command">{{ view.command }}</code>
      </div>

      <div v-if="view.argv?.length" class="k-ai-execution-details__section">
        <div class="k-ai-execution-details__label">Sanitized argv</div>
        <div class="k-ai-execution-details__argv" aria-label="Sanitized argv">
          <code v-for="(token, index) in view.argv" :key="`${index}-${token}`" class="k-ai-execution-details__argv-token">{{ token }}</code>
        </div>
      </div>

      <dl v-if="view.fields?.length" class="k-ai-execution-details__fields k-ai-execution-details__section">
        <template v-for="(field, index) in view.fields" :key="`${field.label}-${index}`">
          <dt>{{ field.label }}</dt>
          <dd>{{ field.value }}</dd>
        </template>
      </dl>
    </template>

    <template v-else>
      <div
        class="k-ai-execution-details__controls"
        :class="{ 'is-error': copyState.startsWith('Could not copy'), 'is-copied': copyState === 'Copied' }"
      >
        <button
          type="button"
          class="k-ai-execution-details__control-btn"
          :class="{ 'is-active': wrapOutput }"
          :aria-pressed="wrapOutput"
          aria-label="Wrap lines"
          :title="wrapOutput ? 'Disable line wrap' : 'Wrap lines'"
          @click="wrapOutput = !wrapOutput"
        >
          <WrapText :size="12" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="k-ai-execution-details__control-btn"
          :aria-label="view.command ? 'Copy command and output' : 'Copy tool details'"
          :title="copyState === 'Copied' ? 'Copied' : 'Copy'"
          @click="copyExecution"
        >
          <Check v-if="copyState === 'Copied'" :size="12" aria-hidden="true" />
          <Copy v-else :size="12" aria-hidden="true" />
        </button>
        <button
          v-if="isOverflowing"
          type="button"
          class="k-ai-execution-details__control-btn"
          :aria-expanded="expandedViewport"
          :aria-label="expandedViewport ? 'Compact output height' : 'Expand output height'"
          :title="expandedViewport ? 'Compact height' : 'Expand height'"
          @click="expandedViewport = !expandedViewport"
        >
          <Minimize2 v-if="expandedViewport" :size="12" aria-hidden="true" />
          <Maximize2 v-else :size="12" aria-hidden="true" />
        </button>
        <span class="k-ai-execution-details__copy-status" :class="{ 'k-ai-sr-only': !copyState }" role="status">{{ copyState }}</span>
      </div>

      <div
        ref="viewportRef"
        class="k-ai-execution-details__viewport"
        :class="{
          'is-expanded': expandedViewport,
          'has-fade-top': fadeTop,
          'has-fade-bottom': fadeBottom,
        }"
        tabindex="0"
        :aria-label="view.heading || 'Execution details'"
        @scroll="syncScrollFades"
      >
        <dl v-if="view.fields?.length" class="k-ai-execution-details__fields">
          <template v-for="(field, index) in view.fields" :key="`${field.label}-${index}`">
            <dt>{{ field.label }}</dt>
            <dd>{{ field.value }}</dd>
          </template>
        </dl>
        <div v-if="view.command" class="k-ai-execution-details__command" :class="{ 'is-wrapped': wrapOutput }">
          <span aria-hidden="true" class="k-ai-execution-details__prompt">$ </span>{{ view.command }}
        </div>
        <div v-if="view.input && (hasOutput || hasError)" class="k-ai-execution-details__args-group">
          <button
            type="button"
            class="k-ai-execution-details__subtoggle"
            :aria-expanded="showArguments"
            @click="showArguments = !showArguments"
          >
            <ChevronRight
              class="k-ai-execution-details__subchevron"
              :class="{ 'is-expanded': showArguments }"
              :size="12"
              :stroke-width="1.75"
              aria-hidden="true"
            />
            <span>{{ view.inputLabel || 'Arguments' }}</span>
          </button>
          <pre v-if="showArguments" class="k-ai-execution-details__input" :class="{ 'is-wrapped': wrapOutput }">{{ view.input }}</pre>
        </div>
        <pre v-else-if="view.input" class="k-ai-execution-details__input" :class="{ 'is-wrapped': wrapOutput }">{{ view.input }}</pre>
        <template v-if="hasOutput">
          <div v-if="view.outputLabel === 'Error' || ((showArguments || hasError) && view.outputLabel)" class="k-ai-execution-details__label" :class="{ 'is-error': view.outputLabel === 'Error' }">{{ view.outputLabel }}</div>
          <pre class="k-ai-execution-details__output" :class="{ 'is-wrapped': wrapOutput, 'is-error': view.outputLabel === 'Error' }">{{ fullOutput }}</pre>
        </template>
        <template v-if="hasError">
          <div class="k-ai-execution-details__label is-error">Error</div>
          <pre class="k-ai-execution-details__output is-error" :class="{ 'is-wrapped': wrapOutput }">{{ view.error }}</pre>
        </template>
        <div v-if="!hasOutput && !hasError && (status.busy || (!view.input && !view.command && !view.fields?.length))" class="k-ai-execution-details__no-output">{{ status.busy ? 'Waiting for output…' : 'No output' }}</div>
      </div>

      <div v-if="showMeta" class="k-ai-execution-details__meta">
        <span v-if="view.outputTruncated" class="k-ai-execution-details__truncated">Output truncated to the latest bounded lines.</span>
        <span v-if="view.detail || detailURL" class="k-ai-execution-details__detail">
          <span v-if="view.detail">{{ view.detail }}</span>
          <a
            v-if="detailURL"
            class="k-ai-execution-details__detail-link"
            :href="detailURL"
            target="_blank"
            rel="noreferrer"
          >
            Details
            <ExternalLink :stroke-width="2" aria-hidden="true" />
          </a>
        </span>
        <span v-if="showTerminalStatus" class="k-ai-execution-details__status" :class="`k-ai-execution-details__status--${status.tone}`">
          <component
            v-if="statusIcon"
            :is="statusIcon"
            class="k-ai-execution-details__status-icon"
            :class="{ 'k-ai-execution-details__status-icon--running': status.busy }"
            :stroke-width="1.75"
            aria-hidden="true"
          />
          {{ statusLabel }}<template v-if="durationLabel(view)"> · {{ durationLabel(view) }}</template>
        </span>
      </div>
    </template>
  </div>
</template>
