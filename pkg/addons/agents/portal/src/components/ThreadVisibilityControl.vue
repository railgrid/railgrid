<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Check, Lock, Share2, Users } from 'lucide-vue-next'

const props = withDefaults(defineProps<{
  visibility: 'private' | 'shared'
  persisted: boolean
  sessionKey?: string
  canShare: boolean
  busy?: boolean
  createdBy?: string
  sideQuestionCount?: number
  hasAttachments?: boolean
  error?: string
}>(), {
  sessionKey: '',
  busy: false,
  createdBy: '',
  sideQuestionCount: 0,
  hasAttachments: false,
  error: '',
})

const emit = defineEmits<{
  'select-draft': [visibility: 'private' | 'shared']
  share: []
}>()

const open = ref(false)
const confirmingShare = ref(false)
const rootRef = ref<HTMLElement | null>(null)
const triggerRef = ref<HTMLButtonElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const panelStyle = ref<Record<string, string>>({})

const isShared = computed(() => props.visibility === 'shared')
const triggerLabel = computed(() => isShared.value ? 'Shared' : 'Private')
const triggerTitle = computed(() => {
  if (!props.persisted) {
    return isShared.value
      ? 'Shared draft — everyone in this workspace can view and reply once sent'
      : 'Private draft — only you can see this thread'
  }
  return isShared.value
    ? 'Shared with everyone in this workspace'
    : 'Private — visible only to you'
})

