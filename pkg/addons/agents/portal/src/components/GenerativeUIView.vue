<script setup lang="ts">
import { Check, Code2, Copy, Monitor, MoreVertical, PanelRightOpen, Rocket, RotateCw, Smartphone, Tablet } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import AIHoverDetailCard from '@portal/agentkit/AIHoverDetailCard.vue'
import type { ToolUI } from '../types'
import { copyTextToClipboard } from '../threadActions'
import { MCP_APP_PROXY_URL, MCP_APP_SANDBOX } from '../mcp-apps/host'
import { toast } from '@portal/portalkit/toast'
import { boundedGenerativeUIHeight, buildGenerativeUIHTML, GenerativeUIBridge } from '../generative-ui/host'

const props = withDefaults(defineProps<{
  ui: ToolUI
  theme: 'light' | 'dark'
  mode?: 'inline' | 'workbench'
  canOpenInWorkbench?: boolean
  canBuildAsApp?: boolean
}>(), {
  mode: 'inline',
  canOpenInWorkbench: false,
  canBuildAsApp: false,
})

const emit = defineEmits<{
  'open-in-workbench': [ui: ToolUI]
  'build-as-app': [ui: ToolUI]
}>()

type ViewportPreset = 'full' | 'tablet' | 'mobile'

const frame = ref<HTMLIFrameElement | null>(null)
const frameKey = ref(0)
const menuRoot = ref<HTMLElement | null>(null)
const menuButton = ref<HTMLButtonElement | null>(null)
const menuEl = ref<HTMLElement | null>(null)
const menuOpen = ref(false)
const fallbackInlineExpanded = ref(false)
const viewport = ref<ViewportPreset>('full')
const narrowViewport = ref(typeof window !== 'undefined' ? window.innerWidth <= 767 : false)
const inlineHeight = ref(240)
const ready = ref(false)
const copied = ref(false)
const hoverOpen = ref(false)
const hoverAnchorRect = ref<DOMRect | null>(null)
let hoverOpenTimer: ReturnType<typeof setTimeout> | undefined
let hoverCloseTimer: ReturnType<typeof setTimeout> | undefined
let copyTimer: ReturnType<typeof setTimeout> | undefined
let bridge: GenerativeUIBridge | null = null
let listening: ((event: MessageEvent) => void) | null = null
let viewportQuery: MediaQueryList | null = null
let mountSerial = 0
let hasMountedFrame = false

const isWorkbenchCard = computed(
  () => props.mode === 'inline' && props.ui.placement === 'workbench' && !fallbackInlineExpanded.value,
)
const effectivePlacement = computed(() => (props.mode === 'workbench' ? 'workbench' : 'inline'))
const stageWidthStyle = computed(() => {
  if (props.mode !== 'workbench' || viewport.value === 'full') return undefined
  return { maxWidth: viewport.value === 'tablet' ? '768px' : '375px' }
})
const hoverSubtitle = computed(() =>
  props.ui.placement === 'workbench' ? 'Dynamic widget · Workbench' : 'Dynamic widget · Inline',
)
const hoverDescription = computed(() =>
  props.ui.summary?.trim() || (
    props.ui.placement === 'workbench'
      ? 'Interactive dynamic widget created by the agent. Open in Workbench to inspect or interact.'
      : 'Interactive dynamic widget rendered inline in the conversation.'
  ),
)
const hoverActionLabel = computed(() =>
  props.canOpenInWorkbench ? 'Open in Workbench' : (isWorkbenchCard.value ? 'Expand inline' : ''),
)

function clearHoverTimers(): void {
  if (hoverOpenTimer !== undefined) {
    clearTimeout(hoverOpenTimer)
    hoverOpenTimer = undefined
  }
  if (hoverCloseTimer !== undefined) {
    clearTimeout(hoverCloseTimer)
    hoverCloseTimer = undefined
  }
}

function closeHover(): void {
  clearHoverTimers()
  hoverOpen.value = false
  hoverAnchorRect.value = null
}

function scheduleHoverOpen(event: MouseEvent): void {
  if (props.mode !== 'inline') return
  const candidate = event.currentTarget as HTMLElement | null
  const target = candidate && typeof candidate.getBoundingClientRect === 'function' ? candidate : null
  if (!target) return
  clearHoverTimers()
  hoverOpenTimer = setTimeout(() => {
    hoverOpenTimer = undefined
    if (props.mode !== 'inline' || target.isConnected === false) return
    hoverAnchorRect.value = target.getBoundingClientRect()
    hoverOpen.value = true
  }, 160)
}

