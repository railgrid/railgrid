<script setup lang="ts">
// One assistant reply of the project conversation: its Markdown, with the
// reply's resource citations resolved (@portal/agentkit/resourceCitations)
// and listed under it. A citation opens the add-on page of an object a tool
// of this conversation read; anything else it names stays text.
import { computed } from 'vue'
import AIResourceReferences from '@portal/agentkit/AIResourceReferences.vue'
import { renderResourceCitations, type CitedResource, type RenderResourceCitationsOptions } from '@portal/agentkit/resourceCitations'
import { followAddonTarget } from '@portal/addons/addonLinks'
import { renderAssistantMarkdown } from './markdown'

const props = defineProps<{
  content: string
  streaming?: boolean
  /** Evidence and routes for resource citations; absent disables them. */
  resourceCitations?: RenderResourceCitationsOptions
}>()

// markdown-it renders with raw HTML off, so the model cannot write a link
// that claims to be a resolved citation: only rendering marks one.
const rendered = computed(() => {
  const html = renderAssistantMarkdown(props.content)
  return props.resourceCitations ? renderResourceCitations(html, props.resourceCitations) : { html, references: [] as CitedResource[] }
})

function open(reference: CitedResource, event: MouseEvent): void {
  followAddonTarget(props.resourceCitations?.ctx, reference.target, event)
}

function onClick(event: MouseEvent): void {
  if (!(event.target instanceof Element)) return
  const link = event.target.closest<HTMLAnchorElement>('a[data-railgrid-citation]')
  const reference = link && rendered.value.references.find(item => item.ref === link.dataset.railgridCitation)
  if (reference) open(reference, event)
}
</script>

<template>
  <div
    class="k-ai-prose"
    :role="streaming ? 'status' : undefined"
    :aria-live="streaming ? 'polite' : undefined"
    aria-atomic="false"
    @click="onClick"
    v-html="rendered.html"
  />
  <AIResourceReferences v-if="rendered.references.length && !streaming" class="mt-2" :references="rendered.references" @navigate="open" />
</template>
