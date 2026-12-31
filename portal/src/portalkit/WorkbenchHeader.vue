<!--
  Shared 48px Row-1 titlebar for non-chat full-bleed workbenches and item
  editors. Supports both the Library -> Full-Bleed Editor pattern (backLabel +
  inline editable title + SaveStatus) and the Top-Level Persistent Workbench
  pattern (mobile navigation drawer trigger + optional #center switcher/tabs +
  focusMode hiding).
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useSlots, watch, type Component } from 'vue'
import { PanelLeftOpen } from 'lucide-vue-next'
import ActionMenu, { type ActionMenuItem } from './ActionMenu.vue'
import { useProvidedAgentThreadReturn } from './agentThreadReturn'
import ResourceBackLink from './ResourceBackLink.vue'
import { useDockButtons, useShellNavigation } from './workbenchChrome'

const COMPACT_CONTAINER_WIDTH_PX = 720

const props = withDefaults(defineProps<{
  title?: string
  backLabel?: string
  backHref?: string
  /** Keeps the back link in place but inert while the workbench is busy. */
  backDisabled?: boolean
  /** Optional leave guard run before claiming agent-thread return navigation. */
  beforeThreadReturn?: () => boolean | Promise<boolean>
  editableTitle?: boolean
  /**
   * `inline` renames in the header itself. `external` emits `editTitle` so the
   * workbench can focus an in-canvas title editor instead.
   */
  titleEditMode?: 'inline' | 'external'
  /** Accessible name for the title button; the visible title is used otherwise. */
  titleLabel?: string
  titlePlaceholder?: string
  /** Optional single primary CTA rendered at the right edge (before overflow). */
  primaryLabel?: string
  primaryIcon?: Component
  primaryDisabled?: boolean
  /** Set when the primary button controls a dialog or popover. */
  primaryExpanded?: boolean
  primaryAriaLabel?: string
  overflowItems?: readonly ActionMenuItem[]
  overflowLabel?: string
  /** What is being edited, for workspace dock button labels. */
  dockSubject?: string
  /**
   * Controls visibility of the narrow-viewport (< 768px) console drawer
   * trigger: `auto` shows it when there is no `backLabel`.
   */
  mobileNav?: 'auto' | 'always' | 'never'
  /** Optional override for the injected ctx.openNavigation handler. */
  openNavigation?: () => void
  /** Explicit compact override; when omitted, tracked via ResizeObserver. */
  compact?: boolean
  /** Distraction-free collapse; restore affordances remain caller-owned. */
  focusMode?: boolean
  ariaLabel?: string
}>(), {
  title: '',
  backLabel: '',
  backHref: '#',
  backDisabled: false,
  beforeThreadReturn: undefined,
  editableTitle: false,
  titleEditMode: 'inline',
  titleLabel: undefined,
  titlePlaceholder: undefined,
  primaryLabel: '',
  primaryIcon: undefined,
  primaryDisabled: false,
  primaryExpanded: undefined,
  primaryAriaLabel: undefined,
  overflowItems: () => [],
  overflowLabel: 'More actions',
  dockSubject: 'item',
  mobileNav: 'auto',
  openNavigation: undefined,
  compact: undefined,
  focusMode: false,
  ariaLabel: undefined,
})

// `back` intentionally emits no MouseEvent payload so callers using
// isPlainClick()-guarded route helpers never swallow already-prevented clicks.
const emit = defineEmits<{
  back: []
  rename: [title: string]
  editTitle: []
  primary: [event: MouseEvent]
  selectOverflow: [id: string]
}>()

const slots = useSlots()
const providedThreadReturn = useProvidedAgentThreadReturn()
const providedDocks = useDockButtons()
const injectedNav = useShellNavigation()

const wrapRef = ref<HTMLElement | null>(null)
const titleInput = ref<HTMLInputElement | null>(null)
const titleButton = ref<HTMLButtonElement | null>(null)
const primaryButton = ref<HTMLButtonElement | null>(null)

const editing = ref(false)
const draftTitle = ref(props.title)
const observedCompact = ref(false)
let resizeObserver: ResizeObserver | null = null

const docks = computed(() => providedDocks?.value ?? [])
const resolvedOpenNav = computed(() => props.openNavigation ?? injectedNav?.value)
const threadReturn = computed(() => providedThreadReturn?.value)
const showBackLink = computed(() => Boolean(props.backLabel) || Boolean(threadReturn.value))
const showMobileNav = computed(() =>
  Boolean(resolvedOpenNav.value) &&
  (props.mobileNav === 'always' || (props.mobileNav === 'auto' && !showBackLink.value)),
)
const effectiveCompact = computed(() =>
  props.compact !== undefined ? props.compact : observedCompact.value,
)
const hasTitleSection = computed(() =>
  Boolean(slots['kind-icon'] || slots['title-prefix'] || slots.title || props.title || props.editableTitle || slots['title-suffix']),
)
const showStartDivider = computed(() =>
  (showBackLink.value || Boolean(slots.leading)) && (hasTitleSection.value || Boolean(slots.status)),
)

watch(() => props.title, value => {
  if (!editing.value) draftTitle.value = value
})

function startEditing(): void {
  if (!props.editableTitle) return
  if (props.titleEditMode === 'external') {
    emit('editTitle')
    return
  }
  draftTitle.value = props.title
  editing.value = true
  void nextTick(() => {
    titleInput.value?.focus()
    titleInput.value?.select()
  })
}

