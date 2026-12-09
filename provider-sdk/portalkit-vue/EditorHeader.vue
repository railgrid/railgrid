<!--
  CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
  under providers/*/portal/src/portalkit/; edit here and run
  `make sync-portalkit`.
-->
<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'
import { Share2 } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import ActionMenu, { type ActionMenuItem } from './ActionMenu.vue'
import ResourceBackLink from './ResourceBackLink.vue'

const props = withDefaults(defineProps<{
  title: string
  backLabel: string
  backHref?: string
  editableTitle?: boolean
  showShare?: boolean
  shareLabel?: string
  shareDisabled?: boolean
  overflowItems?: readonly ActionMenuItem[]
  overflowLabel?: string
  compact?: boolean
}>(), {
  backHref: '#',
  editableTitle: true,
  showShare: true,
  shareLabel: 'Share',
  shareDisabled: false,
  overflowItems: () => [],
  overflowLabel: 'More actions',
  compact: false,
})

const emit = defineEmits<{
  back: []
  rename: [title: string]
  share: []
  selectOverflow: [id: string]
}>()

ensureRailgridUIStyles()

const editing = ref(false)
const draftTitle = ref(props.title)
const titleInput = ref<HTMLInputElement | null>(null)
const titleButton = ref<HTMLButtonElement | null>(null)

watch(() => props.title, value => {
  if (!editing.value) draftTitle.value = value
})

function startEditing(): void {
  if (!props.editableTitle) return
  draftTitle.value = props.title
  editing.value = true
  void nextTick(() => {
    titleInput.value?.focus()
    titleInput.value?.select()
  })
}

function commitTitle(): void {
  if (!editing.value) return
  const nextTitle = draftTitle.value.trim()
  editing.value = false
  if (nextTitle && nextTitle !== props.title) emit('rename', nextTitle)
  else draftTitle.value = props.title
  void nextTick(() => titleButton.value?.focus())
}

function cancelTitle(): void {
  editing.value = false
  draftTitle.value = props.title
  void nextTick(() => titleButton.value?.focus())
}

function handleTitleKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter') {
    event.preventDefault()
    commitTitle()
  } else if (event.key === 'Escape') {
    event.preventDefault()
    cancelTitle()
  }
}

defineExpose({ focusTitleEditor: startEditing })
</script>

<template>
  <header class="k-editor-header">
    <div class="k-editor-header__left">
      <slot name="leading" />
      <ResourceBackLink :href="backHref" :icon-only="compact" @back="emit('back')">{{ backLabel }}</ResourceBackLink>
      <span class="k-editor-header__divider" aria-hidden="true" />
      <span v-if="$slots['kind-icon']" class="k-editor-header__kind" aria-hidden="true">
        <slot name="kind-icon" />
      </span>
      <slot name="title-prefix" />
      <input
        v-if="editing"
        ref="titleInput"
        v-model="draftTitle"
        type="text"
        class="k-editor-header__title-input"
        aria-label="Title"
        @keydown="handleTitleKeydown"
        @blur="commitTitle"
      />
      <button
        v-else-if="editableTitle"
        ref="titleButton"
        type="button"
        class="k-editor-header__title"
        title="Click to rename"
        @click="startEditing"
      >
        {{ title }}
      </button>
      <span v-else class="k-editor-header__title k-editor-header__title--static">{{ title }}</span>
      <slot name="title-suffix" />
      <slot name="status" />
    </div>

    <div class="k-editor-header__right">
      <slot name="presence" />
      <slot name="actions" />
      <button
        v-if="showShare"
        type="button"
        class="k-btn k-btn--primary"
        :disabled="shareDisabled"
        @click="emit('share')"
      >
        <Share2 :size="14" :stroke-width="2" aria-hidden="true" />
        <span>{{ shareLabel }}</span>
      </button>
      <slot name="overflow">
        <ActionMenu
          v-if="overflowItems.length"
          :label="overflowLabel"
          :items="overflowItems"
          @select="emit('selectOverflow', $event)"
        />
      </slot>
    </div>
  </header>
</template>
