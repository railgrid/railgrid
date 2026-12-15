<script setup lang="ts">
import { computed, onBeforeUnmount, useAttrs, watch } from 'vue'
import { ArrowLeft } from 'lucide-vue-next'
import { useProvidedAgentThreadReturn } from './agentThreadReturn'

defineOptions({ inheritAttrs: false })

const props = withDefaults(defineProps<{
  /** The collection URL used when the Vue route handler is unavailable. */
  href: string
  /** Prevents the in-app event and native fallback while the resource is busy. */
  disabled?: boolean
  /** Render the compact icon-only control used in conversation headers. */
  iconOnly?: boolean
  /** Optional leave guard run before claiming thread return navigation proceeds. */
  beforeThreadReturn?: () => boolean | Promise<boolean>
}>(), {
  disabled: false,
  iconOnly: false,
  beforeThreadReturn: undefined,
})

const emit = defineEmits<{
  back: [event: MouseEvent]
}>()

const attrs = useAttrs()
const providedThreadReturn = useProvidedAgentThreadReturn()
const threadReturn = computed(() => providedThreadReturn?.value)
let activeRelease: (() => void) | void
let threadReturnPending = false

watch(threadReturn, value => {
  activeRelease?.()
  activeRelease = value?.claim()
}, { immediate: true, flush: 'sync' })

onBeforeUnmount(() => {
  activeRelease?.()
  activeRelease = undefined
})

const threadReturnAttrs = computed(() => {
  const {
    'aria-label': _ariaLabel,
    title: _title,
    onClick: _onClick,
    onAuxclick: _onAuxclick,
    ...rest
  } = attrs
  return rest
})
const threadReturnAriaLabel = computed(() => (
  props.iconOnly || attrs['aria-label'] ? 'Back to agent thread' : undefined
))
const threadReturnTitle = computed(() => (
  props.iconOnly || attrs.title ? 'Back to agent thread' : undefined
))

function handleClick(event: MouseEvent): void {
  // A disabled anchor keeps its real href for inspection, but is removed from
  // the tab order and must not navigate or hand control to its route owner
  // for any kind of click.
  if (props.disabled) {
    event.preventDefault()
    return
  }

  // Preserve ordinary link affordances for modified and non-primary clicks:
  // Cmd/Ctrl-click opens the real href in another context, while middle- and
  // secondary-click retain the browser's native menu/tab behavior. Only an
  // unmodified primary activation belongs to the in-app back event.
  if (
    event.button !== 0 ||
    event.metaKey ||
    event.ctrlKey ||
    event.shiftKey ||
    event.altKey
  ) return

  // Keep the real href as a no-JavaScript/browser fallback, but let the Vue
  // route owner handle an active click in the mounted application.
  event.preventDefault()
  if (threadReturn.value) {
    const active = threadReturn.value
    const guard = props.beforeThreadReturn
    if (!guard) {
      active.navigate()
      return
    }
    if (threadReturnPending) return
    threadReturnPending = true
    void (async () => {
      try {
        if ((await guard()) && threadReturn.value === active) {
          active.navigate()
        }
      } finally {
        threadReturnPending = false
      }
    })()
    return
  }
  emit('back', event)
}

function handleAuxClick(event: MouseEvent): void {
  // Middle-button activation is dispatched as `auxclick`, not `click`, in
  // modern browsers. Keep native new-tab behavior for active links while
  // ensuring an aria-disabled back action cannot navigate around its guard.
  if (props.disabled) event.preventDefault()
}
</script>

<template>
  <a
    v-if="threadReturn"
    v-bind="threadReturnAttrs"
    :class="['k-btn k-btn--ghost k-back-action', { 'k-back-action--icon-only': iconOnly }]"
    :href="threadReturn.href"
    :aria-label="threadReturnAriaLabel"
    :title="threadReturnTitle"
    :aria-disabled="disabled ? 'true' : undefined"
    :tabindex="disabled ? -1 : undefined"
    @click="handleClick"
    @auxclick="handleAuxClick"
  >
    <ArrowLeft :size="14" :stroke-width="1.75" aria-hidden="true" />
    <template v-if="!iconOnly">Back to agent thread</template>
  </a>
  <a
    v-else
    v-bind="attrs"
    :class="['k-btn k-btn--ghost k-back-action', { 'k-back-action--icon-only': iconOnly }]"
    :href="href"
    :aria-disabled="disabled ? 'true' : undefined"
    :tabindex="disabled ? -1 : undefined"
    @click="handleClick"
    @auxclick="handleAuxClick"
  >
    <ArrowLeft :size="14" :stroke-width="1.75" aria-hidden="true" />
    <slot v-if="!iconOnly">Back</slot>
  </a>
</template>
