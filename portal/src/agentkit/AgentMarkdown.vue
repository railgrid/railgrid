<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AgentMarkdown renders assistant Markdown through the hardened DOMPurify + Marked
  pipeline, resolves verified #resource=o_... citations against workspace routes,
  handles SPA citation clicks via ctx.navigateTo, and wires code-block copy buttons.
-->
<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { followAddonTarget } from '../addons/addonLinks'
import AIResourceReferences from './AIResourceReferences.vue'
import { attachCodeCopy, renderAssistantReply, sanitizedMarkdown } from './markdown'
import type { CitedObject, CitedResource, ResourceCitationContext } from './resourceCitations'
import { ensureAgentUIStyles } from './styles'
import { useResourceRouteCatalog } from './useResourceRouteCatalog'

const props = withDefaults(defineProps<{
  content: string
  citationIndex?: ReadonlyMap<string, CitedObject | null>
  ctx?: ResourceCitationContext | null
  returnTo?: string
  showReferences?: boolean
  codeCopy?: boolean
}>(), {
  citationIndex: undefined,
  ctx: undefined,
  returnTo: undefined,
  showReferences: true,
  codeCopy: true,
})

const emit = defineEmits<{
  navigate: [reference: CitedResource, event: MouseEvent]
}>()

ensureAgentUIStyles()

const wrapRef = ref<HTMLElement | null>(null)
const catalog = useResourceRouteCatalog(() => props.ctx)

const rendered = computed(() => {
  if (props.citationIndex && props.citationIndex.size > 0) {
    return renderAssistantReply(props.content, {
      index: props.citationIndex,
      catalog: catalog.value,
      ctx: props.ctx,
      returnTo: props.returnTo,
    })
  }
  return {
    html: sanitizedMarkdown(props.content),
    references: [] as CitedResource[],
  }
})

const renderedHtml = computed(() => rendered.value.html)
const references = computed(() => rendered.value.references)

function navigateReference(reference: CitedResource, event: MouseEvent): void {
  emit('navigate', reference, event)
  followAddonTarget(props.ctx, reference.target, event)
}

function onBodyClick(event: MouseEvent): void {
  const target = event.target instanceof Element
    ? event.target.closest<HTMLAnchorElement>('a[data-railgrid-citation]')
    : null
  if (!target) return
  const refID = target.dataset.railgridCitation
  if (!refID) return
  const cited = references.value.find(item => item.ref === refID)
  if (!cited) return
  navigateReference(cited, event)
}

function syncCodeCopy(): void {
  if (!props.codeCopy || !wrapRef.value) return
  attachCodeCopy(wrapRef.value, '.k-ai-markdown pre')
}

onMounted(() => {
  void nextTick(syncCodeCopy)
})

watch(renderedHtml, () => {
  void nextTick(syncCodeCopy)
})

defineExpose({ references })
</script>

<template>
  <div ref="wrapRef" class="k-ai-markdown-wrap">
    <div
      class="k-ai-markdown k-ai-prose"
      @click="onBodyClick"
      v-html="renderedHtml"
    />
    <div v-if="showReferences && references.length" class="k-ai-markdown__references">
      <slot name="references" :references="references" :navigate="navigateReference">
        <AIResourceReferences :references="references" @navigate="navigateReference" />
      </slot>
    </div>
  </div>
</template>
