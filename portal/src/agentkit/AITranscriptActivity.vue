<!-- Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/... -->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ArrowRightLeft, BookOpen, ChevronRight, Folder, GitCommitHorizontal, Globe, Image, Loader2, Pencil, Plug, Search, Sparkles, TerminalSquare, Trash2, TriangleAlert } from 'lucide-vue-next'
import { ACTIVITY_COLLAPSED_ROW_LIMIT, activityCategory, activitySliceToggleLabel, activitySummaryTitle, type AIActivityRow } from '../agentkit/activity'
import { useDisclosureScroll } from './useDisclosureScroll'
import { ensureAgentUIStyles } from '../agentkit/styles'
import AIActionRow from './AIActionRow.vue'

const props = withDefaults(defineProps<{
  panelId: string
  rows: readonly AIActivityRow[]
  expandedRowKeys?: readonly string[]
  flat?: boolean
}>(), { expandedRowKeys: undefined, flat: false })
const emit = defineEmits<{ toggleRow: [id: string] }>()
const manualOpen = ref<boolean>()
const animateDisclosure = ref(false)
const showAll = ref(false)
const expandedRows = ref(new Set<string>())
const single = computed(() => props.rows.length === 1 || Boolean(props.flat))
const busy = computed(() => props.rows.some(row => row.busy))
const failures = computed(() => props.rows.filter(row => row.error || row.canceled).length)
const nonzeroExits = computed(() => props.rows.filter(row => row.exitCode !== undefined && row.exitCode !== 0).length)
const reviewCount = computed(() => props.rows.filter(row => row.needsReview).length)
const attention = computed(() => props.rows.some(row => row.attention))
const title = computed(() => activitySummaryTitle(props.rows))
const categories = computed(() => new Set(props.rows.map(activityCategory)))
const summaryIcon = computed(() => categories.value.has('edit') ? Pencil : categories.value.has('inspect') ? (props.rows.some(row => activityCategory(row) === 'inspect' && !['read', 'list', 'search'].includes(row.iconKey || '')) ? Search : Folder) : categories.value.has('run') ? TerminalSquare : Plug)
const open = computed(() => manualOpen.value ?? props.rows.some(isExpanded))
const isSliceable = computed(() => props.rows.length > ACTIVITY_COLLAPSED_ROW_LIMIT)
const visibleRows = computed(() => (!isSliceable.value || showAll.value) ? props.rows : props.rows.slice(0, ACTIVITY_COLLAPSED_ROW_LIMIT))
const hiddenRows = computed(() => isSliceable.value ? props.rows.slice(ACTIVITY_COLLAPSED_ROW_LIMIT) : [])
const sliceToggleLabel = computed(() => activitySliceToggleLabel(hiddenRows.value, showAll.value))
const hiddenExpandedIds = computed(() => hiddenRows.value.filter(isExpanded).map(row => row.id))
let lastPanelId: string | undefined
let seenHiddenExpandedIds = new Set<string>()
watch([() => props.panelId, isSliceable, hiddenExpandedIds], ([panelId, sliceable, ids]) => {
  if (panelId !== lastPanelId) {
    lastPanelId = panelId
    showAll.value = false
    seenHiddenExpandedIds = new Set()
  }
  if (!sliceable) {
    showAll.value = false
    seenHiddenExpandedIds = new Set()
    return
  }
  if (ids.some(id => !seenHiddenExpandedIds.has(id))) {
    showAll.value = true
  }
  seenHiddenExpandedIds = new Set(ids)
}, { immediate: true })
function isExpanded(row: AIActivityRow): boolean {
  return Boolean(row.expandable && (props.expandedRowKeys ? props.expandedRowKeys.includes(row.id) : expandedRows.value.has(row.id)))
}
function toggleRow(row: AIActivityRow): void {
  if (!props.expandedRowKeys) {
    const next = new Set(expandedRows.value)
    if (next.has(row.id)) next.delete(row.id)
    else next.add(row.id)
    expandedRows.value = next
  }
  emit('toggleRow', row.id)
}
function toggleGroup(): void {
  animateDisclosure.value = true
  manualOpen.value = !open.value
}
function toggleShowAll(): void {
  showAll.value = !showAll.value
}
watch(single, (isSingle, wasSingle) => {
  animateDisclosure.value = false
  if (!isSingle && wasSingle && manualOpen.value === undefined && props.rows.some(isExpanded)) {
    manualOpen.value = true
  }
})
function icon(row: AIActivityRow) {
  switch (row.iconKey) {
    case 'run': return TerminalSquare
    case 'list': return Folder
    case 'read': return BookOpen
    case 'search': case 'inspect': return Search
    case 'edit': return Pencil
    case 'delete': return Trash2
    case 'fetch': return Globe
    case 'think': return Sparkles
    case 'mode': return ArrowRightLeft
    case 'commit': return GitCommitHorizontal
    case 'image': return Image
    default: return Plug
  }
}
const compensateDisclosure = useDisclosureScroll()

