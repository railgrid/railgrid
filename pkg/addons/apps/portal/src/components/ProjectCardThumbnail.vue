<script setup lang="ts">
import { computed } from 'vue'
import { AppWindow, Blocks, Clock, Cpu, Database, Layers, Server, Terminal } from 'lucide-vue-next'
import { classifyProjectThumbnail, tintTokenStyles } from '../projectThumbnailArchetype'
import type { DevelopmentTemplate, Project } from '../types'

const props = defineProps<{
  project: Project
  template?: DevelopmentTemplate | null
  thumbnailUrl?: string
  refreshing?: boolean
}>()

const descriptor = computed(() => classifyProjectThumbnail(props.project, props.template))
const tintStyle = computed(() => tintTokenStyles(descriptor.value.tint))
const isAddon = computed(() => descriptor.value.archetype.startsWith('addon-'))

const apiRows = computed(() => {
  const rows: Array<{ tag: string; label: string; tint: 'indigo' | 'emerald' | 'sky' }> = [
    { tag: 'HTTP', label: 'Endpoints', tint: 'indigo' },
  ]
  if (descriptor.value.hasDatabase) {
    rows.push({ tag: 'SQL', label: 'Postgres', tint: 'emerald' })
  }
  if (descriptor.value.hasCache) {
    rows.push({ tag: 'KV', label: 'Redis', tint: 'sky' })
  }
  if (!descriptor.value.hasDatabase && !descriptor.value.hasCache) {
    rows.push({ tag: 'JSON', label: 'No UI', tint: 'sky' })
  }
  return rows
})

const serviceIcon = computed(() => (descriptor.value.hasDatabase ? Database : Layers))
</script>

