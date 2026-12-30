<!-- Shared collapsible Connection name disclosure used across Screens 7, 8,
     and 13 of ProviderEditor. -->
<script setup lang="ts">
import { ChevronRight } from 'lucide-vue-next'

withDefaults(defineProps<{
  name: string
  open: boolean
  summaryName: string
  placeholder: string
  disabled?: boolean
  invalid?: boolean
}>(), {
  disabled: false,
  invalid: false,
})

const emit = defineEmits<{
  'update:name': [value: string]
  'update:open': [value: boolean]
  touched: []
}>()
</script>

<template>
  <details
    class="ai-details"
    :open="open"
    @toggle="emit('update:open', ($event.target as HTMLDetailsElement).open)"
  >
    <summary>
      <ChevronRight :size="13" :stroke-width="2" class="ai-details__chevron" aria-hidden="true" />
      <span>Connection name · <code>{{ summaryName }}</code></span>
    </summary>
    <label for="provider-connection-name" class="k-model-form-field ai-details__body ai-input-bounded">
      <input
        id="provider-connection-name"
        :value="name"
        class="k-input ai-mono"
        :placeholder="placeholder"
        :disabled="disabled"
        maxlength="253"
        autocomplete="off"
        :aria-invalid="invalid"
        @input="emit('update:name', ($event.target as HTMLInputElement).value); emit('touched')"
      >
      <span class="k-model-form-hint">Lowercase letters, numbers, and hyphens.</span>
    </label>
  </details>
</template>