function openHoverNow(event: FocusEvent): void {
  if (props.mode !== 'inline') return
  const candidate = event.currentTarget as HTMLElement | null
  const target = candidate && typeof candidate.getBoundingClientRect === 'function' ? candidate : null
  if (!target) return
  clearHoverTimers()
  hoverAnchorRect.value = target.getBoundingClientRect()
  hoverOpen.value = true
}

function scheduleHoverClose(): void {
  if (hoverOpenTimer !== undefined) {
    clearTimeout(hoverOpenTimer)
    hoverOpenTimer = undefined
  }
  if (hoverCloseTimer !== undefined) clearTimeout(hoverCloseTimer)
  hoverCloseTimer = setTimeout(() => {
    hoverCloseTimer = undefined
    hoverOpen.value = false
    hoverAnchorRect.value = null
  }, 140)
}

function cancelHoverClose(): void {
  if (hoverCloseTimer !== undefined) {
    clearTimeout(hoverCloseTimer)
    hoverCloseTimer = undefined
  }
}

function triggerHoverAction(): void {
  closeHover()
  if (isWorkbenchCard.value) {
    openWorkbenchCard()
    return
  }
  if (props.canOpenInWorkbench) {
    emit('open-in-workbench', props.ui)
  }
}

function teardownFrame(): void {
  if (listening) {
    if (typeof window !== 'undefined') {
      window.removeEventListener('message', listening)
    }
    listening = null
  }
  bridge?.close()
  bridge = null
}

async function mountFrame(): Promise<void> {
  const serial = ++mountSerial
  teardownFrame()
  if (isWorkbenchCard.value) return
  ready.value = false
  if (hasMountedFrame || !frame.value) {
    frameKey.value += 1
    await nextTick()
  }
  if (serial !== mountSerial || isWorkbenchCard.value) return
  const el = frame.value
  const target = el?.contentWindow
  if (!el || !target) return
  const html = buildGenerativeUIHTML(props.ui.html, {
    theme: props.theme,
    placement: effectivePlacement.value,
  })
  bridge = new GenerativeUIBridge({
    post: msg => target.postMessage(msg, '*'),
    html,
    theme: props.theme,
    onSize: next => {
      const clamped = boundedGenerativeUIHeight(next, narrowViewport.value)
      if (clamped !== null) inlineHeight.value = clamped
    },
    onReady: () => {
      ready.value = true
    },
  })
  listening = (event: MessageEvent) => {
    if (event.source !== target || event.origin !== 'null') return
    bridge?.handle(event.data)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('message', listening)
  }
  el.src = MCP_APP_PROXY_URL
  hasMountedFrame = true
}

function openWorkbenchCard(): void {
  closeHover()
  if (props.canOpenInWorkbench) {
    emit('open-in-workbench', props.ui)
    return
  }
  fallbackInlineExpanded.value = true
}

function reloadFrame(): void {
  menuOpen.value = false
  void mountFrame()
}

function selectViewport(next: ViewportPreset): void {
  viewport.value = next
  menuOpen.value = false
}

async function copyHtml(): Promise<void> {
  menuOpen.value = false
  const ok = await copyTextToClipboard(props.ui.html)
  if (!ok) {
    toast('error', 'Could not copy HTML to clipboard.')
    return
  }
  copied.value = true
  if (copyTimer !== undefined) clearTimeout(copyTimer)
  copyTimer = setTimeout(() => { copied.value = false }, 1800)
}

function triggerBuildAsApp(): void {
  menuOpen.value = false
  emit('build-as-app', props.ui)
}

function onViewportChange(ev: MediaQueryListEvent | MediaQueryList): void {
  narrowViewport.value = ev.matches
  const clamped = boundedGenerativeUIHeight(inlineHeight.value, ev.matches)
  if (clamped !== null) inlineHeight.value = clamped
}

async function toggleMenu(): Promise<void> {
  menuOpen.value = !menuOpen.value
  if (!menuOpen.value) return
  await nextTick()
  menuEl.value?.querySelector<HTMLElement>('[role^="menuitem"]')?.focus()
}

function onMenuKeyDown(ev: KeyboardEvent): void {
  if (ev.key === 'Tab') {
    menuOpen.value = false
    return
  }
  const items = Array.from(menuEl.value?.querySelectorAll<HTMLElement>('[role^="menuitem"]') ?? [])
  if (!items.length) return
  const root = menuEl.value?.getRootNode?.()
  const active = root && 'activeElement' in root
    ? (root as Document | ShadowRoot).activeElement
    : (typeof document !== 'undefined' ? document.activeElement : null)
  const current = items.indexOf(active as HTMLElement)
  let nextIndex = -1
  if (ev.key === 'ArrowDown') nextIndex = current >= 0 ? (current + 1) % items.length : 0
  else if (ev.key === 'ArrowUp') nextIndex = current >= 0 ? (current - 1 + items.length) % items.length : items.length - 1
  else if (ev.key === 'Home') nextIndex = 0
  else if (ev.key === 'End') nextIndex = items.length - 1
  if (nextIndex >= 0) {
    ev.preventDefault()
    items[nextIndex]?.focus()
  }
}

