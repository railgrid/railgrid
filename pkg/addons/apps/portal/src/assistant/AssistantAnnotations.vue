<script setup lang="ts">
// The preview annotations of a message (v1's AssistantMessageAnnotations):
// the element each points at, on which page, and the person's note. In the
// composer they are drafts: each says whether its picture was taken and can
// be removed. The pictures themselves are the message's image attachments.
import { Camera, CameraOff, Loader2, MousePointerClick, X } from 'lucide-vue-next'
import { annotationLabel, type DraftAnnotation, type PreviewAnnotation } from '../annotations'

const props = defineProps<{
  annotations?: PreviewAnnotation[]
  drafts?: DraftAnnotation[]
}>()
const emit = defineEmits<{ remove: [id: string] }>()

function rows(): Array<{ annotation: PreviewAnnotation; draft?: DraftAnnotation }> {
  if (props.drafts) return props.drafts.map(draft => ({ annotation: draft.annotation, draft }))
  return (props.annotations ?? []).map(annotation => ({ annotation }))
}
</script>

<template>
  <ul class="grid gap-1.5" :aria-label="drafts ? 'Preview annotations to send' : 'Preview annotations'">
    <li
      v-for="(row, index) in rows()"
      :key="row.annotation.id"
      class="flex min-w-0 items-start gap-2 rounded-md border border-border-subtle bg-surface px-2.5 py-1.5 text-[12px]"
      :data-annotation-id="row.annotation.id"
    >
      <span class="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-accent/10 text-[11px] font-semibold text-accent" aria-hidden="true">{{ index + 1 }}</span>
      <div class="min-w-0 flex-1">
        <div class="flex min-w-0 items-center gap-1.5 text-text-secondary">
          <MousePointerClick class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          <span class="truncate font-medium">{{ annotationLabel(row.annotation) }}</span>
        </div>
        <p class="mt-0.5 whitespace-pre-wrap break-words text-text-primary [overflow-wrap:anywhere]">{{ row.annotation.comment }}</p>
        <p v-if="row.draft" class="mt-0.5 flex items-center gap-1 text-[11px] text-text-muted" role="status">
          <template v-if="row.draft.capture.state === 'pending'">
            <Loader2 class="k-spin h-3 w-3" :stroke-width="1.75" aria-hidden="true" />Taking a picture of the element…
          </template>
          <template v-else-if="row.draft.capture.state === 'ready'">
            <Camera class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />Picture attached
          </template>
          <template v-else>
            <CameraOff class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" /><span :title="row.draft.capture.error">No picture: sent as a description</span>
          </template>
        </p>
      </div>
      <button
        v-if="row.draft"
        type="button"
        class="k-btn k-btn--ghost k-btn--sm shrink-0"
        :aria-label="`Remove annotation ${index + 1}`"
        @click="emit('remove', row.annotation.id)"
      >
        <X class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </li>
  </ul>
</template>
