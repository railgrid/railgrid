<script setup lang="ts">
import {
  ArrowUpRight,
  GitMerge,
  GitPullRequest,
  GitPullRequestClosed,
  GitPullRequestDraft,
} from 'lucide-vue-next'
import { formatPullRequestNumber, pullRequestStateLabel } from '../chat/reducer'
import type { TrackedPullRequest } from '../types'

defineProps<{
  pullRequests: readonly TrackedPullRequest[]
}>()

const emit = defineEmits<{
  select: [pr: TrackedPullRequest]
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
    <a
      v-for="pr in pullRequests"
      :key="pr.key"
      class="agents-overview-panel__row agents-pr-row"
      :href="pr.url"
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
  </div>
</template>
