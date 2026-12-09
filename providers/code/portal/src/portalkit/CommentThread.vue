<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { ArrowUp, Check, LocateFixed, MoreHorizontal, RotateCcw, SmilePlus } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import ResourceTimestamp from './ResourceTimestamp.vue'

export interface CommentReactionItem {
  emoji: string
  count: number
  mine: boolean
}

export interface CommentReplyItem {
  id: string
  authorName: string
  avatarText?: string
  timestamp?: string | null
  body: string
  edited?: boolean
  deleted?: boolean
  reactions?: readonly CommentReactionItem[]
  canEdit?: boolean
  canDelete?: boolean
}

const props = withDefaults(defineProps<{
  id: string
  contextLabel?: string
  contextMuted?: boolean
  authorName: string
  avatarText?: string
  currentUserAvatarText?: string
  timestamp?: string | null
  body: string
  edited?: boolean
  deleted?: boolean
  reactions?: readonly CommentReactionItem[]
  quickEmojis?: readonly string[]
  anchorLabel?: string
  resolved?: boolean
  focused?: boolean
  orphaned?: boolean
  replies?: readonly CommentReplyItem[]
  canReply?: boolean
  canReact?: boolean
  canResolve?: boolean
  canEdit?: boolean
  canDelete?: boolean
  canAskAgent?: boolean
  replyPlaceholder?: string
  busy?: boolean
}>(), {
  contextLabel: '',
  contextMuted: false,
  avatarText: '',
  currentUserAvatarText: 'YO',
  timestamp: null,
  edited: false,
  deleted: false,
  reactions: () => [],
  quickEmojis: () => ['👍', '❤️', '🎉', '👀', '✅'],
  anchorLabel: '',
  resolved: false,
  focused: false,
  orphaned: false,
  replies: () => [],
  canReply: true,
  canReact: true,
  canResolve: true,
  canEdit: false,
  canDelete: false,
  canAskAgent: false,
  replyPlaceholder: 'Reply…',
  busy: false,
})

const emit = defineEmits<{
  select: [id: string]
  jumpAnchor: [id: string]
  toggleResolve: [id: string, resolved: boolean]
  reply: [id: string, body: string]
  react: [id: string, emoji: string, replyId?: string]
  edit: [id: string, body: string, replyId?: string]
  delete: [id: string]
  deleteReply: [id: string, replyId: string]
  askAgent: [id: string]
}>()

ensureRailgridUIStyles()

const rootRef = ref<HTMLElement | null>(null)
const replyDraft = ref('')
const openReactionFor = ref<string | null>(null)
const openMenuFor = ref<string | null>(null)
const editingTarget = ref<string | null>(null)
const editDraft = ref('')

const showReplyComposer = computed(() => props.focused && props.canReply && !props.resolved)
const activeRootReactions = computed(() => (props.reactions || []).filter((r) => r.count > 0))
const hasRootMenu = computed(() => (props.canEdit && !props.deleted) || props.canDelete)

function activeReactions(items?: readonly CommentReactionItem[]): CommentReactionItem[] {
  return (items || []).filter((r) => r.count > 0)
}

function replyHasMenu(item: CommentReplyItem): boolean {
  return !!(item.canEdit && !item.deleted) || !!item.canDelete
}

function reactionTooltip(reactions?: readonly CommentReactionItem[], emoji?: string): string {
  const match = reactions?.find((r) => r.emoji === emoji)
  if (match?.mine) return `Remove ${emoji} reaction`
  return `React with ${emoji}`
}

function closePopovers(): void {
  openReactionFor.value = null
  openMenuFor.value = null
}

function toggleReactionPicker(targetKey: string): void {
  openMenuFor.value = null
  openReactionFor.value = openReactionFor.value === targetKey ? null : targetKey
}

function toggleOverflowMenu(targetKey: string): void {
  openReactionFor.value = null
  openMenuFor.value = openMenuFor.value === targetKey ? null : targetKey
}

function chooseReaction(emoji: string, replyId?: string): void {
  if (props.busy || props.resolved) return
  emit('react', props.id, emoji, replyId)
  closePopovers()
}

function beginEdit(targetKey: string, currentBody: string): void {
  closePopovers()
  editingTarget.value = targetKey
  editDraft.value = currentBody
  void nextTick(() => {
    const field = rootRef.value?.querySelector<HTMLTextAreaElement>('.k-comment-thread__edit-field')
    field?.focus({ preventScroll: true })
  })
}

function cancelEdit(): void {
  editingTarget.value = null
  editDraft.value = ''
}

function commitEdit(replyId?: string): void {
  const trimmed = editDraft.value.trim()
  if (!trimmed || props.busy) return
  emit('edit', props.id, trimmed, replyId)
  editingTarget.value = null
  editDraft.value = ''
}

