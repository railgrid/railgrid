<script setup lang="ts">
// An attended MCP App result view under a tool call of the chat. It asks the
// add-on for the view once it scrolls into sight, shows nothing unless every
// digest checks out (mcp-apps/attended.ts), and frames the app two levels
// deep, each frame sandbox="allow-scripts" only: the hub's proxy document,
// and the app inside it. The bridge is read-only (mcp-apps/bridge.ts).
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { AppWindow, RotateCw } from 'lucide-vue-next'
import type { ToolApp } from '../types'
import type { VerifiedMcpAppView } from '../mcp-apps/attended'
import { McpAppViewError } from '../mcp-apps/attended'
import { ReadOnlyMcpAppBridge, type McpAppHostContext } from '../mcp-apps/bridge'
import {
  MCP_APP_INLINE_MAX_HEIGHT, MCP_APP_PROXY_URL, MCP_APP_SANDBOX, constrainMcpAppHTML, mcpAppConnectionLabel, safeMcpAppToolInput,
} from '../mcp-apps/host'

const props = defineProps<{
  app: ToolApp
  title: string
  theme: 'light' | 'dark'
  load: (app: ToolApp, signal: AbortSignal) => Promise<VerifiedMcpAppView>
}>()

const root = ref<HTMLElement | null>(null)
const container = ref<HTMLElement | null>(null)
const frame = ref<HTMLIFrameElement | null>(null)
const view = shallowRef<VerifiedMcpAppView | null>(null)
const state = ref<'idle' | 'loading' | 'framing' | 'ready' | 'refused' | 'failed'>('idle')
const message = ref('')
const height = ref(240)
const label = computed(() => mcpAppConnectionLabel(props.app.connection))

let controller: AbortController | null = null
let bridge: ReadOnlyMcpAppBridge | null = null
let observer: IntersectionObserver | undefined
let resizeObserver: ResizeObserver | undefined
let timeout: ReturnType<typeof setTimeout> | undefined
let listening: ((event: MessageEvent) => void) | null = null

// Each refusal says what it is; none shows anything of the app.
const refusals: Record<string, string> = {
  AppNotReviewed: 'This connection has no reviewed app, so its view is not shown.',
  AppDigestNotApproved: 'The app this connection serves now is not the reviewed one, so it is not shown.',
  IntegrityMismatch: 'The app view did not match its receipt, so it is not shown.',
  ResultChanged: 'The result no longer matches its receipt, so its view is not shown.',
  ConnectionNotOnAgent: 'The agent no longer uses this connection.',
  ConnectionUnavailable: 'The agent may not use this connection now.',
  AppNotAdvertised: 'The connection no longer offers this app.',
  NoAppView: 'This call has no app view.',
  NotFound: 'This call is not in a conversation you can see.',
}

function hostContext(): McpAppHostContext {
  const width = Math.max(1, Math.round(container.value?.getBoundingClientRect().width || 720))
  return { theme: props.theme, displayMode: 'inline', availableDisplayModes: ['inline'], containerDimensions: { width, maxHeight: MCP_APP_INLINE_MAX_HEIGHT } }
}

function stopFrame(): void {
  if (timeout) clearTimeout(timeout)
  timeout = undefined
  resizeObserver?.disconnect()
  resizeObserver = undefined
  if (listening) window.removeEventListener('message', listening)
  listening = null
  const current = bridge
  bridge = null
  void current?.teardown()
}

function fail(text: string): void {
  stopFrame()
  view.value = null
  state.value = 'failed'
  message.value = text
}

async function load(): Promise<void> {
  if (state.value === 'loading') return
  stopFrame()
  controller?.abort()
  controller = new AbortController()
  const signal = controller.signal
  view.value = null
  state.value = 'loading'
  message.value = ''
  try {
    const verified = await props.load(props.app, signal)
    if (signal.aborted) return
    view.value = verified
    state.value = 'framing'
    await nextTick()
    frameApp(verified)
  } catch (error) {
    if (signal.aborted) return
    if (error instanceof McpAppViewError && refusals[error.reason]) {
      state.value = 'refused'
      message.value = refusals[error.reason]!
      return
    }
    fail('The app view could not be opened. Retry to check again.')
  }
}