function updatePanelPosition(): void {
  const trigger = triggerRef.value
  if (!trigger || typeof window === 'undefined') return
  const rect = trigger.getBoundingClientRect()
  const margin = 12
  const width = Math.min(296, Math.max(220, window.innerWidth - margin * 2))
  const left = Math.max(margin, Math.min(rect.right - width, window.innerWidth - width - margin))
  const panelHeight = panelRef.value?.offsetHeight ?? 0
  const maxTop = panelHeight > 0 ? Math.max(margin, window.innerHeight - panelHeight - margin) : window.innerHeight - margin
  const top = Math.max(margin, Math.min(rect.bottom + 6, maxTop))
  panelStyle.value = {
    position: 'fixed',
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${Math.round(width)}px`,
  }
}

function close(): void {
  open.value = false
  confirmingShare.value = false
}

function toggle(): void {
  if (open.value) {
    close()
    return
  }
  confirmingShare.value = false
  open.value = true
}

function chooseDraft(next: 'private' | 'shared'): void {
  if (props.persisted || props.busy) return
  emit('select-draft', next)
  close()
}

function startShareConfirm(): void {
  if (!props.persisted || isShared.value || !props.canShare || props.busy) return
  confirmingShare.value = true
  void nextTick(() => {
    if (open.value) updatePanelPosition()
  })
}

function confirmShare(): void {
  if (!props.persisted || isShared.value || !props.canShare || props.busy) return
  emit('share')
}

function onDocPointerDown(event: PointerEvent): void {
  if (!open.value) return
  const target = event.target as Node | null
  if (target && (rootRef.value?.contains(target) || panelRef.value?.contains(target))) return
  close()
}

function onDocKeydown(event: KeyboardEvent): void {
  if (!open.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    close()
    triggerRef.value?.focus()
  }
}

function onWindowBlur(): void {
  if (open.value) close()
}

function onViewportChange(): void {
  if (open.value) updatePanelPosition()
}

watch(open, async isOpen => {
  if (!isOpen) return
  updatePanelPosition()
  await nextTick()
  if (open.value) {
    updatePanelPosition()
    panelRef.value?.querySelector<HTMLElement>('button:not(:disabled)')?.focus({ preventScroll: true })
  }
})

watch(() => props.visibility, next => {
  if (props.persisted && next === 'shared' && confirmingShare.value) {
    close()
  }
})

watch(() => props.persisted, () => {
  confirmingShare.value = false
})

watch(() => props.sessionKey, () => {
  if (open.value) close()
})

onMounted(() => {
  document.addEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.addEventListener('keydown', onDocKeydown, { capture: true })
  window.addEventListener('blur', onWindowBlur)
  window.addEventListener('resize', onViewportChange)
  window.addEventListener('scroll', onViewportChange, { capture: true })
})

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onDocPointerDown, { capture: true })
  document.removeEventListener('keydown', onDocKeydown, { capture: true })
  window.removeEventListener('blur', onWindowBlur)
  window.removeEventListener('resize', onViewportChange)
  window.removeEventListener('scroll', onViewportChange, { capture: true })
})
</script>

<template>
  <div ref="rootRef" class="agents-visibility-wrap">
    <button
      ref="triggerRef"
      type="button"
      class="agents-visibility-pill"
      :class="isShared ? 'is-shared' : 'is-private'"
      :aria-expanded="open ? 'true' : 'false'"
      aria-haspopup="dialog"
      :title="triggerTitle"
      :aria-label="`Thread visibility: ${triggerLabel}`"
      data-testid="thread-visibility-trigger"
      @click="toggle"
    >
      <Users v-if="isShared" :size="13" :stroke-width="1.85" aria-hidden="true" />
      <Lock v-else :size="13" :stroke-width="1.85" aria-hidden="true" />
      <span>{{ triggerLabel }}</span>
    </button>

    <Teleport to="body">
      <Transition name="agents-overview-pop">
        <div
          v-if="open"
          ref="panelRef"
          class="agents-visibility-popover"
          :style="panelStyle"
          role="dialog"
          aria-label="Thread visibility"
          data-testid="thread-visibility-popover"
        >
          <template v-if="!persisted">
            <div class="agents-visibility-popover__eyebrow">New thread visibility</div>
            <div class="agents-visibility-popover__options" role="radiogroup" aria-label="Choose thread visibility">
              <button
                type="button"
                class="agents-visibility-option"
                :class="{ 'is-selected': !isShared }"
                role="radio"
                :aria-checked="!isShared ? 'true' : 'false'"
                data-testid="thread-visibility-option-private"
                @click="chooseDraft('private')"
              >
                <Lock :size="14" :stroke-width="1.8" class="agents-visibility-option__icon" aria-hidden="true" />
                <span class="agents-visibility-option__body">
                  <span class="agents-visibility-option__title">Private</span>
                  <span class="agents-visibility-option__desc">Only you can see this thread and its private memory.</span>
                </span>
                <Check v-if="!isShared" :size="14" :stroke-width="2" class="agents-visibility-option__check" aria-hidden="true" />
              </button>
              <button
                type="button"
                class="agents-visibility-option"
                :class="{ 'is-selected': isShared }"
                role="radio"
                :aria-checked="isShared ? 'true' : 'false'"
                data-testid="thread-visibility-option-shared"
                @click="chooseDraft('shared')"
              >
                <Users :size="14" :stroke-width="1.8" class="agents-visibility-option__icon" aria-hidden="true" />
                <span class="agents-visibility-option__body">
                  <span class="agents-visibility-option__title">Shared with workspace</span>
                  <span class="agents-visibility-option__desc">Everyone in this workspace can view and reply.</span>
                </span>
                <Check v-if="isShared" :size="14" :stroke-width="2" class="agents-visibility-option__check" aria-hidden="true" />
              </button>
            </div>
          </template>

          <template v-else-if="!isShared">
            <div class="agents-visibility-popover__head">
              <Lock :size="14" :stroke-width="1.85" aria-hidden="true" />
              <span class="agents-visibility-popover__title">Private thread</span>
            </div>
            <p class="agents-visibility-popover__desc">
              Only you can see this conversation. Notes saved here stay in your personal memory for this agent; workspace tools and shared memory still apply.
            </p>

            <template v-if="canShare">
              <div v-if="!confirmingShare" class="agents-visibility-popover__actions">
                <button
                  type="button"
                  class="k-btn k-btn--primary k-btn--sm agents-visibility-popover__cta"
                  :disabled="busy"
                  data-testid="thread-visibility-share-btn"
                  @click="startShareConfirm"
                >
                  <Share2 :size="13" :stroke-width="1.85" aria-hidden="true" />
                  <span>Share with workspace</span>
                </button>
              </div>
              <div v-else class="agents-visibility-confirm" data-testid="thread-visibility-confirm">
                <p class="agents-visibility-confirm__note">
                  Everyone in this workspace will be able to read and reply. Sharing cannot be undone.
                </p>
                <p v-if="sideQuestionCount > 0" class="agents-visibility-confirm__extra">
                  {{ sideQuestionCount === 1 ? 'The attached Side Question will also be shared.' : `All ${sideQuestionCount} attached Side Questions will also be shared.` }}
                </p>
                <p v-if="hasAttachments" class="agents-visibility-confirm__extra">
                  Uploaded file attachments remain accessible only to whoever uploaded them.
                </p>
                <p v-if="error" class="agents-visibility-popover__error" role="alert">{{ error }}</p>
                <div class="agents-visibility-confirm__buttons">
                  <button
                    type="button"
                    class="k-btn k-btn--ghost k-btn--sm"
                    :disabled="busy"
                    @click="confirmingShare = false"
                  >
                    Cancel
                  </button>
                  <button
                    type="button"
                    class="k-btn k-btn--primary k-btn--sm"
                    :disabled="busy"
                    data-testid="thread-visibility-confirm-btn"
                    @click="confirmShare"
                  >
                    {{ busy ? 'Sharing…' : 'Confirm share' }}
                  </button>
                </div>
              </div>
            </template>
          </template>

          <template v-else>
            <div class="agents-visibility-popover__head">
              <Users :size="14" :stroke-width="1.85" aria-hidden="true" />
              <span class="agents-visibility-popover__title">Shared with workspace</span>
            </div>
            <p class="agents-visibility-popover__desc">
              Everyone in this workspace can view and reply to this thread.
            </p>
            <p v-if="createdBy" class="agents-visibility-popover__meta">
              Started by {{ createdBy }}
            </p>
          </template>
        </div>
      </Transition>
    </Teleport>
  </div>
</template>