function submitReply(): void {
  const text = replyDraft.value.trim()
  if (!text || props.busy) return
  emit('reply', props.id, text)
  replyDraft.value = ''
}

function onArticleClick(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (target?.closest('button, input, textarea, a, form, [role="menu"], .k-comment-thread__emoji-popover, .k-comment-thread__overflow-menu')) {
    return
  }
  emit('select', props.id)
}

function onDocumentPointerDown(event: PointerEvent): void {
  if (!openReactionFor.value && !openMenuFor.value) return
  const target = event.target as Node | null
  if (!target) return
  if (target instanceof HTMLElement && target.closest('.k-comment-thread__emoji-popover, .k-comment-thread__overflow-menu, .k-comment-thread__hover-actions')) {
    if (rootRef.value?.contains(target)) return
  }
  closePopovers()
}

function onThreadKeyDown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && (openReactionFor.value || openMenuFor.value)) {
    event.stopPropagation()
    closePopovers()
  }
}

onMounted(() => {
  if (typeof document !== 'undefined') {
    document.addEventListener('pointerdown', onDocumentPointerDown, true)
  }
})

onBeforeUnmount(() => {
  if (typeof document !== 'undefined') {
    document.removeEventListener('pointerdown', onDocumentPointerDown, true)
  }
})
</script>