function frameApp(verified: VerifiedMcpAppView): void {
  const element = frame.value
  const target = element?.contentWindow
  if (!element || !target) return fail('The app view could not be opened.')
  bridge = new ReadOnlyMcpAppBridge({
    post: msg => target.postMessage(msg, '*'),
    html: constrainMcpAppHTML(verified.html),
    result: verified.result,
    input: safeMcpAppToolInput(verified.input),
    hostContext,
    onSize: next => { height.value = next },
    onReady: () => {
      state.value = 'ready'
      if (timeout) clearTimeout(timeout)
      timeout = undefined
    },
  })
  // Only the proxy frame's window speaks to the bridge; it is an opaque
  // origin, so its messages come from "null".
  listening = (event: MessageEvent) => {
    if (event.source !== target || event.origin !== 'null') return
    bridge?.handle(event.data)
  }
  window.addEventListener('message', listening)
  element.src = MCP_APP_PROXY_URL
  timeout = setTimeout(() => fail('The app did not start. Retry to open it again.'), 15_000)
  if (typeof ResizeObserver !== 'undefined' && container.value) {
    resizeObserver = new ResizeObserver(() => bridge?.setHostContext())
    resizeObserver.observe(container.value)
  }
}

watch(() => props.theme, () => bridge?.setHostContext())
watch(() => [props.app.itemID, props.app.seq, props.app.resultSha256] as const, () => {
  if (state.value !== 'idle') void load()
})

onMounted(() => {
  if (typeof IntersectionObserver === 'undefined') { void load(); return }
  observer = new IntersectionObserver(entries => {
    if (!entries.some(entry => entry.isIntersecting)) return
    observer?.disconnect()
    void load()
  }, { rootMargin: '160px' })
  if (root.value) observer.observe(root.value)
})

onBeforeUnmount(() => {
  observer?.disconnect()
  controller?.abort()
  stopFrame()
})
</script>

<template>
  <section ref="root" class="agents-mcp-app" :aria-label="`App view: ${title}`" data-mcp-app>
    <header class="agents-mcp-app__head">
      <span class="agents-mcp-app__label"><AppWindow :size="13" aria-hidden="true" />{{ title }}</span>
      <span class="agents-mcp-app__source">{{ label }}</span>
    </header>
    <div ref="container" class="agents-mcp-app__body" :aria-busy="state === 'loading' || state === 'framing' || undefined">
      <iframe
        v-if="view && (state === 'framing' || state === 'ready')"
        ref="frame"
        class="agents-mcp-app__frame"
        :style="{ height: `${height}px` }"
        :title="`App view: ${title}`"
        :sandbox="MCP_APP_SANDBOX"
        referrerpolicy="no-referrer"
        credentialless
        data-mcp-app-proxy
      />
      <p v-if="state === 'idle' || state === 'loading'" class="agents-mcp-app__state" role="status">Checking the app view…</p>
      <p v-else-if="state === 'framing'" class="agents-mcp-app__state agents-mcp-app__state--over" role="status">Opening the app…</p>
      <p v-else-if="state === 'refused'" class="agents-mcp-app__state" role="status" data-mcp-app-refused>{{ message }}</p>
      <div v-else-if="state === 'failed'" class="agents-mcp-app__state" role="status">
        <span>{{ message }}</span>
        <button type="button" class="k-btn k-btn--text" @click="load"><RotateCw :size="13" aria-hidden="true" />Retry</button>
      </div>
    </div>
  </section>
</template>

<style scoped>
.agents-mcp-app {
  margin: 8px 0;
  border: 1px solid var(--color-border-subtle);
  border-radius: var(--radius-md);
  background: var(--color-surface);
  overflow: hidden;
}
.agents-mcp-app__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-border-subtle);
  font-size: 12px;
  color: var(--color-text-muted);
}
.agents-mcp-app__label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--color-text-primary);
}
.agents-mcp-app__source {
  flex: none;
}
.agents-mcp-app__body {
  position: relative;
  min-height: 48px;
}
.agents-mcp-app__frame {
  display: block;
  width: 100%;
  border: 0;
  background: transparent;
}
.agents-mcp-app__state {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 0;
  padding: 12px;
  font-size: 13px;
  color: var(--color-text-muted);
}
.agents-mcp-app__state--over {
  position: absolute;
  inset: 0 0 auto 0;
}
</style>