ensureAgentUIStyles()
</script>

<template>
  <section v-if="rows.length" @click.capture="compensateDisclosure" class="k-ai-transcript-activity" :class="{ 'k-ai-transcript-activity--single': single, 'k-ai-transcript-activity--flat': flat }" aria-label="Activity">
    <button v-if="!single" type="button" class="k-ai-transcript-activity__toggle" :aria-expanded="open" :aria-controls="panelId" @click="toggleGroup">
      <Loader2 v-if="busy" class="k-ai-transcript-activity__icon is-busy" aria-hidden="true" />
      <TriangleAlert v-else-if="failures || attention" class="k-ai-transcript-activity__icon is-attention" aria-hidden="true" />
      <component :is="summaryIcon" v-else class="k-ai-transcript-activity__icon" aria-hidden="true" />
      <span class="k-ai-transcript-activity__summary" :class="{ 'is-busy': busy, 'k-ai-shimmer-text': busy }">{{ title }} · {{ rows.length }} calls<template v-if="nonzeroExits"> · {{ nonzeroExits }} nonzero {{ nonzeroExits === 1 ? 'exit' : 'exits' }}</template><template v-if="failures"> · {{ failures }} failed or canceled</template><template v-if="reviewCount"> · {{ reviewCount }} to review</template><template v-else-if="attention && !failures"> · Needs attention</template></span>
      <ChevronRight class="k-ai-transcript-activity__chevron" :class="{ 'is-expanded': open }" aria-hidden="true" />
    </button>
    <Transition :css="animateDisclosure" name="k-ai-disclosure">
      <div v-if="single || open" class="k-ai-disclosure">
        <div class="k-ai-disclosure__inner">
          <div :id="panelId" class="k-ai-transcript-activity__list" :class="{ 'is-grouped': !single }">
            <AIActionRow v-for="row in visibleRows" :key="row.id" :id="row.id" :title="row.title" :status="row.status" :status-label="row.statusLabel" :target="row.target" :outcome="row.outcome" :busy="row.busy" :attention="row.attention" :error="row.error" :canceled="row.canceled" :expandable="row.expandable" :expanded="isExpanded(row)" :details-id="row.detailsId || `${panelId}-${row.id}-details`" @toggle="toggleRow(row)">
              <template #icon><component :is="icon(row)" class="k-ai-action-row__icon" aria-hidden="true" /></template>
              <template v-if="$slots.details" #details><slot name="details" :row="row" /></template>
            </AIActionRow>
          </div>
          <button v-if="(!single || flat) && (flat || open) && isSliceable" type="button" class="k-ai-transcript-activity__more" data-disclosure-scroll="none" :aria-expanded="showAll" :aria-controls="panelId" @click="toggleShowAll">{{ sliceToggleLabel }}</button>
        </div>
      </div>
    </Transition>
  </section>
</template>