function onDocumentPointerDown(ev: PointerEvent): void {
  if (!menuOpen.value) return
  if (menuRoot.value && typeof ev.composedPath === 'function' && ev.composedPath().includes(menuRoot.value)) {
    return
  }
  const target = ev.target
  if (menuRoot.value && typeof Node !== 'undefined' && target instanceof Node && menuRoot.value.contains(target)) {
    return
  }
  menuOpen.value = false
}

function onWindowBlur(): void {
  if (menuOpen.value) menuOpen.value = false
}

function onWindowKeyDown(ev: KeyboardEvent): void {
  if (ev.key === 'Escape' && menuOpen.value) {
    menuOpen.value = false
    void nextTick(() => menuButton.value?.focus())
  }
}

watch(() => props.theme, next => bridge?.setTheme(next))
watch(() => props.ui.itemID, () => {
  closeHover()
  fallbackInlineExpanded.value = false
  inlineHeight.value = 240
})
watch(() => props.mode, (next) => {
  if (next !== 'inline') closeHover()
})
watch(
  () => [props.ui.itemID, props.ui.seq, props.ui.html, props.mode, props.ui.placement, fallbackInlineExpanded.value] as const,
  () => {
    if (!isWorkbenchCard.value) {
      void mountFrame()
    } else {
      mountSerial += 1
      hasMountedFrame = false
      teardownFrame()
    }
  },
  { flush: 'post' },
)

onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(max-width: 767px)')
    onViewportChange(viewportQuery)
    viewportQuery.addEventListener?.('change', onViewportChange)
  }
  if (typeof document !== 'undefined') {
    document.addEventListener('pointerdown', onDocumentPointerDown)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', onWindowKeyDown)
    window.addEventListener('blur', onWindowBlur)
  }
  if (!isWorkbenchCard.value) void mountFrame()
})

onBeforeUnmount(() => {
  mountSerial += 1
  hasMountedFrame = false
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', onDocumentPointerDown)
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', onWindowKeyDown)
    window.removeEventListener('blur', onWindowBlur)
  }
  if (copyTimer !== undefined) clearTimeout(copyTimer)
  clearHoverTimers()
  teardownFrame()
})
</script>

