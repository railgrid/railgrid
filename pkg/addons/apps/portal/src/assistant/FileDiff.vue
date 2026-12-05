<script setup lang="ts">
// The diff of one file change, as the action feed's mutation carries it
// (unified, at most 16 KiB). New in the v2 port: v1's action log showed the
// row only; the payload now has the change, so an edit row opens onto it.
import { computed } from 'vue'
import { FileCode2 } from 'lucide-vue-next'
import type { Mutation } from './types'

const props = defineProps<{ mutation: Mutation }>()
const emit = defineEmits<{ 'open-file': [path: string] }>()

type Line = { kind: 'add' | 'del' | 'hunk' | 'meta' | 'ctx'; text: string }

const lines = computed<Line[]>(() => (props.mutation.diff ?? '').replace(/\n$/, '').split('\n').map(text => {
  if (text.startsWith('@@')) return { kind: 'hunk', text }
  if (text.startsWith('+++') || text.startsWith('---') || text.startsWith('diff ') || text.startsWith('index ')) return { kind: 'meta', text }
  if (text.startsWith('+')) return { kind: 'add', text }
  if (text.startsWith('-')) return { kind: 'del', text }
  return { kind: 'ctx', text }
}))

const path = computed(() => props.mutation.path || props.mutation.paths?.[0] || '')
const summary = computed(() => {
  const m = props.mutation
  const parts: string[] = []
  if (m.previousPath && m.path && m.previousPath !== m.path) parts.push(`${m.previousPath} → ${m.path}`)
  if (m.additions !== undefined || m.deletions !== undefined) parts.push(`+${m.additions ?? 0} -${m.deletions ?? 0}`)
  if (!m.changed) parts.push('No change')
  return parts.join(' · ')
})
</script>

<template>
  <div class="mt-1 overflow-hidden rounded-md border border-border-subtle bg-surface">
    <div class="flex min-w-0 items-center gap-2 border-b border-border-subtle px-2.5 py-1.5 text-[11px] text-text-muted">
      <FileCode2 class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
      <span class="min-w-0 flex-1 truncate font-mono text-text-secondary" :title="path">{{ path || 'File change' }}</span>
      <span v-if="summary" class="shrink-0 font-mono">{{ summary }}</span>
      <button
        v-if="path"
        type="button"
        class="app-studio-touch-target shrink-0 rounded-sm px-1.5 py-0.5 font-medium text-accent transition hover:bg-accent-subtle focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
        @click="emit('open-file', path)"
      >
        Open
      </button>
    </div>
    <pre
      v-if="lines.length && mutation.diff"
      class="m-0 max-h-72 overflow-auto py-1 font-mono text-[11px] leading-[18px]"
      :aria-label="`Changes to ${path || 'the file'}`"
    ><span
        v-for="(line, index) in lines"
        :key="index"
        class="block whitespace-pre px-2.5"
        :class="{
          'bg-success-subtle text-success': line.kind === 'add',
          'bg-danger-subtle text-danger': line.kind === 'del',
          'text-accent': line.kind === 'hunk',
          'text-text-muted': line.kind === 'meta',
          'text-text-secondary': line.kind === 'ctx',
        }"
      >{{ line.text || ' ' }}</span></pre>
    <p v-else class="m-0 px-2.5 py-2 text-[11px] text-text-muted">No diff was recorded for this change.</p>
    <p v-if="mutation.diffTruncated" class="m-0 border-t border-border-subtle px-2.5 py-1.5 text-[11px] text-text-muted">
      The diff is longer than shown. Open the file to see all of it.
    </p>
  </div>
</template>
