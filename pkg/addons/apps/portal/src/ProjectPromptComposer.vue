<script setup lang="ts">
// v1's AssistantPreProjectComposer, the landing composer's box, without its
// attachments: v2 serves no `attachments` verb, so a new project starts from
// text only. The box, the textarea and the actions row are v1's.
import { ref } from 'vue'

withDefaults(defineProps<{
  modelValue: string
  inputId?: string
  placeholder?: string
  disabled?: boolean
}>(), {
  inputId: 'project-prompt',
  placeholder: 'Describe the app, dashboard, workflow, or API you want to build…',
  disabled: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  submit: []
}>()

const editorRef = ref<HTMLTextAreaElement | null>(null)

function focus() {
  editorRef.value?.focus()
}

defineExpose({ focus })
</script>

<template>
  <div class="relative flex min-h-[132px] flex-col rounded-lg border border-border-subtle bg-surface-raised shadow-sm transition focus-within:border-accent/50">
    <textarea
      ref="editorRef"
      :id="inputId"
      :value="modelValue"
      class="min-h-[72px] w-full flex-1 resize-none border-0 bg-transparent px-5 pb-2 pt-4 text-[16px] leading-7 text-text-primary outline-none placeholder:text-text-secondary md:text-[14px]"
      :placeholder="placeholder"
      :disabled="disabled"
      @input="emit('update:modelValue', ($event.target as HTMLTextAreaElement).value)"
      @keydown.ctrl.enter.prevent="emit('submit')"
      @keydown.meta.enter.prevent="emit('submit')"
    />
    <div class="mt-auto flex min-w-0 items-end gap-2 px-2 pb-2">
      <div class="flex min-w-0 items-center gap-0.5">
        <slot name="leading" />
      </div>
      <div class="ml-auto flex min-w-0 flex-wrap items-center justify-end gap-1">
        <slot name="actions" />
      </div>
    </div>
  </div>
</template>
