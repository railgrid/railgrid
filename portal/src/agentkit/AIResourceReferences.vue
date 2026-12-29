<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIResourceReferences lists the objects a reply cited (resourceCitations.ts)
  behind one "References" control under the message. Each opens the add-on
  page that shows it; the host decides how (navigate).
-->
<script setup lang="ts">
import { nextTick, useId, watch } from 'vue'
import { ArrowUpRight, Link2 } from 'lucide-vue-next'
import { ensureAgentUIStyles } from '../agentkit/styles'
import { useAnchoredPopover, usePopupHosting } from '../portalkit/useAnchoredPopover'
import { isEscapeDismissEvent } from '../portalkit/focusTrap'
import { citedObjectDisplayName, type CitedResource } from '../agentkit/resourceCitations'

defineProps<{
  references: readonly CitedResource[]
}>()

const emit = defineEmits<{
  navigate: [reference: CitedResource, event: MouseEvent]
}>()

const panelID = `k-ai-resource-references-${useId()}`
const { open, triggerRef, panelRef, panelStyle, close, updatePosition } = useAnchoredPopover({ width: 340 })
const { host, modalPopover, reset, promote } = usePopupHosting(triggerRef)

function links(): HTMLAnchorElement[] {
  return [...(panelRef.value?.querySelectorAll<HTMLAnchorElement>('a[href]') ?? [])]
}

async function toggle(): Promise<void> {
  if (open.value) {
    close({ restoreFocus: true })
    return
  }
  reset()
  open.value = true
  await nextTick()
  if (!open.value) return
  if (!promote(panelRef.value)) await nextTick()
  if (!open.value) return
  updatePosition()
  links()[0]?.focus()
}

function onKeydown(event: KeyboardEvent): void {
  if (isEscapeDismissEvent(event) && open.value) {
    event.preventDefault()
    event.stopPropagation()
    close({ restoreFocus: true })
  } else if (event.key === 'Tab' && open.value) {
    const items = links()
    if (event.target === (event.shiftKey ? items[0] : items[items.length - 1])) {
      close()
      triggerRef.value?.focus()
      // Shift+Tab returns to the trigger. Forward Tab continues from it.
      if (event.shiftKey) event.preventDefault()
    }
  }
}

function onNavigate(reference: CitedResource, event: MouseEvent): void {
  emit('navigate', reference, event)
  if (!event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey && event.button === 0) {
    close({ restoreFocus: true })
  }
}

watch(open, (isOpen, _, onCleanup) => {
  if (!isOpen) return
  function dismissOutside(event: Event): void {
    if (!open.value || !(event.target instanceof Node)) return
    if (triggerRef.value?.contains(event.target) || panelRef.value?.contains(event.target)) return
    close()
  }
  document.addEventListener('pointerdown', dismissOutside, true)
  document.addEventListener('focusin', dismissOutside, true)
  onCleanup(() => {
    document.removeEventListener('pointerdown', dismissOutside, true)
    document.removeEventListener('focusin', dismissOutside, true)
  })
})

ensureAgentUIStyles()
</script>

<template>
  <button
    ref="triggerRef"
    type="button"
    class="k-ai-resource-references__trigger k-ai-message-hover-action"
    :aria-expanded="open"
    aria-haspopup="dialog"
    :aria-controls="open ? panelID : undefined"
    @click="toggle"
    @keydown="onKeydown"
  >
    <Link2 :size="14" aria-hidden="true" />
    References ({{ references.length }})
  </button>
  <Teleport :to="host">
    <section
      v-if="open"
      :id="panelID"
      ref="panelRef"
      class="k-ai-resource-references__panel"
      :style="panelStyle"
      :popover="modalPopover ? 'manual' : undefined"
      role="dialog"
      :aria-labelledby="`${panelID}-title`"
      @keydown="onKeydown"
    >
      <h2 :id="`${panelID}-title`">Referenced resources</h2>
      <ul>
        <li v-for="ref in references" :key="ref.ref">
          <a
            :href="ref.href"
            class="k-ai-resource-chip"
            :title="`Open ${ref.label} ${citedObjectDisplayName(ref.object)} in ${ref.addonDisplayName}`"
            @click="onNavigate(ref, $event)"
          >
            <span class="k-ai-resource-chip__name">{{ citedObjectDisplayName(ref.object) }}</span>
            <span class="k-ai-resource-chip__context">{{ ref.label }} · {{ ref.addonDisplayName }}</span>
            <ArrowUpRight class="k-ai-resource-chip__arrow" :size="12" aria-hidden="true" />
          </a>
        </li>
      </ul>
    </section>
  </Teleport>
</template>
