<script setup lang="ts">
// A manifest as its author writes it. The hub reads YAML and answers in it,
// so what is saved is exactly the text here.
import { Loader2 } from 'lucide-vue-next'
import InlineNotification from '@/portalkit/InlineNotification.vue'

const model = defineModel<string>({ required: true })

withDefaults(defineProps<{
  // What the manifest is, for the field's label.
  label: string
  saveLabel?: string
  busy?: boolean
  // Why the last save was refused, in the hub's words.
  error?: string
  rows?: number
}>(), { saveLabel: 'Save', busy: false, error: '', rows: 18 })

const emit = defineEmits<{ save: []; cancel: [] }>()
</script>

<template>
  <form class="flex min-w-0 flex-col gap-2" @submit.prevent="emit('save')">
    <label class="block min-w-0">
      <span class="k-eyebrow">{{ label }}</span>
      <textarea
        v-model="model"
        class="k-input mt-1 w-full font-mono text-[12px] leading-relaxed"
        :rows="rows"
        wrap="off"
        spellcheck="false"
        autocapitalize="off"
        autocomplete="off"
        :aria-invalid="!!error || undefined"
      />
    </label>
    <InlineNotification v-if="error" tone="error" title="Not saved" :message="error" announce="assertive" />
    <div class="flex flex-wrap gap-2">
      <button type="submit" class="k-btn k-btn--primary text-[12px]" :disabled="busy || !model.trim()">
        <Loader2 v-if="busy" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
        {{ saveLabel }}
      </button>
      <button type="button" class="k-btn k-btn--ghost text-[12px]" :disabled="busy" @click="emit('cancel')">Cancel</button>
    </div>
  </form>
</template>
