<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { ref } from 'vue'
import { Check, LocateFixed, RotateCcw, Sparkles, Trash2 } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import ResourceTimestamp from './ResourceTimestamp.vue'

export interface CommentReplyItem {
  id: string
  authorName: string
  timestamp?: string | null
  body: string
}

const props = withDefaults(defineProps<{
  id: string
  authorName: string
  timestamp?: string | null
  body: string
  anchorLabel?: string
  resolved?: boolean
  orphaned?: boolean
  replies?: readonly CommentReplyItem[]
  canResolve?: boolean
  canDelete?: boolean
  canAskAgent?: boolean
  replyPlaceholder?: string
  busy?: boolean
}>(), {
  timestamp: null,
  anchorLabel: '',
  resolved: false,
  orphaned: false,
  replies: () => [],
  canResolve: true,
  canDelete: false,
  canAskAgent: false,
  replyPlaceholder: 'Reply…',
  busy: false,
})

const emit = defineEmits<{
  jumpAnchor: [id: string]
  toggleResolve: [id: string, resolved: boolean]
  reply: [id: string, body: string]
  delete: [id: string]
  askAgent: [id: string]
}>()

ensureRailgridUIStyles()

const replyDraft = ref('')

function submitReply(): void {
  const text = replyDraft.value.trim()
  if (!text || props.busy) return
  emit('reply', props.id, text)
  replyDraft.value = ''
}
</script>

<template>
  <article class="k-comment-thread" :class="{ 'k-comment-thread--resolved': resolved }">
    <div class="k-comment-thread__head">
      <span class="k-comment-thread__author">{{ authorName }}</span>
      <ResourceTimestamp :value="timestamp" label="Commented" />
    </div>

    <div v-if="anchorLabel || orphaned" class="k-comment-thread__badges">
      <button
        v-if="anchorLabel"
        type="button"
        class="k-comment-thread__anchor"
        @click="emit('jumpAnchor', id)"
      >
        <LocateFixed :size="12" aria-hidden="true" />
        <span>{{ anchorLabel }}</span>
      </button>
      <span v-if="orphaned" class="k-badge k-badge--label">Target changed</span>
    </div>

    <p class="k-comment-thread__body">{{ body }}</p>

    <div v-if="replies.length" class="k-comment-thread__replies">
      <div v-for="item in replies" :key="item.id" class="k-comment-thread__reply">
        <div class="k-comment-thread__head">
          <span class="k-comment-thread__author">{{ item.authorName }}</span>
          <ResourceTimestamp v-if="item.timestamp" :value="item.timestamp" label="Replied" />
        </div>
        <p class="k-comment-thread__body">{{ item.body }}</p>
      </div>
    </div>

    <form class="k-comment-thread__composer" @submit.prevent="submitReply">
      <input
        v-model="replyDraft"
        type="text"
        :placeholder="replyPlaceholder"
        :disabled="busy"
        aria-label="Reply to comment"
      />
      <button type="submit" class="k-btn k-btn--ghost" :disabled="busy || !replyDraft.trim()">Reply</button>
    </form>

    <div class="k-comment-thread__actions">
      <div class="k-comment-thread__action-group">
        <button
          v-if="canResolve"
          type="button"
          class="k-btn k-btn--ghost"
          :disabled="busy"
          @click="emit('toggleResolve', id, !resolved)"
        >
          <RotateCcw v-if="resolved" :size="13" aria-hidden="true" />
          <Check v-else :size="13" aria-hidden="true" />
          <span>{{ resolved ? 'Reopen' : 'Resolve' }}</span>
        </button>
        <button
          v-if="canAskAgent"
          type="button"
          class="k-btn k-btn--text"
          :disabled="busy"
          @click="emit('askAgent', id)"
        >
          <Sparkles :size="13" aria-hidden="true" />
          <span>Ask Agent</span>
        </button>
      </div>
      <button
        v-if="canDelete"
        type="button"
        class="k-btn k-btn--text"
        :disabled="busy"
        aria-label="Delete comment"
        @click="emit('delete', id)"
      >
        <Trash2 :size="13" aria-hidden="true" />
      </button>
    </div>
  </article>
</template>
