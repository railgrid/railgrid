<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AgentGenerativeUIView renders render_ui HTML widgets inside an opaque-origin
  sandboxed iframe with strict CSP, auto-resizing, theme sync, reload, and HTML copy.
-->
<script setup lang="ts">
import { Check, Copy, RotateCw } from 'lucide-vue-next'
import { copyTextToClipboard } from '../portalkit/clipboard'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AGENT_UI_SANDBOX_ATTR,
  AGENT_UI_SANDBOX_PROXY_URL,
  GenerativeUIBridge,
  boundedGenerativeUIHeight,
  buildGenerativeUIHTML,
  resolveHostFontFaceCss,
} from './generativeUIHost'
import { ensureAgentUIStyles } from './styles'
import type { ToolUI } from './thread/types'

const props = withDefaults(defineProps<{
  ui: ToolUI
  theme?: 'light' | 'dark'
  mode?: 'inline' | 'workbench'
}>(), {
  theme: undefined,
  mode: 'inline',
})

ensureAgentUIStyles()

function detectDocumentTheme(): 'light' | 'dark' {
  if (typeof document === 'undefined') return 'light'
  return document.documentElement.classList.contains('dark') ? 'dark' : 'light'
}

const observedTheme = ref<'light' | 'dark'>(detectDocumentTheme())
const resolvedTheme = computed(() => props.theme ?? observedTheme.value)

const frame = ref<HTMLIFrameElement | null>(null)
const frameKey = ref(0)
const narrowViewport = ref(typeof window !== 'undefined' ? window.innerWidth <= 767 : false)
const inlineHeight = ref(240)
const ready = ref(false)
const copied = ref(false)

let bridge: GenerativeUIBridge | null = null
let messageListener: ((event: MessageEvent) => void) | null = null
let viewportQuery: MediaQueryList | null = null
let themeObserver: MutationObserver | null = null
let copyTimer: ReturnType<typeof setTimeout> | undefined
let mountSerial = 0
let hasMountedFrame = false

function teardownFrame(): void {
  if (messageListener && typeof window !== 'undefined') {
    window.removeEventListener('message', messageListener)
  }
  messageListener = null
  bridge?.close()
  bridge = null
}

async function mountFrame(): Promise<void> {
  const serial = ++mountSerial
  teardownFrame()
  ready.value = false
  if (hasMountedFrame || !frame.value) {
    frameKey.value += 1
    await nextTick()
  }
  if (serial !== mountSerial) return
  const el = frame.value
  const target = el?.contentWindow
  if (!el || !target) return

  const fontFaceCss = await resolveHostFontFaceCss()
  if (serial !== mountSerial) return

  const html = buildGenerativeUIHTML(props.ui.html, {
    theme: resolvedTheme.value,
    placement: props.mode === 'workbench' ? 'workbench' : 'inline',
    fontFaceCss,
  })

  bridge = new GenerativeUIBridge({
    post: msg => target.postMessage(msg, '*'),
    html,
    theme: resolvedTheme.value,
    onSize: next => {
      const clamped = boundedGenerativeUIHeight(next, narrowViewport.value)
      if (clamped !== null) inlineHeight.value = clamped
    },
    onReady: () => {
      ready.value = true
    },
  })

  messageListener = (event: MessageEvent) => {
    if (event.source !== target || event.origin !== 'null') return
    bridge?.handle(event.data)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('message', messageListener)
  }
  el.src = AGENT_UI_SANDBOX_PROXY_URL
  hasMountedFrame = true
}

function reloadFrame(): void {
  void mountFrame()
}

async function copyHtml(): Promise<void> {
  try {
    const ok = await copyTextToClipboard(props.ui.html)
    if (!ok) {
      copied.value = false
      return
    }
    copied.value = true
    if (copyTimer !== undefined) clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { copied.value = false }, 1800)
  } catch {
    copied.value = false
  }
}

function onViewportChange(ev: MediaQueryListEvent | MediaQueryList): void {
  narrowViewport.value = ev.matches
  const clamped = boundedGenerativeUIHeight(inlineHeight.value, ev.matches)
  if (clamped !== null) inlineHeight.value = clamped
}

watch(resolvedTheme, next => bridge?.setTheme(next))
watch(
  () => [props.ui.itemID, props.ui.seq, props.ui.html, props.mode] as const,
  () => {
    inlineHeight.value = 240
    void mountFrame()
  },
  { flush: 'post' },
)

onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(max-width: 767px)')
    onViewportChange(viewportQuery)
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  if (typeof MutationObserver !== 'undefined' && typeof document !== 'undefined') {
    themeObserver = new MutationObserver(() => {
      observedTheme.value = detectDocumentTheme()
    })
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
  }
  void mountFrame()
})

onBeforeUnmount(() => {
  mountSerial += 1
  hasMountedFrame = false
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  themeObserver?.disconnect()
  themeObserver = null
  if (copyTimer !== undefined) clearTimeout(copyTimer)
  teardownFrame()
})
</script>

<template>
  <section
    class="k-ai-genui"
    :class="{ 'k-ai-genui--workbench': mode === 'workbench', 'is-ready': ready }"
    :aria-label="`Interactive widget: ${ui.title}`"
  >
    <header class="k-ai-genui__bar">
      <div class="k-ai-genui__meta">
        <span class="k-ai-genui__title">{{ ui.title }}</span>
        <p v-if="ui.summary" class="k-ai-genui__summary">{{ ui.summary }}</p>
      </div>
      <div class="k-ai-genui__controls">
        <slot name="actions" :ui="ui" :reload="reloadFrame" :copy="copyHtml" />
        <button
          type="button"
          class="k-ai-genui__icon-btn"
          title="Reload widget"
          aria-label="Reload widget"
          @click="reloadFrame"
        >
          <RotateCw :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="k-ai-genui__icon-btn"
          :title="copied ? 'Copied HTML' : 'Copy HTML'"
          :aria-label="copied ? 'Copied HTML' : 'Copy HTML'"
          @click="copyHtml"
        >
          <Check v-if="copied" :size="13" :stroke-width="2" aria-hidden="true" />
          <Copy v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </header>
    <iframe
      :key="frameKey"
      ref="frame"
      class="k-ai-genui__frame"
      :style="mode === 'inline' ? { height: `${inlineHeight}px` } : undefined"
      :title="ui.title"
      :sandbox="AGENT_UI_SANDBOX_ATTR"
      referrerpolicy="no-referrer"
      credentialless
    />
  </section>
</template>
