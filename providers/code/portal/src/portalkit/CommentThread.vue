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
  avatarText?: string
  timestamp?: string | null
  body: string
  anchorLabel?: string
  resolved?: boolean
  focused?: boolean
  orphaned?: boolean
  replies?: readonly CommentReplyItem[]
  canReply?: boolean
  canResolve?: boolean
  canDelete?: boolean
  canAskAgent?: boolean
  replyPlaceholder?: string
  busy?: boolean
}>(), {
  avatarText: '',
  timestamp: null,
  anchorLabel: '',
  resolved: false,
  focused: false,
  orphaned: false,
  replies: () => [],
  canReply: true,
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
  <article
    class="k-comment-thread"
    :class="{
      'k-comment-thread--resolved': resolved,
      'k-comment-thread--focused': focused,
    }"
  >
    <div class="k-comment-thread__head">
      <div class="k-comment-thread__author-group">
        <span v-if="avatarText" class="k-avatar k-avatar--sm" aria-hidden="true">{{ avatarText }}</span>
        <span class="k-comment-thread__author">{{ authorName }}</span>
        <span v-if="timestamp" class="k-comment-thread__meta-time">
          <ResourceTimestamp :value="timestamp" label="Commented" />
        </span>
      </div>
      <div v-if="$slots['header-actions']" class="k-comment-thread__header-actions">
        <slot name="header-actions" />
      </div>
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

    <slot name="body">
      <p v-if="body" class="k-comment-thread__body">{{ body }}</p>
    </slot>

    <div v-if="$slots.reactions" class="k-comment-thread__reactions">
      <slot name="reactions" />
    </div>

    <slot name="replies">
      <div v-if="replies.length" class="k-comment-thread__replies">
        <div v-for="item in replies" :key="item.id" class="k-comment-thread__reply">
          <div class="k-comment-thread__head">
            <span class="k-comment-thread__author">{{ item.authorName }}</span>
            <span v-if="item.timestamp" class="k-comment-thread__meta-time">
              <ResourceTimestamp :value="item.timestamp" label="Replied" />
            </span>
          </div>
          <p class="k-comment-thread__body">{{ item.body }}</p>
        </div>
      </div>
    </slot>

    <slot v-if="canReply" name="composer">
      <form class="k-comment-thread__composer" @submit.prevent="submitReply">
        <input
          v-model="replyDraft"
          type="text"
          :placeholder="replyPlaceholder"
          :disabled="busy"
          aria-label="Reply to comment"
        />
        <button type="submit" class="k-btn k-btn--ghost k-btn--sm" :disabled="busy || !replyDraft.trim()">Reply</button>
      </form>
    </slot>

    <slot name="extra" />

    <div v-if="canResolve || canAskAgent || canDelete || $slots.actions" class="k-comment-thread__actions">
      <slot name="actions">
        <div class="k-comment-thread__action-group">
          <button
            v-if="canResolve"
            type="button"
            class="k-btn k-btn--ghost k-btn--sm"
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
            class="k-btn k-btn--text k-btn--sm"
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
          class="k-btn k-btn--text k-btn--sm"
          :disabled="busy"
          aria-label="Delete comment"
          @click="emit('delete', id)"
        >
          <Trash2 :size="13" aria-hidden="true" />
        </button>
      </slot>
    </div>
  </article>
</template>
