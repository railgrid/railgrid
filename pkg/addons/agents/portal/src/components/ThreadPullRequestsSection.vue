<script setup lang="ts">
import {
  ArrowUpRight,
  GitMerge,
  GitPullRequest,
  GitPullRequestClosed,
  GitPullRequestDraft,
  X,
} from 'lucide-vue-next'
import { formatPullRequestNumber, pullRequestStateLabel } from '../chat/reducer'
import { safeExternalHref } from '../chat/delegatedWorkbench'
import type { TrackedPullRequest } from '../types'

defineProps<{
  pullRequests: readonly TrackedPullRequest[]
  canDismiss?: boolean
}>()

const emit = defineEmits<{
  select: [pr: TrackedPullRequest]
  dismiss: [pr: TrackedPullRequest]
}>()

function prIcon(state: TrackedPullRequest['state']) {
  switch (state) {
    case 'merged': return GitMerge
    case 'closed': return GitPullRequestClosed
    case 'draft': return GitPullRequestDraft
    default: return GitPullRequest
  }
}

function prIconClass(state: TrackedPullRequest['state']): string {
  switch (state) {
    case 'merged': return 'is-merged'
    case 'open': return 'is-open'
    case 'closed': return 'is-closed'
    case 'draft': return 'is-draft'
    default: return 'is-unknown'
  }
}

function prDisplayTitle(pr: TrackedPullRequest): string {
  return pr.title?.trim() || `${pr.owner}/${pr.repo}`
}

function prTooltip(pr: TrackedPullRequest): string {
  const num = formatPullRequestNumber(pr)
  const label = pullRequestStateLabel(pr.state)
  const repo = `${pr.owner}/${pr.repo}`
  const head = pr.title?.trim() ? `${num} ${pr.title.trim()}` : `${num} ${repo}`
  const parts = [head]
  if (pr.title?.trim()) parts.push(repo)
  if (label) parts.push(label)
  return parts.join(' · ')
}
</script>

<template>
  <div class="agents-overview-panel__section" data-testid="overview-pull-requests">
    <div class="agents-overview-panel__section-label agents-overview-panel__section-label--counted">
      <span>Pull Requests</span>
      <span class="agents-overview-panel__count">{{ pullRequests.length }}</span>
    </div>
    <div
      v-for="pr in pullRequests"
      :key="pr.key"
      class="agents-pr-row-item"
    >
      <a
        class="agents-overview-panel__row agents-pr-row"
        :href="safeExternalHref(pr.url) ?? undefined"
        target="_blank"
        rel="noopener noreferrer"
        :title="prTooltip(pr)"
        :data-pr-key="pr.key"
        @click="emit('select', pr)"
      >
        <component
          :is="prIcon(pr.state)"
          :size="14"
          :stroke-width="1.75"
          class="agents-pr-row__icon"
          :class="prIconClass(pr.state)"
          aria-hidden="true"
        />
        <span class="agents-pr-row__num">{{ formatPullRequestNumber(pr) }}</span>
        <span class="agents-pr-row__title" :class="{ 'is-fallback': !pr.title }">{{ prDisplayTitle(pr) }}</span>
        <ArrowUpRight :size="13" :stroke-width="1.75" class="agents-overview-panel__row-trail agents-pr-row__ext" aria-hidden="true" />
      </a>
      <button
        v-if="canDismiss && pr.dismissible !== false"
        type="button"
        class="agents-pr-row__dismiss"
        :aria-label="`Remove ${formatPullRequestNumber(pr)} from thread`"
        title="Remove from thread"
        :data-pr-dismiss-key="pr.key"
        @click.stop.prevent="emit('dismiss', pr)"
      >
        <X :size="12" :stroke-width="2" aria-hidden="true" />
      </button>
    </div>
  </div>
</template>