<template>
  <article
    ref="rootRef"
    class="k-comment-thread"
    :class="{
      'k-comment-thread--resolved': resolved,
      'k-comment-thread--focused': focused,
    }"
    @click="onArticleClick"
    @keydown="onThreadKeyDown"
  >
    <div v-if="contextLabel" class="k-comment-thread__context" :class="{ 'is-muted': contextMuted || orphaned }">
      <span>{{ contextLabel }}</span>
    </div>

    <div v-if="anchorLabel || orphaned" class="k-comment-thread__badges">
      <button
        v-if="anchorLabel"
        type="button"
        class="k-comment-thread__anchor"
        @click.stop="emit('jumpAnchor', id)"
      >
        <LocateFixed :size="12" aria-hidden="true" />
        <span>{{ anchorLabel }}</span>
      </button>
      <span v-if="!contextLabel && orphaned" class="k-badge k-badge--label">Target changed</span>
    </div>

    <div class="k-comment-thread__rail">
      <!-- Root comment row -->
      <div
        class="k-comment-thread__row"
        :class="{ 'is-popover-open': openReactionFor === 'root' || openMenuFor === 'root' }"
      >
        <div class="k-comment-thread__avatar-col">
          <span v-if="avatarText" class="k-avatar k-avatar--sm" aria-hidden="true">{{ avatarText }}</span>
          <span v-if="replies.length > 0 || showReplyComposer" class="k-comment-thread__line" aria-hidden="true" />
        </div>

        <div class="k-comment-thread__content">
          <div class="k-comment-thread__head">
            <div class="k-comment-thread__author-group">
              <span class="k-comment-thread__author">{{ authorName }}</span>
              <span v-if="timestamp" class="k-comment-thread__meta-time">
                <ResourceTimestamp :value="timestamp" label="Commented" />
              </span>
              <span v-if="edited && !deleted" class="k-comment-thread__meta-edited">· Edited</span>
            </div>

            <div class="k-comment-thread__hover-actions" @click.stop>
              <button
                v-if="canResolve"
                type="button"
                class="k-comment-thread__icon-btn"
                :title="resolved ? 'Reopen thread' : 'Resolve thread'"
                :aria-label="resolved ? 'Reopen thread' : 'Resolve thread'"
                :disabled="busy"
                @click="emit('toggleResolve', id, !resolved)"
              >
                <RotateCcw v-if="resolved" :size="14" :stroke-width="1.8" aria-hidden="true" />
                <Check v-else :size="14" :stroke-width="1.8" aria-hidden="true" />
              </button>
              <button
                v-if="canReact && !deleted && !resolved"
                type="button"
                class="k-comment-thread__icon-btn"
                :class="{ 'is-active': openReactionFor === 'root' }"
                title="Add reaction"
                aria-label="Add reaction"
                :aria-expanded="openReactionFor === 'root' ? 'true' : 'false'"
                :disabled="busy"
                @click="toggleReactionPicker('root')"
              >
                <SmilePlus :size="14" :stroke-width="1.8" aria-hidden="true" />
              </button>
              <button
                v-if="hasRootMenu"
                type="button"
                class="k-comment-thread__icon-btn"
                :class="{ 'is-active': openMenuFor === 'root' }"
                title="Comment actions"
                aria-label="Comment actions"
                aria-haspopup="menu"
                :aria-expanded="openMenuFor === 'root' ? 'true' : 'false'"
                :disabled="busy"
                @click="toggleOverflowMenu('root')"
              >
                <MoreHorizontal :size="14" :stroke-width="1.8" aria-hidden="true" />
              </button>
            </div>
          </div>

          <form
            v-if="editingTarget === 'root'"
            class="k-comment-thread__edit-form"
            @submit.prevent="commitEdit()"
            @click.stop
          >
            <textarea
              v-model="editDraft"
              rows="2"
              class="k-input k-comment-thread__edit-field"
              aria-label="Edit comment"
              :disabled="busy"
              @keydown.escape.stop.prevent="cancelEdit"
              @keydown.meta.enter.prevent="commitEdit()"
              @keydown.ctrl.enter.prevent="commitEdit()"
            />
            <div class="k-comment-thread__edit-actions">
              <button type="button" class="k-btn k-btn--ghost k-btn--sm" :disabled="busy" @click="cancelEdit">Cancel</button>
              <button type="submit" class="k-btn k-btn--primary k-btn--sm" :disabled="!editDraft.trim() || busy">Save</button>
            </div>
          </form>
          <p v-else-if="deleted" class="k-comment-thread__deleted">Comment deleted</p>
          <slot v-else name="body">
            <p v-if="body" class="k-comment-thread__body">{{ body }}</p>
          </slot>

          <div v-if="!deleted && activeRootReactions.length" class="k-comment-thread__reactions" @click.stop>
            <button
              v-for="r in activeRootReactions"
              :key="r.emoji"
              type="button"
              class="k-comment-thread__reaction-pill"
              :class="{ 'is-active': r.mine }"
              :aria-pressed="r.mine"
              :aria-label="reactionTooltip(activeRootReactions, r.emoji)"
              :disabled="busy || resolved"
              @click="emit('react', id, r.emoji)"
            >
              <span>{{ r.emoji }}</span>
              <span>{{ r.count }}</span>
            </button>
          </div>

          <div v-if="openReactionFor === 'root'" class="k-comment-thread__emoji-popover" role="group" aria-label="Emoji reactions" @click.stop>
            <button
              v-for="emoji in quickEmojis"
              :key="emoji"
              type="button"
              class="k-comment-thread__emoji-choice"
              :class="{ 'is-active': reactions?.some((r) => r.emoji === emoji && r.mine) }"
              :aria-label="`React with ${emoji}`"
              :disabled="busy"
              @click="chooseReaction(emoji)"
            >
              {{ emoji }}
            </button>
          </div>

          <div v-if="openMenuFor === 'root'" class="k-comment-thread__overflow-menu" role="menu" aria-label="Comment options" @click.stop>
            <button
              v-if="canEdit && !deleted"
              type="button"
              role="menuitem"
              class="k-comment-thread__menu-item"
              :disabled="busy"
              @click="beginEdit('root', body)"
            >
              Edit comment
            </button>
            <button
              v-if="canDelete"
              type="button"
              role="menuitem"
              class="k-comment-thread__menu-item k-comment-thread__menu-item--danger"
              :disabled="busy"
              @click="closePopovers(); emit('delete', id)"
            >
              Delete thread
            </button>
          </div>
        </div>
      </div>

      <!-- Reply rows -->
      <div
        v-for="(item, index) in replies"
        :key="item.id"
        class="k-comment-thread__row"
        :class="{ 'is-popover-open': openReactionFor === item.id || openMenuFor === item.id }"
      >
        <div class="k-comment-thread__avatar-col">
          <span class="k-avatar k-avatar--sm" aria-hidden="true">{{ item.avatarText || avatarText }}</span>
          <span v-if="index < replies.length - 1 || showReplyComposer" class="k-comment-thread__line" aria-hidden="true" />
        </div>

        <div class="k-comment-thread__content">
          <div class="k-comment-thread__head">
            <div class="k-comment-thread__author-group">
              <span class="k-comment-thread__author">{{ item.authorName }}</span>
              <span v-if="item.timestamp" class="k-comment-thread__meta-time">
                <ResourceTimestamp :value="item.timestamp" label="Replied" />
              </span>
              <span v-if="item.edited && !item.deleted" class="k-comment-thread__meta-edited">· Edited</span>
            </div>

            <div class="k-comment-thread__hover-actions" @click.stop>
              <button
                v-if="canReact && !item.deleted && !resolved"
                type="button"
                class="k-comment-thread__icon-btn"
                :class="{ 'is-active': openReactionFor === item.id }"
                title="Add reaction"
                aria-label="Add reaction"
                :aria-expanded="openReactionFor === item.id ? 'true' : 'false'"
                :disabled="busy"
                @click="toggleReactionPicker(item.id)"
              >
                <SmilePlus :size="14" :stroke-width="1.8" aria-hidden="true" />
              </button>
              <button
                v-if="replyHasMenu(item)"
                type="button"
                class="k-comment-thread__icon-btn"
                :class="{ 'is-active': openMenuFor === item.id }"
                title="Reply actions"
                aria-label="Reply actions"
                aria-haspopup="menu"
                :aria-expanded="openMenuFor === item.id ? 'true' : 'false'"
                :disabled="busy"
                @click="toggleOverflowMenu(item.id)"
              >
                <MoreHorizontal :size="14" :stroke-width="1.8" aria-hidden="true" />
              </button>
            </div>
          </div>

          <form
            v-if="editingTarget === item.id"
            class="k-comment-thread__edit-form"
            @submit.prevent="commitEdit(item.id)"
            @click.stop
          >
            <textarea
              v-model="editDraft"
              rows="2"
              class="k-input k-comment-thread__edit-field"
              aria-label="Edit reply"
              :disabled="busy"
              @keydown.escape.stop.prevent="cancelEdit"
              @keydown.meta.enter.prevent="commitEdit(item.id)"
              @keydown.ctrl.enter.prevent="commitEdit(item.id)"
            />
            <div class="k-comment-thread__edit-actions">
              <button type="button" class="k-btn k-btn--ghost k-btn--sm" :disabled="busy" @click="cancelEdit">Cancel</button>
              <button type="submit" class="k-btn k-btn--primary k-btn--sm" :disabled="!editDraft.trim() || busy">Save</button>
            </div>
          </form>
          <p v-else-if="item.deleted" class="k-comment-thread__deleted">Comment deleted</p>
          <p v-else class="k-comment-thread__body">{{ item.body }}</p>

          <div v-if="!item.deleted && activeReactions(item.reactions).length" class="k-comment-thread__reactions" @click.stop>
            <button
              v-for="r in activeReactions(item.reactions)"
              :key="r.emoji"
              type="button"
              class="k-comment-thread__reaction-pill"
              :class="{ 'is-active': r.mine }"
              :aria-pressed="r.mine"
              :aria-label="reactionTooltip(item.reactions, r.emoji)"
              :disabled="busy || resolved"
              @click="emit('react', id, r.emoji, item.id)"
            >
              <span>{{ r.emoji }}</span>
              <span>{{ r.count }}</span>
            </button>
          </div>

          <div v-if="openReactionFor === item.id" class="k-comment-thread__emoji-popover" role="group" aria-label="Emoji reactions" @click.stop>
            <button
              v-for="emoji in quickEmojis"
              :key="emoji"
              type="button"
              class="k-comment-thread__emoji-choice"
              :class="{ 'is-active': item.reactions?.some((r) => r.emoji === emoji && r.mine) }"
              :aria-label="`React with ${emoji}`"
              :disabled="busy"
              @click="chooseReaction(emoji, item.id)"
            >
              {{ emoji }}
            </button>
          </div>

          <div v-if="openMenuFor === item.id" class="k-comment-thread__overflow-menu" role="menu" aria-label="Reply options" @click.stop>
            <button
              v-if="item.canEdit && !item.deleted"
              type="button"
              role="menuitem"
              class="k-comment-thread__menu-item"
              :disabled="busy"
              @click="beginEdit(item.id, item.body)"
            >
              Edit comment
            </button>
            <button
              v-if="item.canDelete"
              type="button"
              role="menuitem"
              class="k-comment-thread__menu-item k-comment-thread__menu-item--danger"
              :disabled="busy"
              @click="closePopovers(); emit('deleteReply', id, item.id)"
            >
              Delete reply
            </button>
          </div>
        </div>
      </div>

      <slot name="extra" />

      <!-- Inline pill reply composer shown only when thread is focused/expanded -->
      <div v-if="showReplyComposer" class="k-comment-thread__row k-comment-thread__reply-row" @click.stop>
        <div class="k-comment-thread__avatar-col">
          <span class="k-avatar k-avatar--sm" aria-hidden="true">{{ currentUserAvatarText }}</span>
        </div>
        <form class="k-comment-thread__reply-pill" @submit.prevent="submitReply">
          <input
            v-model="replyDraft"
            type="text"
            :placeholder="replyPlaceholder"
            :disabled="busy"
            aria-label="Reply to comment"
          />
          <button
            type="submit"
            class="k-comment-thread__send-btn"
            aria-label="Send reply"
            :disabled="busy || !replyDraft.trim()"
          >
            <ArrowUp :size="14" :stroke-width="2.25" aria-hidden="true" />
          </button>
        </form>
      </div>
    </div>
  </article>
</template>