<template>
  <button
    v-if="isWorkbenchCard"
    type="button"
    class="agents-genui-card"
    data-testid="generative-ui-workbench-card"
    :aria-label="`Open ${ui.title} in Workbench`"
    @click="openWorkbenchCard"
    @mouseenter="scheduleHoverOpen($event)"
    @mouseleave="scheduleHoverClose()"
    @focus="openHoverNow($event)"
    @blur="scheduleHoverClose()"
  >
    <div class="agents-genui-card__head">
      <Code2 :size="15" :stroke-width="1.75" class="agents-genui-card__icon" aria-hidden="true" />
      <span class="agents-genui-card__title">{{ ui.title }}</span>
    </div>
    <p v-if="ui.summary" class="agents-genui-card__summary">{{ ui.summary }}</p>
  </button>

  <section
    v-else-if="mode === 'inline'"
    class="agents-genui-inline"
    data-testid="generative-ui-inline"
    :aria-label="`Interactive widget: ${ui.title}`"
    @mouseenter="scheduleHoverOpen($event)"
    @mouseleave="scheduleHoverClose()"
  >
    <div class="agents-genui-inline__actions">
      <button
        v-if="canOpenInWorkbench"
        type="button"
        class="agents-genui-inline__action"
        title="Open in Workbench"
        aria-label="Open in Workbench"
        @click="emit('open-in-workbench', ui)"
      >
        <PanelRightOpen :size="13" :stroke-width="1.75" aria-hidden="true" />
      </button>
      <button
        type="button"
        class="agents-genui-inline__action"
        :title="copied ? 'Copied HTML' : 'Copy HTML'"
        :aria-label="copied ? 'Copied HTML' : 'Copy HTML'"
        @click="copyHtml"
      >
        <Check v-if="copied" :size="13" :stroke-width="2" aria-hidden="true" />
        <Copy v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>
    <iframe
      :key="frameKey"
      ref="frame"
      class="agents-genui-inline__frame"
      :class="{ 'is-ready': ready }"
      :style="{ height: `${inlineHeight}px` }"
      :title="ui.title"
      :sandbox="MCP_APP_SANDBOX"
      referrerpolicy="no-referrer"
      credentialless
    />
  </section>

  <section
    v-else
    class="agents-genui-workbench"
    data-testid="generative-ui-workbench"
    :aria-label="`Interactive mock: ${ui.title}`"
  >
    <header class="agents-genui-workbench__bar">
      <strong class="agents-genui-workbench__title">{{ ui.title }}</strong>
      <div class="agents-genui-workbench__controls">
        <div ref="menuRoot" class="agents-genui-workbench__menu-wrap">
          <button
            ref="menuButton"
            type="button"
            class="agents-genui-workbench__icon-btn"
            data-testid="generative-ui-more-menu"
            title="Mock options"
            aria-label="Mock options"
            aria-haspopup="menu"
            :aria-expanded="menuOpen"
            @click="toggleMenu"
          >
            <MoreVertical :size="15" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <div
            v-if="menuOpen"
            ref="menuEl"
            class="agents-genui-workbench__menu"
            role="menu"
            data-testid="generative-ui-menu"
            @keydown="onMenuKeyDown"
          >
            <div class="agents-genui-workbench__menu-label">Viewport</div>
            <button
              type="button"
              class="agents-genui-workbench__menu-item"
              role="menuitemradio"
              :aria-checked="viewport === 'full'"
              @click="selectViewport('full')"
            >
              <Monitor :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-genui-workbench__menu-text">Full width</span>
              <Check v-if="viewport === 'full'" :size="13" :stroke-width="2" class="agents-genui-workbench__menu-check" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="agents-genui-workbench__menu-item"
              role="menuitemradio"
              :aria-checked="viewport === 'tablet'"
              @click="selectViewport('tablet')"
            >
              <Tablet :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-genui-workbench__menu-text">Tablet (768px)</span>
              <Check v-if="viewport === 'tablet'" :size="13" :stroke-width="2" class="agents-genui-workbench__menu-check" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="agents-genui-workbench__menu-item"
              role="menuitemradio"
              :aria-checked="viewport === 'mobile'"
              @click="selectViewport('mobile')"
            >
              <Smartphone :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-genui-workbench__menu-text">Mobile (375px)</span>
              <Check v-if="viewport === 'mobile'" :size="13" :stroke-width="2" class="agents-genui-workbench__menu-check" aria-hidden="true" />
            </button>
            <div class="agents-genui-workbench__menu-sep" role="separator" />
            <button
              type="button"
              class="agents-genui-workbench__menu-item"
              role="menuitem"
              @click="copyHtml"
            >
              <Check v-if="copied" :size="14" :stroke-width="2" aria-hidden="true" />
              <Copy v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-genui-workbench__menu-text">{{ copied ? 'Copied HTML' : 'Copy HTML' }}</span>
            </button>
            <button
              v-if="canBuildAsApp"
              type="button"
              class="agents-genui-workbench__menu-item"
              role="menuitem"
              @click="triggerBuildAsApp"
            >
              <Rocket :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="agents-genui-workbench__menu-text">Build as App</span>
            </button>
          </div>
        </div>
        <button
          type="button"
          class="agents-genui-workbench__icon-btn"
          data-testid="generative-ui-reload"
          title="Reload preview"
          aria-label="Reload preview"
          @click="reloadFrame"
        >
          <RotateCw :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </div>
    </header>
    <div class="agents-genui-workbench__stage" :class="{ 'is-framed': viewport !== 'full' }">
      <div class="agents-genui-workbench__frame-wrap" :class="{ 'is-framed': viewport !== 'full' }" :style="stageWidthStyle">
        <iframe
          :key="frameKey"
          ref="frame"
          class="agents-genui-workbench__frame"
          :title="ui.title"
          :sandbox="MCP_APP_SANDBOX"
          referrerpolicy="no-referrer"
          credentialless
        />
      </div>
    </div>
  </section>

  <AIHoverDetailCard
    v-if="mode === 'inline'"
    :open="hoverOpen"
    :anchor-rect="hoverAnchorRect"
    :title="ui.title"
    :subtitle="hoverSubtitle"
    :description="hoverDescription"
    :action-label="hoverActionLabel || undefined"
    test-id="generative-ui-hover-card"
    @mouseenter="cancelHoverClose"
    @mouseleave="scheduleHoverClose"
    @action="triggerHoverAction"
    @close="closeHover"
  />
</template>
