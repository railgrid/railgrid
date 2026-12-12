<!-- Searchable multi-select model catalog with curated recommendations,
     already-added guards, and manual exact-ID entry fallback. -->
<script setup lang="ts">
import { Check, Loader2, RefreshCw } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import { filterModelCatalog, recommendedModelsFor } from '../model-picker'
import type { ProviderType } from '../types'

interface PickerRow {
  id: string
  badge?: { text: string; variant: 'accent' | 'success' | 'muted' }
}

interface PickerGroup {
  key: string
  label: string
  items: PickerRow[]
}

const props = withDefaults(defineProps<{
  models: string[]
  modelValue: string[]
  providerType?: ProviderType
  addedIds?: string[]
  disabled?: boolean
  refreshing?: boolean
  showRefresh?: boolean
  emptyText?: string
}>(), {
  addedIds: () => [],
  disabled: false,
  refreshing: false,
  showRefresh: false,
  emptyText: 'No models listed. Type an exact model ID above to add it manually.',
})

const emit = defineEmits<{
  'update:modelValue': [ids: string[]]
  refresh: []
}>()

const query = ref('')
const addedSet = computed(() => new Set(props.addedIds))
const selectedSet = computed(() => new Set(props.modelValue))
const catalogSet = computed(() => new Set(props.models))
const recommended = computed(() => recommendedModelsFor(props.providerType, props.models))
const filtered = computed(() => filterModelCatalog(props.models, query.value, recommended.value))

function rowFor(id: string, defaultBadge?: PickerRow['badge']): PickerRow {
  if (addedSet.value.has(id)) return { id, badge: { text: 'Added', variant: 'success' } }
  return defaultBadge ? { id, badge: defaultBadge } : { id }
}

const groups = computed<PickerGroup[]>(() => {
  const result: PickerGroup[] = []
  if (filtered.value.recommended.length) {
    result.push({
      key: 'recommended',
      label: 'Recommended',
      items: filtered.value.recommended.map(id => rowFor(id, { text: 'Recommended', variant: 'accent' })),
    })
  }
  if (filtered.value.others.length) {
    result.push({
      key: 'others',
      label: filtered.value.recommended.length ? 'All listed models' : 'Available models',
      items: filtered.value.others.map(id => rowFor(id)),
    })
  }
  const q = query.value.trim().toLowerCase()
  const customSelected = props.modelValue.filter(id => !catalogSet.value.has(id) && (!q || id.toLowerCase().includes(q)))
  const customAdd = filtered.value.customID && !selectedSet.value.has(filtered.value.customID) ? filtered.value.customID : null
  if (customSelected.length || customAdd) {
    const items = customSelected.map(id => rowFor(id, { text: 'Custom ID', variant: 'muted' }))
    if (customAdd) items.push(rowFor(customAdd, { text: 'Add exact ID', variant: 'muted' }))
    result.push({ key: 'custom', label: 'Custom ID', items })
  }
  return result
})

function toggle(id: string) {
  if (props.disabled || addedSet.value.has(id)) return
  const wasSelected = selectedSet.value.has(id)
  const isCustom = id === filtered.value.customID
  emit('update:modelValue', wasSelected
    ? props.modelValue.filter(item => item !== id)
    : [...props.modelValue, id])
  if (isCustom && !wasSelected) query.value = ''
}

function onSearchEnter() {
  if (props.disabled) return
  const customID = filtered.value.customID
  if (customID && !addedSet.value.has(customID) && !selectedSet.value.has(customID)) {
    toggle(customID)
    return
  }
  const selectable = groups.value
    .flatMap(group => group.items)
    .filter(item => !addedSet.value.has(item.id))
  if (selectable.length === 1) {
    const only = selectable[0]
    const wasSelected = selectedSet.value.has(only.id)
    toggle(only.id)
    if (!wasSelected) query.value = ''
  }
}

const searchPlaceholder = computed(() => props.models.length
  ? `Filter ${props.models.length} model${props.models.length === 1 ? '' : 's'} or enter an exact ID…`
  : 'Enter an exact model ID…')
</script>

<template>
  <div class="ai-picker">
    <div class="ai-picker__search">
      <input
        v-model="query"
        type="search"
        class="k-input"
        :placeholder="searchPlaceholder"
        aria-label="Filter models or enter an exact model ID"
        :disabled="disabled"
        @keydown.enter.prevent="onSearchEnter"
      >
      <button
        v-if="showRefresh"
        type="button"
        class="k-icon-action"
        aria-label="Refresh models"
        title="Refresh models"
        :disabled="disabled || refreshing"
        :aria-busy="refreshing || undefined"
        @click="emit('refresh')"
      >
        <Loader2 v-if="refreshing" class="k-spin" aria-hidden="true" />
        <RefreshCw v-else :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>

    <div class="ai-picker__list" role="listbox" aria-multiselectable="true" aria-label="Models">
      <template v-for="group in groups" :key="group.key">
        <div class="ai-picker__group">{{ group.label }}</div>
        <div class="ai-picker__items" role="group" :aria-label="group.label">
          <button
            v-for="item in group.items"
            :key="`${group.key}-${item.id}`"
            type="button"
            role="option"
            class="ai-picker__row"
            :class="{ 'is-selected': selectedSet.has(item.id) }"
            :aria-selected="selectedSet.has(item.id)"
            :disabled="disabled || addedSet.has(item.id)"
            @click="toggle(item.id)"
          >
            <span class="ai-picker__row-main">
              <span
                class="ai-picker__check"
                :class="{ 'is-checked': selectedSet.has(item.id) || addedSet.has(item.id) }"
                aria-hidden="true"
              >
                <Check v-if="selectedSet.has(item.id) || addedSet.has(item.id)" :size="12" :stroke-width="2.5" />
              </span>
              <code class="ai-picker__id">{{ item.id }}</code>
            </span>
            <span v-if="item.badge" class="ai-picker__meta">
              <span
                class="k-badge k-badge--label"
                :class="item.badge.variant === 'success' ? 'k-badge--success' : item.badge.variant === 'accent' ? 'ai-picker__tag--accent' : 'k-badge--muted'"
              >{{ item.badge.text }}</span>
            </span>
          </button>
        </div>
      </template>

      <p v-if="!groups.length" class="ai-picker__empty">
        {{ refreshing ? 'Refreshing models…' : emptyText }}
      </p>
    </div>
  </div>
</template>
