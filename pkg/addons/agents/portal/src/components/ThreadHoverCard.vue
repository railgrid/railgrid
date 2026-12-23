<script setup lang="ts">
import { computed } from 'vue'
import { AppWindow, Clock, Folder, Lock, Users } from 'lucide-vue-next'
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import type { ProviderBrand } from '../providerBrand'

const props = defineProps<{
  open: boolean
  anchorRect: DOMRect | null
  title: string
  groupKind: 'project' | 'folder' | 'none'
  groupLabel: string
  agentDisplayName: string
  agentToneClass: string
  modelLabel: string
  effortLabel: string
  providerBrand: ProviderBrand | null
  updatedLabel: string
  archived: boolean
  visibility?: 'private' | 'shared'
  creatorLabel?: string
}>()

const cardStyle = computed<Record<string, string> | null>(() => {
  if (!props.open || !props.anchorRect || typeof window === 'undefined') return null
  if (props.anchorRect.width <= 0 || props.anchorRect.height <= 0) return null
  if (typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches) {
    return null
  }
  const CARD_WIDTH = 280
  const GAP = 8
  const MARGIN = 12
  const left = props.anchorRect.right + GAP
  if (left + CARD_WIDTH + MARGIN > window.innerWidth) return null
  const estimatedHeight = 148
  const maxTop = Math.max(MARGIN, window.innerHeight - estimatedHeight - MARGIN)
  const top = Math.max(MARGIN, Math.min(props.anchorRect.top - 4, maxTop))
  return {
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${CARD_WIDTH}px`,
  }
})
</script>

<template>
  <Teleport to="body">
    <aside
      v-if="cardStyle"
      class="agents-thread-hover-card"
      :style="cardStyle"
      role="tooltip"
      data-testid="thread-hover-card"
    >
      <div class="agents-thread-hover-card__head">
        <div class="agents-thread-hover-card__title">{{ title }}</div>
        <span v-if="archived" class="agents-thread-hover-card__pill">Settled</span>
      </div>
      <div class="agents-thread-hover-card__meta">
        <div v-if="groupKind !== 'none' && groupLabel" class="agents-thread-hover-card__row">
          <AppWindow v-if="groupKind === 'project'" :size="13" :stroke-width="1.75" class="agents-thread-hover-card__icon" aria-hidden="true" />
          <Folder v-else :size="13" :stroke-width="1.75" class="agents-thread-hover-card__icon" aria-hidden="true" />
          <span class="agents-thread-hover-card__text">{{ groupLabel }}</span>
        </div>
        <div class="agents-thread-hover-card__row">
          <span class="agents-threads-item__dot agents-thread-hover-card__dot" :class="agentToneClass" aria-hidden="true" />
          <span class="agents-thread-hover-card__text">{{ agentDisplayName }}</span>
          <template v-if="modelLabel">
            <span class="agents-thread-hover-card__sep" aria-hidden="true">·</span>
            <AIProviderBrandIcon v-if="providerBrand" :brand="providerBrand" :size="12" />
            <span class="agents-thread-hover-card__text">{{ modelLabel }}{{ effortLabel ? ` ${effortLabel}` : '' }}</span>
          </template>
        </div>
        <div v-if="updatedLabel" class="agents-thread-hover-card__row">
          <Clock :size="13" :stroke-width="1.75" class="agents-thread-hover-card__icon" aria-hidden="true" />
          <span class="agents-thread-hover-card__text">{{ updatedLabel }}</span>
        </div>
        <div class="agents-thread-hover-card__row" data-testid="thread-hover-visibility">
          <Users v-if="visibility === 'shared'" :size="13" :stroke-width="1.75" class="agents-thread-hover-card__icon" aria-hidden="true" />
          <Lock v-else :size="13" :stroke-width="1.75" class="agents-thread-hover-card__icon" aria-hidden="true" />
          <span class="agents-thread-hover-card__text">
            {{ visibility === 'shared' ? 'Shared with workspace' : 'Private' }}
            <template v-if="creatorLabel"> · {{ creatorLabel }}</template>
          </span>
        </div>
      </div>
    </aside>
  </Teleport>
</template>
