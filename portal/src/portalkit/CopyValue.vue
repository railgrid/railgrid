<script setup lang="ts">
import { Check, Copy } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import { useClipboardFeedback } from './useClipboardFeedback'


const props = defineProps<{
  value: string
  displayValue?: string
  label: string
  tooltip?: string
  selectAll?: boolean
  multiline?: boolean
  scope?: unknown
}>()

const button = ref<HTMLButtonElement | null>(null)
defineExpose({ focus: (options?: FocusOptions) => button.value?.focus(options) })

const { copy, copiedField, pendingField, errors } = useClipboardFeedback(
  () => [props.value, props.label, props.scope],
)
const copyError = computed(() => errors.value.code)
const shownDisplay = computed(() => props.displayValue?.trim() || '')
</script>

<template>
  <span class="k-copy-value" :class="{ 'k-copy-value--multiline': multiline }">
    <span class="k-copy-value__line">
      <pre
        v-if="multiline"
        class="k-copy-value__text k-copy-value__text--multiline"
        :class="{ 'k-copy-value__text--select-all': selectAll }"
        :title="!copyError && shownDisplay && shownDisplay !== value ? value : undefined"
      ><code>{{ copyError || !shownDisplay ? value : shownDisplay }}</code></pre>
      <code
        v-else
        class="k-copy-value__text"
        :class="{ 'k-copy-value__text--select-all': selectAll }"
        :title="!copyError && shownDisplay && shownDisplay !== value ? value : undefined"
      >{{ copyError || !shownDisplay ? value : shownDisplay }}</code>
      <button
        ref="button"
        type="button"
        class="k-icon-action k-icon-action--quiet"
        :aria-label="label"
        :aria-disabled="pendingField !== null || undefined"
        :aria-busy="pendingField !== null || undefined"
        :data-k-tip="copiedField ? 'Copied' : (tooltip || label)"
        @click.stop="copy(value, 'code', 'Could not copy. Select the value to copy it.')"
      >
        <Check v-if="copiedField" class="k-copy-value__copied" :stroke-width="1.75" aria-hidden="true" />
        <Copy v-else :stroke-width="1.75" aria-hidden="true" />
      </button>
    </span>
    <span class="k-copy-value__status" :class="{ 'k-copy-value__status--error': copyError }" role="status" aria-atomic="true">{{ copyError || (copiedField ? 'Copied' : '') }}</span>
  </span>
</template>