<template>
  <div class="relative aspect-[16/9] overflow-hidden border-b border-border-subtle bg-surface">
    <img
      v-if="thumbnailUrl && descriptor.supportsScreenshot"
      :src="thumbnailUrl"
      :alt="`${project.displayName} app preview`"
      class="absolute inset-0 z-10 h-full w-full object-cover object-top"
    />

    <!-- Add-on Blueprints (ConsolePages + AddonServer) -->
    <div
      v-else-if="isAddon"
      class="app-studio-blueprint-canvas absolute inset-0"
      aria-hidden="true"
    >
      <div
        class="pointer-events-none absolute inset-0"
        :style="{ background: `radial-gradient(circle at 22% 85%, ${tintStyle.background}, transparent 60%)` }"
      />

      <!-- Mini Railgrid Console Frame -->
      <div class="absolute inset-x-4 top-3.5 bottom-3.5 flex overflow-hidden rounded-md border border-border-default bg-surface-raised">
        <!-- Left Console Rail (plugs into workspace) -->
        <div class="flex w-10 shrink-0 flex-col gap-1.5 border-r border-border-subtle bg-surface-overlay p-1.5">
          <div class="h-1.5 w-5 rounded-xs bg-text-muted/25" />
          <div class="mt-0.5 h-2 w-full rounded-xs bg-text-muted/15" />
          <div
            v-if="descriptor.archetype === 'addon-console'"
            class="flex h-2.5 w-full items-center rounded-xs px-1"
            :style="{ backgroundColor: tintStyle.background, border: `1px solid ${tintStyle.color}`, boxShadow: '0 0 8px var(--color-accent-glow)' }"
          >
            <span class="h-1 w-1 rounded-full" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div v-else class="h-2 w-full rounded-xs bg-text-muted/15" />
          <div
            v-if="descriptor.archetype !== 'addon-console'"
            class="flex h-2.5 w-full items-center rounded-xs px-1"
            :style="{ backgroundColor: tintStyle.background, border: `1px solid ${tintStyle.color}`, boxShadow: '0 0 8px var(--color-accent-glow)' }"
          >
            <span class="h-1 w-1 rounded-full" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div v-else class="h-2 w-3/4 rounded-xs bg-text-muted/10" />
        </div>

        <!-- Embedded Console Page Pane -->
        <div v-if="descriptor.archetype === 'addon-console'" class="flex min-w-0 flex-1 flex-col justify-between p-2.5">
          <div class="flex items-center justify-between gap-2 border-b border-border-subtle pb-1.5">
            <div class="h-2 w-16 rounded-xs bg-text-primary/15" />
            <div class="h-2 w-7 rounded-xs" :style="{ backgroundColor: tintStyle.background }" />
          </div>
          <div class="my-auto grid grid-cols-2 gap-2 pt-1">
            <div class="flex min-w-0 flex-col justify-between gap-1.5 rounded-sm border border-border-subtle bg-surface p-2">
              <span class="block truncate font-mono text-[11px] font-medium leading-none" :style="{ color: tintStyle.color }">Objects</span>
              <div class="h-1.5 w-4/5 rounded-xs bg-text-muted/20" />
            </div>
            <div class="flex min-w-0 flex-col justify-between gap-1.5 rounded-sm border border-border-subtle bg-surface p-2">
              <span class="block truncate font-mono text-[11px] font-medium leading-none text-text-secondary">MCP</span>
              <div class="h-1.5 w-3/4 rounded-xs bg-text-muted/20" />
            </div>
          </div>
        </div>

        <div v-else-if="descriptor.archetype === 'addon-database'" class="flex min-w-0 flex-1 flex-col justify-between p-2.5">
          <div class="flex min-w-0 items-center justify-between gap-2 rounded-sm border border-border-subtle bg-surface px-2 py-1">
            <span class="block min-w-0 truncate font-mono text-[11px] font-medium leading-none" :style="{ color: tintStyle.color }">Objects</span>
            <span class="shrink-0 font-mono text-[11px] leading-none text-text-muted">Verbs</span>
          </div>
          <div class="mx-auto h-2.5 w-px bg-border-default" />
          <div class="grid grid-cols-2 gap-2">
            <div class="min-w-0 rounded-sm border border-border-subtle bg-surface px-2 py-1 text-center">
              <span class="block truncate font-mono text-[11px] leading-none text-text-secondary">Postgres</span>
            </div>
            <div class="min-w-0 rounded-sm border border-border-subtle bg-surface px-2 py-1 text-center">
              <span class="block truncate font-mono text-[11px] leading-none text-text-secondary">MCP</span>
            </div>
          </div>
        </div>

        <div v-else class="flex min-w-0 flex-1 flex-col justify-between p-2.5">
          <div class="flex min-w-0 items-center justify-between gap-2 rounded-sm border border-border-subtle bg-surface px-2 py-1">
            <span class="block min-w-0 truncate font-mono text-[11px] font-medium leading-none" :style="{ color: tintStyle.color }">Kinds</span>
            <span class="shrink-0 font-mono text-[11px] leading-none text-text-muted">API</span>
          </div>
          <div class="flex h-2.5 justify-around px-6">
            <div class="h-full w-px bg-border-default" />
            <div class="h-full w-px bg-border-default" />
          </div>
          <div class="grid grid-cols-2 gap-2">
            <div class="min-w-0 rounded-sm border border-border-subtle bg-surface px-2 py-1 text-center">
              <span class="block truncate font-mono text-[11px] leading-none text-text-secondary">{{ descriptor.hasReconciler ? 'Reconciler' : 'Endpoints' }}</span>
            </div>
            <div class="min-w-0 rounded-sm border border-border-subtle bg-surface px-2 py-1 text-center">
              <span class="block truncate font-mono text-[11px] leading-none text-text-secondary">{{ descriptor.hasDatabase ? 'Postgres' : (descriptor.hasReconciler && descriptor.hasEndpoints ? 'Endpoints' : 'MCP') }}</span>
            </div>
          </div>
        </div>
      </div>

      <div
        class="absolute bottom-2.5 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm"
        :style="{ color: tintStyle.color }"
      >
        <Blocks class="h-4 w-4" :stroke-width="1.75" />
      </div>
    </div>

    <!-- Worker Pipeline Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'worker'"
      class="app-studio-blueprint-canvas absolute inset-0"
      aria-hidden="true"
    >
      <div
        class="pointer-events-none absolute inset-0"
        :style="{ background: `radial-gradient(circle at 50% 48%, ${tintStyle.background}, transparent 65%)` }"
      />

      <div class="absolute inset-x-4 top-4 bottom-8 flex items-center justify-between gap-2">
        <!-- Incoming event tracks -->
        <div class="flex min-w-0 flex-1 flex-col gap-2.5">
          <div class="flex items-center">
            <div class="h-px flex-1 border-t border-dashed border-border-default" />
            <span class="ml-1 h-2 w-2 rounded-full" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div class="flex items-center">
            <div class="h-px flex-1 opacity-45" :style="{ backgroundColor: tintStyle.color }" />
            <span class="ml-1 h-2 w-2 rounded-full opacity-70" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div class="flex items-center">
            <div class="h-px flex-1 border-t border-dashed border-border-default" />
            <span class="ml-1 h-2 w-2 rounded-full bg-border-default" />
          </div>
        </div>

        <!-- Centered Worker compute node -->
        <div
          class="flex shrink-0 flex-col items-center gap-1 rounded-md bg-surface-raised px-3 py-2 shadow-sm"
          :style="{ border: `1px solid ${tintStyle.color}` }"
        >
          <Cpu class="h-4 w-4" :style="{ color: tintStyle.color }" :stroke-width="1.75" />
          <span class="font-mono text-[11px] font-medium leading-none text-text-primary">Worker</span>
        </div>

        <!-- Downstream persistence branches (or balanced outgoing tracks when stateless) -->
        <div v-if="descriptor.storageChips.length" class="flex shrink-0 items-center">
          <svg width="20" height="48" viewBox="0 0 20 48" fill="none" class="text-border-default">
            <path
              v-if="descriptor.storageChips.length > 1"
              d="M0 24 H9 V10 H20 M9 24 V38 H20"
              stroke="currentColor"
              stroke-width="1.2"
            />
            <path v-else d="M0 24 H20" stroke="currentColor" stroke-width="1.2" />
          </svg>
          <div class="flex flex-col gap-1.5">
            <div
              v-for="chip in descriptor.storageChips"
              :key="chip"
              class="rounded-sm border border-border-subtle bg-surface-raised px-2 py-1 font-mono text-[11px] leading-none text-text-secondary"
            >
              {{ chip }}
            </div>
          </div>
        </div>
        <div v-else class="flex min-w-0 flex-1 flex-col gap-2.5">
          <div class="flex items-center">
            <span class="mr-1 h-2 w-2 rounded-full bg-border-default" />
            <div class="h-px flex-1 border-t border-dashed border-border-default" />
          </div>
          <div class="flex items-center">
            <span class="mr-1 h-2 w-2 rounded-full opacity-70" :style="{ backgroundColor: tintStyle.color }" />
            <div class="h-px flex-1 opacity-45" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div class="flex items-center">
            <span class="mr-1 h-2 w-2 rounded-full" :style="{ backgroundColor: tintStyle.color }" />
            <div class="h-px flex-1 border-t border-dashed border-border-default" />
          </div>
        </div>
      </div>

      <div
        class="absolute bottom-2.5 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm"
        :style="{ color: tintStyle.color }"
      >
        <Cpu class="h-4 w-4" :stroke-width="1.75" />
      </div>
    </div>

    <!-- Scheduled Job Timeline Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'cron'"
      class="app-studio-blueprint-canvas absolute inset-0"
      aria-hidden="true"
    >
      <div
        class="pointer-events-none absolute inset-0"
        :style="{ background: `radial-gradient(circle at 65% 45%, ${tintStyle.background}, transparent 62%)` }"
      />

      <div class="absolute inset-x-5 top-4 bottom-8 flex flex-col justify-center gap-2.5">
        <div class="flex items-center justify-between gap-2">
          <span class="rounded-sm border border-border-subtle bg-surface-raised px-2 py-1 font-mono text-[11px] font-medium leading-none text-text-primary">SCHEDULED</span>
          <span class="font-mono text-[11px] leading-none" :style="{ color: tintStyle.color }">
            {{ descriptor.storageChips[0] ?? 'CronJob' }}
          </span>
        </div>

        <div class="relative flex items-center justify-between rounded-md border border-border-subtle bg-surface-raised px-3 py-2.5">
          <div class="absolute right-4 left-4 top-1/2 h-px -translate-y-1/2 bg-border-default" />
          <span class="relative h-2.5 w-2.5 rounded-full bg-success" />
          <span class="relative h-2.5 w-2.5 rounded-full bg-success" />
          <span class="relative h-2.5 w-2.5 rounded-full bg-success" />
          <span
            class="relative h-3 w-3 rounded-full"
            :style="{ backgroundColor: tintStyle.color, boxShadow: `0 0 0 4px ${tintStyle.background}` }"
          />
          <span class="relative h-2.5 w-2.5 rounded-full border border-border-default bg-surface" />
        </div>
      </div>

      <div
        class="absolute bottom-2.5 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm"
        :style="{ color: tintStyle.color }"
      >
        <Clock class="h-4 w-4" :stroke-width="1.75" />
      </div>
    </div>

    <!-- Headless API Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'api'"
      class="app-studio-blueprint-canvas absolute inset-0"
      aria-hidden="true"
    >
      <div
        class="pointer-events-none absolute inset-0"
        :style="{ background: `radial-gradient(circle at 22% 85%, ${tintStyle.background}, transparent 60%)` }"
      />

      <div class="absolute inset-x-4 top-3.5 bottom-7 flex flex-col justify-center gap-1.5">
        <div
          v-for="row in apiRows"
          :key="row.tag"
          class="flex items-center gap-2 rounded-md border border-border-subtle bg-surface-raised px-2.5 py-1.5"
        >
          <span
            class="rounded-sm px-1.5 py-0.5 font-mono text-[11px] font-medium leading-none"
            :style="tintTokenStyles(row.tint)"
          >
            {{ row.tag }}
          </span>
          <span class="truncate font-mono text-[11px] text-text-secondary">{{ row.label }}</span>
        </div>
      </div>

      <div
        class="absolute bottom-2.5 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm"
        :style="{ color: tintStyle.color }"
      >
        <Server class="h-4 w-4" :stroke-width="1.75" />
      </div>
    </div>

    <!-- Packaged Service Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'service'"
      class="app-studio-blueprint-canvas absolute inset-0"
      aria-hidden="true"
    >
      <div
        class="pointer-events-none absolute inset-0"
        :style="{ background: `radial-gradient(circle at 50% 45%, ${tintStyle.background}, transparent 62%)` }"
      />

      <div class="absolute inset-x-5 top-4 bottom-8 flex items-center justify-center">
        <div class="flex items-center gap-2.5 rounded-md border border-border-default bg-surface-raised px-3.5 py-2.5 shadow-sm">
          <component :is="serviceIcon" class="h-4 w-4 shrink-0" :style="{ color: tintStyle.color }" :stroke-width="1.75" />
          <div class="flex flex-col gap-1">
            <span class="font-mono text-[11px] font-medium leading-none text-text-primary">Service</span>
            <span v-if="descriptor.storageChips.length" class="font-mono text-[11px] leading-none text-text-muted">
              {{ descriptor.storageChips.join(' · ') }}
            </span>
          </div>
        </div>
      </div>

      <div
        class="absolute bottom-2.5 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm"
        :style="{ color: tintStyle.color }"
      >
        <component :is="serviceIcon" class="h-4 w-4" :stroke-width="1.75" />
      </div>
    </div>

    <!-- Coding Sandbox Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'sandbox'"
      class="app-studio-blueprint-canvas absolute inset-0"
      aria-hidden="true"
    >
      <div
        class="pointer-events-none absolute inset-0"
        :style="{ background: `radial-gradient(circle at 22% 85%, ${tintStyle.background}, transparent 60%)` }"
      />

      <div class="absolute inset-x-4 top-3.5 bottom-7 flex flex-col justify-between rounded-md border border-border-default bg-surface-raised p-2.5">
        <div class="flex items-center gap-2 font-mono text-[11px] leading-none">
          <span :style="{ color: tintStyle.color }">&gt;_</span>
          <div class="h-2 w-24 rounded-xs bg-text-primary/15" />
        </div>
        <div class="grid gap-1.5">
          <div class="h-1.5 w-4/5 rounded-xs bg-text-muted/20" />
          <div class="h-1.5 w-3/5 rounded-xs bg-text-muted/15" />
        </div>
      </div>

      <div
        class="absolute bottom-2.5 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm"
        :style="{ color: tintStyle.color }"
      >
        <Terminal class="h-4 w-4" :stroke-width="1.75" />
      </div>
    </div>

    <!-- Unconfigured (no template selected yet) -->
    <div
      v-else-if="descriptor.archetype === 'unconfigured'"
      class="app-studio-blueprint-canvas absolute inset-0 flex items-center justify-center"
      aria-hidden="true"
    >
      <div class="rounded-md border border-dashed border-border-default bg-surface-raised px-3 py-1.5">
        <span class="font-mono text-[11px] leading-none text-text-muted">No runtime</span>
      </div>
    </div>

    <!-- Cleaned-up Web App Viewport Placeholder -->
    <div
      v-else
      class="absolute inset-0 bg-surface"
      :class="{ 'animate-pulse': refreshing }"
      aria-hidden="true"
    >
      <div class="flex h-6 items-center gap-1.5 border-b border-border-subtle bg-surface-raised/80 px-3">
        <span class="h-1.5 w-1.5 rounded-full bg-danger/70" />
        <span class="h-1.5 w-1.5 rounded-full bg-warning/70" />
        <span class="h-1.5 w-1.5 rounded-full bg-success/70" />
      </div>
      <div class="grid gap-2 px-4 pt-3">
        <div class="h-3 w-2/3 rounded bg-text-muted/15" />
        <div class="grid grid-cols-3 gap-2">
          <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
          <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
          <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
        </div>
        <div class="grid gap-1.5">
          <div class="h-2 rounded bg-text-muted/15" />
          <div class="h-2 w-4/5 rounded bg-text-muted/10" />
          <div class="h-2 w-3/5 rounded bg-text-muted/10" />
        </div>
      </div>
      <div class="absolute bottom-3 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm">
        <AppWindow class="h-4 w-4 text-accent" :stroke-width="1.75" />
      </div>
    </div>
  </div>
</template>
