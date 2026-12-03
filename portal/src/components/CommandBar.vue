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
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ArrowRight, Hash, Search, Sparkles, X } from 'lucide-vue-next'
import { matchCommands, type Command } from '../lib/commands'

const props = withDefaults(defineProps<{
  open: boolean
  commands: Command[]
  recentIds?: string[]
  assistantAvailable?: boolean
}>(), {
  recentIds: () => [],
  assistantAvailable: false,
})

const emit = defineEmits<{
  close: []
  run: [command: Command]
  askAssistant: [query: string]
}>()

const query = ref('')
const activeIndex = ref(0)
const dialogRef = ref<HTMLElement | null>(null)
const inputRef = ref<HTMLInputElement | null>(null)
const listboxId = `command-bar-listbox-${Math.random().toString(36).slice(2, 9)}`
let previousFocus: HTMLElement | null = null

const matched = computed(() => matchCommands(query.value, props.commands, props.recentIds))
const trimmedQuery = computed(() => query.value.trim())
const showAssistantRow = computed(() => props.assistantAvailable && trimmedQuery.value.length > 0)

interface PaletteEntry {
  key: string
  kind: 'command' | 'assistant'
  command?: Command
  queryText?: string
  groupLabel: string
}

const flatEntries = computed<PaletteEntry[]>(() => {
  const entries: PaletteEntry[] = []
  for (const cmd of matched.value.recent) {
    entries.push({ key: `recent:${cmd.id}`, kind: 'command', command: cmd, groupLabel: 'Recent' })
  }
  for (const cmd of matched.value.actions) {
    entries.push({ key: `action:${cmd.id}`, kind: 'command', command: cmd, groupLabel: 'Actions' })
  }
  for (const cmd of matched.value.goto) {
    entries.push({ key: `goto:${cmd.id}`, kind: 'command', command: cmd, groupLabel: 'Go to' })
  }
  if (showAssistantRow.value) {
    entries.push({
      key: 'assistant:ask',
      kind: 'assistant',
      queryText: trimmedQuery.value,
      groupLabel: 'Assistant',
    })
  }
  return entries
})

const groupedSections = computed(() => {
  const sections: Array<{ label: string; items: Array<{ entry: PaletteEntry; index: number }> }> = []
  let current: { label: string; items: Array<{ entry: PaletteEntry; index: number }> } | null = null
  flatEntries.value.forEach((entry, index) => {
    if (!current || current.label !== entry.groupLabel) {
      current = { label: entry.groupLabel, items: [] }
      sections.push(current)
    }
    current.items.push({ entry, index })
  })
  return sections
})

function optionId(index: number): string {
  return `${listboxId}-option-${index}`
}

const activeOptionId = computed(() => (
  flatEntries.value.length > 0 && activeIndex.value >= 0 && activeIndex.value < flatEntries.value.length
    ? optionId(activeIndex.value)
    : undefined
))

function isEntryDisabled(entry: PaletteEntry | undefined): boolean {
  return Boolean(entry?.kind === 'command' && entry.command?.disabledReason)
}

watch(() => props.open, async (open) => {
  if (open) {
    previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
    query.value = ''
    activeIndex.value = 0
    await nextTick()
    inputRef.value?.focus()
  } else {
    const restore = previousFocus
    previousFocus = null
    await nextTick()
    if (restore && restore.isConnected) restore.focus()
  }
})

watch(flatEntries, (entries) => {
  if (entries.length === 0) {
    activeIndex.value = 0
    return
  }
  if (activeIndex.value >= entries.length) {
    activeIndex.value = 0
  }
})

function closeBar() {
  emit('close')
}

function moveActive(delta: number) {
  const count = flatEntries.value.length
  if (!count) return
  activeIndex.value = (activeIndex.value + delta + count) % count
  nextTick(() => {
    const el = document.getElementById(activeOptionId.value ?? '')
    el?.scrollIntoView({ block: 'nearest' })
  })
}

function selectEntry(entry: PaletteEntry | undefined) {
  if (!entry || isEntryDisabled(entry)) return
  if (entry.kind === 'assistant' && entry.queryText) {
    emit('askAssistant', entry.queryText)
    closeBar()
    return
  }
  if (entry.kind === 'command' && entry.command) {
    emit('run', entry.command)
    closeBar()
  }
}

function onDialogKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    closeBar()
    return
  }
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    moveActive(1)
    return
  }
  if (event.key === 'ArrowUp') {
    event.preventDefault()
    moveActive(-1)
    return
  }
  if (event.key === 'Enter') {
    event.preventDefault()
    selectEntry(flatEntries.value[activeIndex.value])
    return
  }
  if (event.key === 'Tab' && dialogRef.value) {
    const focusables = Array.from(
      dialogRef.value.querySelectorAll<HTMLElement>('input, button:not([disabled]), [tabindex]:not([tabindex="-1"])'),
    )
    if (!focusables.length) return
    const current = document.activeElement
    const idx = current instanceof HTMLElement ? focusables.indexOf(current) : -1
    const nextIdx = event.shiftKey
      ? (idx <= 0 ? focusables.length - 1 : idx - 1)
      : (idx + 1) % focusables.length
    event.preventDefault()
    focusables[nextIdx]?.focus()
  }
}

