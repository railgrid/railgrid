<!--
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

<script setup lang="ts">
import { computed, ref } from 'vue'
import { AlertTriangle, ChevronRight } from 'lucide-vue-next'
import type { ConsentGroupDTO, ProviderConsentDTO } from '@/stores/providers'

const props = withDefaults(defineProps<{
  providerName: string
  consent?: ProviderConsentDTO | null
  condensed?: boolean
  showFootnote?: boolean
}>(), {
  consent: null,
  condensed: false,
  showFootnote: false,
})

const expandedGroups = ref<Record<string, boolean>>({})

const groups = computed(() => props.consent?.groups ?? [])
const hasSensitive = computed(() =>
  groups.value.some((group) => group.items.some((item) => item.sensitive)),
)

const condensedSummary = computed(() => {
  const parts: string[] = []
  for (const group of groups.value) {
    for (const item of group.items) {
      parts.push(item.text.charAt(0).toLowerCase() + item.text.slice(1))
    }
  }
  if (!parts.length) return 'no additional permissions.'
  return parts.join('; ') + '.'
})

function visibleItems(group: ConsentGroupDTO) {
  if (expandedGroups.value[group.where] || group.items.length <= 6) return group.items
  return group.items.slice(0, 6)
}

function hiddenCount(group: ConsentGroupDTO): number {
  if (expandedGroups.value[group.where] || group.items.length <= 6) return 0
  return group.items.length - 6
}

function toggleGroup(where: string) {
  expandedGroups.value = { ...expandedGroups.value, [where]: !expandedGroups.value[where] }
}
</script>

<template>
  <div v-if="consent && (groups.length || consent.footnote)" class="space-y-2.5 text-xs">
    <details
      v-if="condensed"
      :open="hasSensitive || undefined"
      class="group rounded-md border border-border-subtle bg-surface-raised/60"
    >
      <summary class="flex cursor-pointer list-none items-center justify-between gap-2 px-3 py-2 text-[11px] text-text-secondary hover:bg-surface-overlay/40">
        <span class="min-w-0 truncate">
          <strong class="font-medium text-text-primary">{{ providerName }}</strong> will be able to: {{ condensedSummary }}
        </span>
        <ChevronRight class="h-3.5 w-3.5 shrink-0 text-text-muted transition-transform group-open:rotate-90" :stroke-width="2" aria-hidden="true" />
      </summary>
      <div class="space-y-2.5 border-t border-border-subtle px-3 py-2.5">
        <div v-for="group in groups" :key="group.where">
          <p class="text-[11px] font-medium text-text-secondary">In {{ group.where }}</p>
          <ul class="mt-1 space-y-1">
            <li
              v-for="(item, idx) in visibleItems(group)"
              :key="idx"
              class="flex items-start gap-2 text-[11px]"
              :class="item.sensitive ? 'text-warning' : 'text-text-primary'"
            >
              <AlertTriangle
                v-if="item.sensitive"
                class="mt-0.5 h-3.5 w-3.5 shrink-0 text-warning"
                :stroke-width="2"
                aria-label="Sensitive permission"
              />
              <span v-else class="mt-0.5 inline-block w-3.5 shrink-0 text-center text-text-muted" aria-hidden="true">•</span>
              <div class="min-w-0 flex-1">
                <span>{{ item.text }}</span>
                <p v-if="item.note" class="mt-0.5 text-[10px] text-text-muted">“{{ item.note }}”</p>
              </div>
            </li>
          </ul>
          <button
            v-if="hiddenCount(group) > 0"
            type="button"
            class="k-btn k-btn--text mt-1 px-0 py-0.5 text-[10px] text-accent"
            @click="toggleGroup(group.where)"
          >
            and {{ hiddenCount(group) }} more
          </button>
        </div>
      </div>
    </details>

    <template v-else>
      <p class="text-[11px] font-medium text-text-primary">{{ providerName }} will be able to:</p>
      <div v-for="group in groups" :key="group.where" class="pl-2">
        <p class="text-[11px] font-medium text-text-secondary">In {{ group.where }}</p>
        <ul class="mt-1 space-y-1">
          <li
            v-for="(item, idx) in visibleItems(group)"
            :key="idx"
            class="flex items-start gap-2 text-[11px]"
            :class="item.sensitive ? 'text-warning' : 'text-text-primary'"
          >
            <AlertTriangle
              v-if="item.sensitive"
              class="mt-0.5 h-3.5 w-3.5 shrink-0 text-warning"
              :stroke-width="2"
              aria-label="Sensitive permission"
            />
            <span v-else class="mt-0.5 inline-block w-3.5 shrink-0 text-center text-text-muted" aria-hidden="true">•</span>
            <div class="min-w-0 flex-1">
              <span>{{ item.text }}</span>
              <p v-if="item.note" class="mt-0.5 text-[10px] text-text-muted">“{{ item.note }}”</p>
            </div>
          </li>
        </ul>
        <button
          v-if="hiddenCount(group) > 0"
          type="button"
          class="k-btn k-btn--text mt-1 px-0 py-0.5 text-[10px] text-accent"
          @click="toggleGroup(group.where)"
        >
          and {{ hiddenCount(group) }} more
        </button>
      </div>
    </template>

    <p v-if="showFootnote && consent.footnote" class="text-[11px] text-text-muted">
      {{ consent.footnote }}
    </p>
  </div>
</template>
