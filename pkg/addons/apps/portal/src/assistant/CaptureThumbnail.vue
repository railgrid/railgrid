<script setup lang="ts">
// The screenshot a preview check took (the action row's capture), read from
// the project's attachments as the viewer. v1 never kept the pixels; v2
// stores them with the turn.
import { inject, onBeforeUnmount, ref, watch } from 'vue'
import { ImageOff, Loader2 } from 'lucide-vue-next'
import { ATTACHMENT_LOADER } from './attachments'
import type { Capture } from './types'

const props = defineProps<{ capture: Capture }>()
const load = inject(ATTACHMENT_LOADER, null)

const url = ref('')
const state = ref<'loading' | 'ready' | 'error'>('loading')
let controller: AbortController | null = null

function release(): void {
  controller?.abort()
  controller = null
  if (url.value) URL.revokeObjectURL(url.value)
  url.value = ''
}

watch(() => props.capture.attachmentID, async id => {
  release()
  if (!id || !load) {
    state.value = 'error'
    return
  }
  const current = new AbortController()
  controller = current
  state.value = 'loading'
  try {
    const blob = await load(id, current.signal)
    if (controller !== current) return
    url.value = URL.createObjectURL(blob)
    state.value = 'ready'
  } catch {
    if (controller === current) state.value = 'error'
  }
}, { immediate: true })

onBeforeUnmount(release)
</script>

<template>
  <figure class="app-studio-capture mt-1.5" :aria-busy="state === 'loading'">
    <a v-if="state === 'ready'" :href="url" target="_blank" rel="noopener" class="block w-fit rounded-md border border-border-subtle bg-surface focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40" title="Open the full screenshot">
      <img :src="url" alt="Screenshot of the development preview" class="app-studio-capture-image block rounded-md" />
    </a>
    <div v-else-if="state === 'loading'" class="app-studio-capture-placeholder flex items-center justify-center rounded-md border border-border-subtle bg-surface text-text-muted" role="status">
      <Loader2 class="k-spin h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
      <span class="sr-only">Loading screenshot</span>
    </div>
    <div v-else class="app-studio-capture-placeholder flex items-center justify-center gap-1.5 rounded-md border border-border-subtle bg-surface text-[11px] text-text-muted">
      <ImageOff class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
      Screenshot unavailable
    </div>
    <figcaption class="mt-1 text-[11px] text-text-muted">Preview screenshot</figcaption>
  </figure>
</template>

<style scoped>
.app-studio-capture-image {
  max-height: 160px;
  max-width: min(100%, 280px);
  object-fit: contain;
}
.app-studio-capture-placeholder {
  height: 96px;
  width: min(100%, 180px);
}
</style>