onBeforeUnmount(() => {
  previousFocus = null
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="fixed inset-0 z-50 flex items-start justify-center bg-surface-base/75 px-4 pt-[12vh] backdrop-blur-[1px]"
      @mousedown.self="closeBar"
    >
      <div
        ref="dialogRef"
        role="dialog"
        aria-modal="true"
        aria-label="Command bar"
        class="flex w-full max-w-[560px] flex-col overflow-hidden rounded-xl border border-border-default bg-surface-raised shadow-2xl"
        @keydown="onDialogKeydown"
      >
        <div class="flex items-center gap-2.5 border-b border-border-default px-3.5 py-2.5">
          <Search class="h-4 w-4 shrink-0 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
          <input
            ref="inputRef"
            v-model="query"
            type="text"
            role="combobox"
            aria-autocomplete="list"
            :aria-controls="listboxId"
            aria-expanded="true"
            aria-haspopup="listbox"
            :aria-activedescendant="activeOptionId"
            aria-label="Search commands or jump to a page"
            placeholder="Search or jump to..."
            class="min-w-0 flex-1 bg-transparent text-sm text-text-primary placeholder:text-text-muted focus:outline-none"
          />
          <button
            v-if="query"
            type="button"
            aria-label="Clear search"
            class="flex h-6 w-6 items-center justify-center rounded-md text-text-muted hover:bg-surface-hover hover:text-text-primary"
            @click="query = ''; inputRef?.focus()"
          >
            <X class="h-3.5 w-3.5" :stroke-width="1.75" />
          </button>
          <kbd class="hidden rounded border border-border-default bg-surface px-1.5 py-0.5 font-mono text-[10px] text-text-muted sm:inline-block">Esc</kbd>
        </div>

        <div
          :id="listboxId"
          role="listbox"
          aria-label="Commands"
          class="max-h-[55vh] overflow-y-auto p-1.5"
        >
          <p v-if="!flatEntries.length" class="px-3 py-8 text-center text-xs text-text-muted" role="status">
            No matching commands or pages.
          </p>

          <template v-for="section in groupedSections" :key="section.label">
            <div class="px-2.5 pb-1 pt-2 text-[10px] font-semibold uppercase tracking-[0.06em] text-text-muted first:pt-1">
              {{ section.label }}
            </div>
            <button
              v-for="{ entry, index } in section.items"
              :id="optionId(index)"
              :key="entry.key"
              type="button"
              role="option"
              tabindex="-1"
              :aria-selected="activeIndex === index"
              :aria-disabled="isEntryDisabled(entry) || undefined"
              class="flex w-full items-center gap-2.5 rounded-lg px-2.5 py-2 text-left transition-colors"
              :class="[
                activeIndex === index ? 'bg-surface-hover text-text-primary' : 'text-text-secondary hover:bg-surface-hover/70',
                isEntryDisabled(entry) ? 'cursor-not-allowed opacity-55' : 'cursor-pointer',
              ]"
              @mouseenter="activeIndex = index"
              @click="selectEntry(entry)"
            >
              <span class="flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface text-text-secondary">
                <Sparkles v-if="entry.kind === 'assistant'" class="h-3.5 w-3.5 text-accent" :stroke-width="1.75" aria-hidden="true" />
                <Hash v-else-if="entry.command?.group === 'action'" class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                <ArrowRight v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
              </span>

              <span class="min-w-0 flex-1">
                <template v-if="entry.kind === 'assistant'">
                  <span class="block truncate text-[13px] font-medium text-text-primary">Ask the assistant: "{{ entry.queryText }}"</span>
                </template>
                <template v-else-if="entry.command">
                  <span class="block truncate text-[13px] font-medium text-text-primary">{{ entry.command.title }}</span>
                  <span v-if="entry.command.disabledReason" class="block truncate text-[11px] text-text-muted">{{ entry.command.disabledReason }}</span>
                  <span v-else-if="entry.command.description" class="block truncate text-[11px] text-text-muted">{{ entry.command.description }}</span>
                </template>
              </span>

              <span v-if="entry.kind === 'command' && entry.command?.source" class="shrink-0 font-mono text-[10px] text-text-muted">
                {{ entry.command.source }}
              </span>
            </button>
          </template>
        </div>

        <footer class="flex items-center justify-between border-t border-border-default/70 px-3.5 py-2 text-[11px] text-text-muted">
          <span>Up/Down to navigate · Enter to run</span>
          <span class="hidden sm:inline">Esc to close</span>
        </footer>
      </div>
    </div>
  </Teleport>
</template>