function commitTitle(restoreFocus = false): void {
  if (!editing.value) return
  const nextTitle = draftTitle.value.trim()
  editing.value = false
  if (nextTitle && nextTitle !== props.title) emit('rename', nextTitle)
  else draftTitle.value = props.title
  if (restoreFocus) void nextTick(() => titleButton.value?.focus())
}

function cancelTitle(): void {
  editing.value = false
  draftTitle.value = props.title
  void nextTick(() => titleButton.value?.focus())
}

function handleTitleKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter') {
    event.preventDefault()
    commitTitle(true)
  } else if (event.key === 'Escape') {
    event.preventDefault()
    cancelTitle()
  }
}

onMounted(() => {
  if (typeof ResizeObserver === 'undefined' || !wrapRef.value) return
  resizeObserver = new ResizeObserver(entries => {
    const entry = entries[0]
    if (!entry) return
    observedCompact.value = entry.contentRect.width < COMPACT_CONTAINER_WIDTH_PX
  })
  resizeObserver.observe(wrapRef.value)
})

onBeforeUnmount(() => {
  resizeObserver?.disconnect()
  resizeObserver = null
})

defineExpose({ focusTitleEditor: startEditing, primaryButton })
</script>

<template>
  <div
    ref="wrapRef"
    class="k-workbench-header-wrap"
    :class="{ 'k-workbench-header-wrap--focus': focusMode }"
    :aria-hidden="focusMode ? 'true' : undefined"
    :inert="focusMode || undefined"
  >
    <header
      class="k-workbench-header"
      :class="{
        'k-workbench-header--compact': effectiveCompact,
        'k-workbench-header--has-center': Boolean($slots.center),
      }"
      :aria-label="ariaLabel || undefined"
    >
      <div class="k-workbench-header__start">
        <button
          v-if="showMobileNav"
          type="button"
          class="k-tool-btn k-workbench-header__nav"
          aria-label="Open navigation"
          title="Open navigation"
          @click="resolvedOpenNav?.()"
        >
          <PanelLeftOpen :size="16" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <slot name="leading" :compact="effectiveCompact" />
        <ResourceBackLink
          v-if="showBackLink"
          :href="backHref"
          :icon-only="effectiveCompact"
          :disabled="backDisabled"
          :before-thread-return="beforeThreadReturn"
          @back="emit('back')"
        >
          {{ backLabel || 'Back' }}
        </ResourceBackLink>
        <span v-if="showStartDivider" class="k-workbench-header__divider" aria-hidden="true" />
        <span v-if="$slots['kind-icon']" class="k-workbench-header__kind" aria-hidden="true">
          <slot name="kind-icon" />
        </span>
        <slot name="title-prefix" :compact="effectiveCompact" />
        <slot
          name="title"
          :compact="effectiveCompact"
          :editing="editing"
          :start-editing="startEditing"
        >
          <input
            v-if="editing"
            ref="titleInput"
            v-model="draftTitle"
            type="text"
            class="k-workbench-header__title-input"
            :placeholder="titlePlaceholder"
            aria-label="Title"
            @keydown="handleTitleKeydown"
            @blur="commitTitle(false)"
          />
          <button
            v-else-if="editableTitle"
            ref="titleButton"
            type="button"
            class="k-workbench-header__title"
            :class="{ 'k-workbench-header__title--placeholder': !title }"
            :title="titleEditMode === 'inline' ? 'Click to rename' : (title || titlePlaceholder || 'Untitled')"
            :aria-label="titleLabel"
            @click="startEditing"
          >
            {{ title || titlePlaceholder || 'Untitled' }}
          </button>
          <span v-else-if="title" class="k-workbench-header__title k-workbench-header__title--static">
            {{ title }}
          </span>
        </slot>
        <slot name="title-suffix" :compact="effectiveCompact" />
        <slot name="status" :compact="effectiveCompact" />
      </div>

      <div v-if="$slots.center" class="k-workbench-header__center">
        <slot name="center" :compact="effectiveCompact" />
      </div>

      <div class="k-workbench-header__end">
        <slot name="presence" :compact="effectiveCompact" />
        <slot name="actions" :compact="effectiveCompact" />
        <button
          v-for="dock in docks"
          :key="dock.addon"
          type="button"
          class="k-btn k-btn--ghost"
          :aria-label="`Open ${dock.displayName} for this ${dockSubject}`"
          @click="dock.open()"
        >
          {{ dock.displayName }}
        </button>
        <slot name="primary" :compact="effectiveCompact">
          <button
            v-if="primaryLabel"
            ref="primaryButton"
            type="button"
            class="k-btn k-btn--primary k-workbench-header__primary"
            :disabled="primaryDisabled"
            :aria-label="primaryAriaLabel"
            :aria-expanded="primaryExpanded === undefined ? undefined : primaryExpanded"
            @click="emit('primary', $event)"
          >
            <component v-if="primaryIcon" :is="primaryIcon" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ primaryLabel }}</span>
          </button>
        </slot>
        <slot name="overflow" :compact="effectiveCompact">
          <ActionMenu
            v-if="overflowItems.length"
            quiet
            :label="overflowLabel"
            :items="overflowItems"
            @select="emit('selectOverflow', $event)"
          />
        </slot>
      </div>
    </header>
  </div>
</template>
