<!--
  CANONICAL SOURCE — provider-sdk/agentkit-vue. Do not edit vendored copies
  under providers/*/portal/src/agentkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { Loader2 } from 'lucide-vue-next'
import { ensureAgentUIStyles } from '../agentkit/styles'
import InlineNotification from '../portalkit-vue/InlineNotification.vue'

withDefaults(defineProps<{
  title?: string
  status: 'idle' | 'running' | 'ready' | 'stale' | 'error'
  summary?: string
  staleMessage?: string
  errorMessage?: string
  applying?: boolean
  canApply?: boolean
}>(), {
  title: 'Proposed edit',
  summary: '',
  staleMessage: 'The source changed since this proposal was prepared. Request a fresh proposal before applying.',
  errorMessage: 'The agent run could not prepare a proposal.',
  applying: false,
  canApply: true,
})

const emit = defineEmits<{
  apply: []
  dismiss: []
  retry: []
}>()

ensureAgentUIStyles()
</script>

<template>
  <section class="k-proposal-review" aria-label="Proposal review">
    <div class="k-proposal-review__header">
      <h3 class="k-proposal-review__title">{{ title }}</h3>
      <span v-if="status === 'running'" class="k-badge k-badge--label">
        <Loader2 class="k-spin" :size="12" aria-hidden="true" />
        <span>Preparing</span>
      </span>
    </div>

    <p v-if="summary" class="k-proposal-review__summary">{{ summary }}</p>

    <InlineNotification
      v-if="status === 'stale'"
      tone="warning"
      :message="staleMessage"
      action-label="Request updated proposal"
      @action="emit('retry')"
    />
    <InlineNotification
      v-else-if="status === 'error'"
      tone="error"
      :message="errorMessage"
      action-label="Retry"
      @action="emit('retry')"
    />

    <div v-if="$slots.diff" class="k-proposal-review__diff">
      <slot name="diff" />
    </div>

    <div class="k-proposal-review__actions">
      <button type="button" class="k-btn k-btn--ghost" :disabled="applying" @click="emit('dismiss')">
        Dismiss
      </button>
      <button
        v-if="status === 'ready' && canApply"
        type="button"
        class="k-btn k-btn--primary"
        :disabled="applying"
        @click="emit('apply')"
      >
        <Loader2 v-if="applying" class="k-spin" :size="14" aria-hidden="true" />
        <span>{{ applying ? 'Applying…' : 'Apply' }}</span>
      </button>
    </div>
  </section>
</template>
