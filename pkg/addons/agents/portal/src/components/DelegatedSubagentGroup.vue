<script setup lang="ts">
import { computed } from 'vue'
import { CheckCircle2, ChevronRight, Code2, ExternalLink, Loader2, AlertTriangle, XCircle } from 'lucide-vue-next'
import type { DelegatedSubagentGroupView } from '../chat/delegatedWorkbench'
import { isDetachedGroupStatus, isTerminalGroupStatus, safeExternalHref, workerStateLabel, workerStateTone } from '../chat/delegatedWorkbench'
import type { RunVerbTarget, SubagentChildEntry } from '../types'

const props = withDefaults(defineProps<{
  group: DelegatedSubagentGroupView
  activeChildSessionId?: string
  showDiffAction?: boolean
  busyAction?: boolean
}>(), {
  activeChildSessionId: '',
  showDiffAction: true,
  busyAction: false,
})

const showCancelAction = computed(() =>
  Boolean(props.group.actions?.cancel && !isTerminalGroupStatus(props.group.groupStatus)),
)
const showDetachAction = computed(() =>
  Boolean(props.group.actions?.detach && !isDetachedGroupStatus(props.group.groupStatus)),
)

const emit = defineEmits<{
  'open-child': [child: SubagentChildEntry]
  'open-child-diff': [child: SubagentChildEntry]
  'invoke-action': [target: RunVerbTarget]
}>()

function statusIcon(child: SubagentChildEntry) {
  const label = workerStateLabel(child.subagent.workerState, child.activeTurnState)
  if (label === 'Working') return Loader2
  if (label === 'Needs attention') return AlertTriangle
  if (label === 'Failed') return XCircle
  if (label === 'Done') return CheckCircle2
  return ChevronRight
}

function hasNoParentChat(child: SubagentChildEntry): boolean {
  return child.subagent.contextMode === 'artifacts-only' || child.subagent.contextMode === 'none'
}
</script>

<template>
  <section class="agents-delegated-group" :data-testid="`delegated-group-${group.groupId}`">
    <header class="agents-delegated-group__header">
      <div class="agents-delegated-group__heading">
        <span class="agents-delegated-group__kind">{{ group.kindLabel }}</span>
        <span class="agents-delegated-group__title">{{ group.groupTitle }}</span>
      </div>
      <span
        v-if="group.groupStatus?.label"
        class="agents-delegated-pill"
        :class="`is-${group.groupStatus.tone || 'info'}`"
      >
        {{ group.groupStatus.label }}
      </span>
    </header>

    <div v-if="group.groupStatus?.badges?.length" class="agents-delegated-group__meta">
      <template v-for="(badge, idx) in group.groupStatus.badges ?? []" :key="`b-${idx}`">
        <a
          v-if="safeExternalHref(badge.href)"
          class="agents-delegated-meta-link"
          :class="badge.tone ? `is-${badge.tone}` : ''"
          :href="safeExternalHref(badge.href)!"
          target="_blank"
          rel="noopener noreferrer"
        >
          {{ badge.label }}
          <ExternalLink :size="11" :stroke-width="1.75" aria-hidden="true" />
        </a>
        <span
          v-else
          class="agents-delegated-chip"
          :class="badge.tone ? `is-${badge.tone}` : ''"
        >{{ badge.label }}</span>
      </template>
    </div>

    <ul class="agents-delegated-workers">
      <li
        v-for="child in group.children"
        :key="child.sessionId"
        class="agents-delegated-worker"
        :class="{ 'is-active': child.sessionId === activeChildSessionId }"
      >
        <button
          type="button"
          class="agents-delegated-worker__row"
          @click="emit('open-child', child)"
        >
          <component
            :is="statusIcon(child)"
            class="agents-delegated-worker__icon"
            :class="[`is-${workerStateTone(child.subagent.workerState, child.activeTurnState)}`, { 'k-spin': workerStateLabel(child.subagent.workerState, child.activeTurnState) === 'Working' }]"
            :size="14"
            :stroke-width="1.9"
            aria-hidden="true"
          />
          <span class="agents-delegated-worker__main">
            <span class="agents-delegated-worker__role">{{ child.subagent.role }}</span>
            <span v-if="child.subagent.summary" class="agents-delegated-worker__summary" :title="child.subagent.summary">{{ child.subagent.summary }}</span>
            <span class="agents-delegated-worker__sub">
              <span>{{ child.agentRef }}</span>
              <template v-if="child.subagent.model">
                <span aria-hidden="true">·</span>
                <span class="agents-delegated-worker__model">{{ child.subagent.model }}</span>
              </template>
              <template v-if="hasNoParentChat(child)">
                <span aria-hidden="true">·</span>
                <span title="Runs independently without the parent conversation history.">No parent chat</span>
              </template>
            </span>
          </span>
          <span class="agents-delegated-worker__state" :class="`is-${workerStateTone(child.subagent.workerState, child.activeTurnState)}`">
            {{ workerStateLabel(child.subagent.workerState, child.activeTurnState) }}
          </span>
        </button>
        <button
          v-if="showDiffAction && child.subagent.roleKind !== 'reviewer'"
          type="button"
          class="k-btn k-btn--ghost agents-delegated-worker__diff"
          title="View worker diff"
          @click.stop="emit('open-child-diff', child)"
        >
          <Code2 :size="13" :stroke-width="1.75" aria-hidden="true" />
          <span>Diff</span>
        </button>
      </li>
    </ul>

    <footer v-if="showCancelAction || showDetachAction" class="agents-delegated-group__actions">
      <button
        v-if="showCancelAction"
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="busyAction"
        @click="emit('invoke-action', group.actions!.cancel!)"
      >Stop</button>
      <button
        v-if="showDetachAction"
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="busyAction"
        @click="emit('invoke-action', group.actions!.detach!)"
      >Detach</button>
    </footer>
  </section>
</template>
