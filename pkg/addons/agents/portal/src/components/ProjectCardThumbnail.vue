<script setup lang="ts">
import { computed } from 'vue'
import { AppWindow, Blocks, Clock, Cpu, Database, Layers, Server, Terminal } from 'lucide-vue-next'
import type { DevelopmentTemplate, ProjectSummary } from '../projectsApi'
import { classifyProjectThumbnail, tintTokenStyles } from '../projectThumbnailArchetype'

const props = defineProps<{
  project: ProjectSummary
  template?: DevelopmentTemplate | null
  isAddon?: boolean
  thumbnailUrl?: string
  refreshing?: boolean
}>()

const emit = defineEmits<{ imageError: [] }>()

const descriptor = computed(() =>
  classifyProjectThumbnail(props.project, props.template, { isAddon: props.isAddon }),
)
const tintStyle = computed(() => tintTokenStyles(descriptor.value.tint))
const isAddonArchetype = computed(() => descriptor.value.archetype.startsWith('addon-'))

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
  <div class="agents-project-thumb-card__preview">
    <img
      v-if="thumbnailUrl && descriptor.supportsScreenshot"
      :src="thumbnailUrl"
      :alt="`${project.displayName} app preview`"
      class="agents-project-thumb-card__img"
      @error="emit('imageError')"
    />

    <!-- Add-on Blueprints (ConsolePages + AddonServer) -->
    <div
      v-else-if="isAddonArchetype"
      class="agents-project-blueprint"
      aria-hidden="true"
    >
      <div
        class="agents-project-blueprint__wash"
        :style="{ background: `radial-gradient(circle at 22% 85%, ${tintStyle.background}, transparent 60%)` }"
      />

      <div class="agents-project-blueprint-console">
        <div class="agents-project-blueprint-console__rail">
          <span class="is-brand" />
          <span class="is-slot" />
          <span
            v-if="descriptor.archetype === 'addon-console'"
            class="is-active"
            :style="{ backgroundColor: tintStyle.background, borderColor: tintStyle.color }"
          >
            <span class="is-dot" :style="{ backgroundColor: tintStyle.color }" />
          </span>
          <span v-else class="is-slot" />
          <span
            v-if="descriptor.archetype !== 'addon-console'"
            class="is-active"
            :style="{ backgroundColor: tintStyle.background, borderColor: tintStyle.color }"
          >
            <span class="is-dot" :style="{ backgroundColor: tintStyle.color }" />
          </span>
          <span v-else class="is-slot is-short" />
        </div>

        <div v-if="descriptor.archetype === 'addon-console'" class="agents-project-blueprint-console__pane">
          <div class="agents-project-blueprint-console__bar">
            <span class="is-title" />
            <span class="is-pill" :style="{ backgroundColor: tintStyle.background }" />
          </div>
          <div class="agents-project-blueprint-console__tiles">
            <div class="agents-project-blueprint-tile">
              <span class="agents-project-blueprint-tile__label" :style="{ color: tintStyle.color }">Objects</span>
              <span class="agents-project-blueprint-tile__line" />
            </div>
            <div class="agents-project-blueprint-tile">
              <span class="agents-project-blueprint-tile__label is-muted">MCP</span>
              <span class="agents-project-blueprint-tile__line is-short" />
            </div>
          </div>
        </div>

        <div v-else-if="descriptor.archetype === 'addon-database'" class="agents-project-blueprint-console__pane">
          <div class="agents-project-blueprint-header-box">
            <span class="agents-project-blueprint-tile__label" :style="{ color: tintStyle.color }">Objects</span>
            <span class="agents-project-blueprint-header-box__sub">Verbs</span>
          </div>
          <div class="agents-project-blueprint-connector is-single" />
          <div class="agents-project-blueprint-console__tiles">
            <div class="agents-project-blueprint-tile is-centered">
              <span class="agents-project-blueprint-tile__label is-muted">Postgres</span>
            </div>
            <div class="agents-project-blueprint-tile is-centered">
              <span class="agents-project-blueprint-tile__label is-muted">MCP</span>
            </div>
          </div>
        </div>

        <div v-else class="agents-project-blueprint-console__pane">
          <div class="agents-project-blueprint-header-box">
            <span class="agents-project-blueprint-tile__label" :style="{ color: tintStyle.color }">Kinds</span>
            <span class="agents-project-blueprint-header-box__sub">API</span>
          </div>
          <div class="agents-project-blueprint-connector is-dual">
            <span />
            <span />
          </div>
          <div class="agents-project-blueprint-console__tiles">
            <div class="agents-project-blueprint-tile is-centered">
              <span class="agents-project-blueprint-tile__label is-muted">{{ descriptor.hasReconciler ? 'Reconciler' : 'Endpoints' }}</span>
            </div>
            <div class="agents-project-blueprint-tile is-centered">
              <span class="agents-project-blueprint-tile__label is-muted">{{ descriptor.hasDatabase ? 'Postgres' : (descriptor.hasReconciler && descriptor.hasEndpoints ? 'Endpoints' : 'MCP') }}</span>
            </div>
          </div>
        </div>
      </div>

      <span class="agents-project-blueprint__emblem" :style="{ color: tintStyle.color }">
        <Blocks :size="15" :stroke-width="1.75" />
      </span>
    </div>

    <!-- Worker Pipeline Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'worker'"
      class="agents-project-blueprint"
      aria-hidden="true"
    >
      <div
        class="agents-project-blueprint__wash"
        :style="{ background: `radial-gradient(circle at 50% 48%, ${tintStyle.background}, transparent 65%)` }"
      />

      <div class="agents-project-blueprint-worker">
        <div class="agents-project-blueprint-tracks">
          <div class="agents-project-blueprint-track">
            <span class="is-line is-dashed" />
            <span class="is-dot" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div class="agents-project-blueprint-track">
            <span class="is-line is-tinted" :style="{ backgroundColor: tintStyle.color }" />
            <span class="is-dot is-mid" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div class="agents-project-blueprint-track">
            <span class="is-line is-dashed" />
            <span class="is-dot is-idle" />
          </div>
        </div>

        <div class="agents-project-blueprint-worker__node" :style="{ borderColor: tintStyle.color }">
          <Cpu :size="15" :stroke-width="1.75" :style="{ color: tintStyle.color }" />
          <span>Worker</span>
        </div>

        <div v-if="descriptor.storageChips.length" class="agents-project-blueprint-worker__targets">
          <svg width="20" height="48" viewBox="0 0 20 48" fill="none" class="agents-project-blueprint-worker__branch">
            <path
              v-if="descriptor.storageChips.length > 1"
              d="M0 24 H9 V10 H20 M9 24 V38 H20"
              stroke="currentColor"
              stroke-width="1.2"
            />
            <path v-else d="M0 24 H20" stroke="currentColor" stroke-width="1.2" />
          </svg>
          <div class="agents-project-blueprint-worker__chips">
            <span v-for="chip in descriptor.storageChips" :key="chip" class="agents-project-blueprint-chip">
              {{ chip }}
            </span>
          </div>
        </div>
        <div v-else class="agents-project-blueprint-tracks">
          <div class="agents-project-blueprint-track">
            <span class="is-dot is-idle" />
            <span class="is-line is-dashed" />
          </div>
          <div class="agents-project-blueprint-track">
            <span class="is-dot is-mid" :style="{ backgroundColor: tintStyle.color }" />
            <span class="is-line is-tinted" :style="{ backgroundColor: tintStyle.color }" />
          </div>
          <div class="agents-project-blueprint-track">
            <span class="is-dot" :style="{ backgroundColor: tintStyle.color }" />
            <span class="is-line is-dashed" />
          </div>
        </div>
      </div>

      <span class="agents-project-blueprint__emblem" :style="{ color: tintStyle.color }">
        <Cpu :size="15" :stroke-width="1.75" />
      </span>
    </div>

    <!-- Scheduled Job Timeline Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'cron'"
      class="agents-project-blueprint"
      aria-hidden="true"
    >
      <div
        class="agents-project-blueprint__wash"
        :style="{ background: `radial-gradient(circle at 65% 45%, ${tintStyle.background}, transparent 62%)` }"
      />

      <div class="agents-project-blueprint-cron">
        <div class="agents-project-blueprint-cron__head">
          <span class="agents-project-blueprint-chip is-strong">SCHEDULED</span>
          <span class="agents-project-blueprint-cron__target" :style="{ color: tintStyle.color }">
            {{ descriptor.storageChips[0] ?? 'CronJob' }}
          </span>
        </div>
        <div class="agents-project-blueprint-cron__timeline">
          <span class="is-rule" />
          <span class="is-tick is-done" />
          <span class="is-tick is-done" />
          <span class="is-tick is-done" />
          <span
            class="is-tick is-next"
            :style="{ backgroundColor: tintStyle.color, boxShadow: `0 0 0 4px ${tintStyle.background}` }"
          />
          <span class="is-tick is-pending" />
        </div>
      </div>

      <span class="agents-project-blueprint__emblem" :style="{ color: tintStyle.color }">
        <Clock :size="15" :stroke-width="1.75" />
      </span>
    </div>

    <!-- Headless API Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'api'"
      class="agents-project-blueprint"
      aria-hidden="true"
    >
      <div
        class="agents-project-blueprint__wash"
        :style="{ background: `radial-gradient(circle at 22% 85%, ${tintStyle.background}, transparent 60%)` }"
      />

      <div class="agents-project-blueprint-api">
        <div v-for="row in apiRows" :key="row.tag" class="agents-project-blueprint-api__row">
          <span class="agents-project-blueprint-api__method" :style="tintTokenStyles(row.tint)">{{ row.tag }}</span>
          <span class="agents-project-blueprint-api__label">{{ row.label }}</span>
        </div>
      </div>

      <span class="agents-project-blueprint__emblem" :style="{ color: tintStyle.color }">
        <Server :size="15" :stroke-width="1.75" />
      </span>
    </div>

    <!-- Packaged Service Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'service'"
      class="agents-project-blueprint"
      aria-hidden="true"
    >
      <div
        class="agents-project-blueprint__wash"
        :style="{ background: `radial-gradient(circle at 50% 45%, ${tintStyle.background}, transparent 62%)` }"
      />

      <div class="agents-project-blueprint-center">
        <div class="agents-project-blueprint-service">
          <component :is="serviceIcon" :size="15" :stroke-width="1.75" :style="{ color: tintStyle.color }" />
          <div class="agents-project-blueprint-service__text">
            <span class="is-name">Service</span>
            <span v-if="descriptor.storageChips.length" class="is-meta">{{ descriptor.storageChips.join(' · ') }}</span>
          </div>
        </div>
      </div>

      <span class="agents-project-blueprint__emblem" :style="{ color: tintStyle.color }">
        <component :is="serviceIcon" :size="15" :stroke-width="1.75" />
      </span>
    </div>

    <!-- Coding Sandbox Blueprint -->
    <div
      v-else-if="descriptor.archetype === 'sandbox'"
      class="agents-project-blueprint"
      aria-hidden="true"
    >
      <div
        class="agents-project-blueprint__wash"
        :style="{ background: `radial-gradient(circle at 22% 85%, ${tintStyle.background}, transparent 60%)` }"
      />

      <div class="agents-project-blueprint-sandbox">
        <div class="agents-project-blueprint-sandbox__prompt">
          <span :style="{ color: tintStyle.color }">&gt;_</span>
          <span class="is-cmd" />
        </div>
        <div class="agents-project-blueprint-sandbox__lines">
          <span class="is-l1" />
          <span class="is-l2" />
        </div>
      </div>

      <span class="agents-project-blueprint__emblem" :style="{ color: tintStyle.color }">
        <Terminal :size="15" :stroke-width="1.75" />
      </span>
    </div>

    <!-- Unconfigured (no template selected yet) -->
    <div
      v-else-if="descriptor.archetype === 'unconfigured'"
      class="agents-project-blueprint agents-project-blueprint--centered"
      aria-hidden="true"
    >
      <div class="agents-project-blueprint-unconfigured">No runtime</div>
    </div>

    <!-- Cleaned-up Web App Viewport Placeholder -->
    <div
      v-else
      class="agents-project-thumb-card__wireframe"
      :class="{ 'is-refreshing': refreshing }"
      aria-hidden="true"
    >
      <div class="agents-project-thumb-card__wireframe-topbar">
        <span class="is-danger" />
        <span class="is-warning" />
        <span class="is-success" />
      </div>
      <div class="agents-project-thumb-card__wireframe-body">
        <span class="is-heading" />
        <div class="is-tiles">
          <span />
          <span />
          <span />
        </div>
        <div class="is-lines">
          <span class="is-line-1" />
          <span class="is-line-2" />
          <span class="is-line-3" />
        </div>
      </div>
      <span class="agents-project-thumb-card__wireframe-badge">
        <AppWindow :size="15" :stroke-width="1.75" />
      </span>
    </div>
  </div>
</template>
