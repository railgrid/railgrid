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
import { computed } from 'vue'
import { Hexagon, Monitor, Moon, Sun } from 'lucide-vue-next'
import { useThemeStore } from '@/stores/theme'

const props = withDefaults(defineProps<{
  showBrand?: boolean
  overlay?: boolean
  showThemeToggle?: boolean
}>(), {
  showBrand: true,
  overlay: false,
  showThemeToggle: false,
})

const theme = computed(() => (props.showThemeToggle ? useThemeStore() : null))
const themeIcon = computed(() => {
  if (theme.value?.mode === 'light') return Sun
  if (theme.value?.mode === 'dark') return Moon
  return Monitor
})
</script>

<template>
  <main
    class="auth-shell grid min-h-dvh place-items-center bg-surface px-5 py-8 text-text-primary"
    :class="overlay ? 'fixed inset-0 z-(--k-layer-modal)' : 'relative'"
  >
    <div v-if="$slots.chrome || props.showThemeToggle" class="fixed right-4 top-4 z-10">
      <slot name="chrome">
        <button
          v-if="theme"
          type="button"
          class="inline-flex size-9 items-center justify-center rounded-md border border-border-default bg-surface-raised text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          :aria-label="`Toggle theme (current: ${theme.mode})`"
          :title="`Toggle theme (current: ${theme.mode})`"
          @click="theme.toggle()"
        >
          <component :is="themeIcon" class="size-4" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </slot>
    </div>

    <div class="w-full max-w-[380px] text-center">
      <div v-if="showBrand" class="mb-7 text-center">
        <div class="inline-flex items-center gap-2.5 text-text-primary" aria-label="Railgrid">
          <Hexagon class="size-7 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
          <span class="type-display text-[22px]/none font-bold tracking-[0.08em]">RAILGRID</span>
        </div>
        <div class="mx-auto mt-4 h-2 w-16 border-y border-border-default" aria-hidden="true" />
      </div>

      <slot />
    </div>
  </main>
</template>

<style scoped>
.auth-shell :deep(.k-btn--primary) {
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.16);
}
.auth-shell :deep(.k-btn--primary:hover:not(:disabled):not([aria-disabled="true"])) {
  box-shadow: 0 2px 4px rgba(0, 0, 0, 0.2);
}
.auth-shell :deep(.k-btn--ghost) {
  background: var(--color-surface-raised);
}
.auth-shell :deep(.k-btn--ghost:hover:not(:disabled):not([aria-disabled="true"])) {
  background: var(--color-surface-hover);
}
</style>
