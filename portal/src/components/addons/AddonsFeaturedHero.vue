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
import { computed, ref, watch } from 'vue'
import { ArrowRight, Loader2, Plus } from 'lucide-vue-next'
import AddonLogo from '@/components/AddonLogo.vue'
import { addonTint, selectFeaturedAddons } from '@/lib/addonsCatalog'
import type { AddonRow } from '@/lib/extensionsApi'
import StatusBadge from '@/portalkit/StatusBadge.vue'

const props = defineProps<{
  addons: readonly AddonRow[]
  canBind: boolean
  busy: string
  bindBlockedReason: (addon: AddonRow) => string | undefined
  openPath: (addon: AddonRow) => string
}>()

const emit = defineEmits<{
  bind: [addon: AddonRow]
  details: [addon: AddonRow]
}>()

const featured = computed(() => selectFeaturedAddons(props.addons, 6))
const selectedName = ref('')

watch(
  featured,
  (list) => {
    if (!list.length) {
      selectedName.value = ''
      return
    }
    if (!list.some((item) => item.name === selectedName.value)) {
      selectedName.value = list[0]!.name
    }
  },
  { immediate: true },
)

const active = computed<AddonRow | null>(() => {
  if (!featured.value.length) return null
  return featured.value.find((item) => item.name === selectedName.value) ?? featured.value[0]!
})

const tilePlacements = [
  { top: '16%', left: '10%', tilt: '-7deg' },
  { top: '12%', left: '40%', tilt: '5deg' },
  { top: '18%', left: '69%', tilt: '-4deg' },
  { top: '54%', left: '20%', tilt: '-6deg' },
  { top: '55%', left: '50%', tilt: '6deg' },
  { top: '52%', left: '77%', tilt: '4deg' },
] as const

function tileStyle(index: number) {
  const pos = tilePlacements[index % tilePlacements.length]!
  return {
    top: pos.top,
    left: pos.left,
    '--tile-tilt': pos.tilt,
  }
}
</script>

<template>
  <section
    v-if="active"
    aria-label="Featured add-ons"
    class="mb-8 grid grid-cols-1 overflow-hidden rounded-2xl border border-border-subtle bg-surface-raised md:grid-cols-[1.15fr_1fr]"
  >
    <!-- Atmospheric Violet Circuit constellation stage -->
    <div
      class="addons-hero-stage relative min-h-[210px] overflow-hidden border-b border-border-subtle sm:min-h-[236px] md:border-b-0 md:border-r"
    >
      <div class="contour-grid pointer-events-none absolute inset-0" aria-hidden="true" />
      <div class="relative h-full min-h-[210px] w-full sm:min-h-[236px]">
        <button
          v-for="(item, index) in featured"
          :key="item.name"
          type="button"
          class="addons-hero-tile absolute flex h-14 w-14 items-center justify-center rounded-lg border transition-all focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent sm:h-16 sm:w-16"
          :class="item.name === active.name
            ? 'border-accent shadow-[0_0_0_1px_var(--color-accent),0_0_22px_var(--color-accent-glow)]'
            : 'border-border-default hover:border-accent/60'"
          :style="tileStyle(index)"
          :aria-label="`Preview featured add-on ${item.displayName}`"
          :aria-pressed="item.name === active.name"
          :title="item.displayName"
          @click="selectedName = item.name"
        >
          <AddonLogo :logo="item.logo" size="hero" frameless :tint="addonTint(item)" :active="true" />
        </button>
      </div>
    </div>

    <!-- Showcase summary -->
    <div class="flex flex-col justify-center p-6 sm:p-7">
      <div class="mb-1.5 flex items-center justify-between gap-2">
        <span class="text-xs font-medium text-text-muted">Featured</span>
        <StatusBadge v-if="active.bound" status="Enabled" tone="success" />
      </div>

      <h2 class="text-lg font-semibold tracking-tight text-text-primary">
        {{ active.displayName }}
      </h2>

      <p class="mt-2 line-clamp-3 text-sm leading-relaxed text-text-secondary">
        {{ active.description || `Explore ${active.displayName} capabilities for this workspace.` }}
      </p>

      <p
        v-if="!active.bound && bindBlockedReason(active)"
        class="mt-2 text-xs text-warning"
      >
        {{ bindBlockedReason(active) }}
      </p>

      <div class="mt-5 flex flex-wrap items-center gap-2.5">
        <router-link
          v-if="active.bound && active.hasUI"
          :to="openPath(active)"
          class="k-btn k-btn--primary inline-flex items-center gap-1.5"
        >
          <span>Open {{ active.displayName }}</span>
          <ArrowRight class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
        </router-link>

        <button
          v-else-if="canBind && !active.bound"
          type="button"
          class="k-btn k-btn--primary inline-flex items-center gap-1.5"
          :disabled="!!busy || !!bindBlockedReason(active)"
          :title="bindBlockedReason(active)"
          :aria-busy="busy === active.name || undefined"
          @click="emit('bind', active)"
        >
          <Loader2 v-if="busy === active.name" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
          <Plus v-else class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
          <span>{{ busy === active.name ? 'Enabling…' : 'Enable' }}</span>
        </button>

        <button
          type="button"
          class="k-btn border border-border-default bg-surface-overlay text-text-primary hover:border-accent hover:bg-surface-hover"
          @click="emit('details', active)"
        >
          Details
        </button>
      </div>
    </div>
  </section>
</template>

<style scoped>
.addons-hero-stage {
  background: radial-gradient(
    circle at 38% 35%,
    color-mix(in srgb, var(--color-accent) 28%, transparent) 0%,
    var(--addon-hero-glow-indigo) 44%,
    var(--color-surface-raised) 100%
  );
}

.addons-hero-tile {
  background: var(--addon-hero-tile-bg);
  transform: rotate(var(--tile-tilt, 0deg));
}

.addons-hero-tile:hover {
  transform: rotate(var(--tile-tilt, 0deg)) translateY(-2px) scale(1.04);
}
</style>
