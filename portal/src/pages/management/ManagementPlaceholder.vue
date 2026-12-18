<script setup lang="ts">
// The page of a management section that is not built yet. Everything it shows
// comes from the route's meta; it reads nothing from the hub.
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { managementIcons } from './managementIcons'
import type { ManagementSection } from './managementSections'

const route = useRoute()
const section = computed(() => route.meta.managementSection as ManagementSection | undefined)
</script>

<template>
  <section v-if="section" :aria-labelledby="`management-${section.path}-title`">
    <header class="k-resource-page__header mb-4">
      <div class="k-resource-page__heading">
        <h1 :id="`management-${section.path}-title`" class="k-resource-page__title" tabindex="-1">{{ section.title }}</h1>
        <div class="k-resource-page__meta">
          <span class="k-badge k-badge--muted k-badge--label">Not available yet</span>
        </div>
        <p v-if="section.description" class="k-resource-page__subtitle">{{ section.description }}</p>
      </div>
    </header>
    <div class="k-card px-4 py-10 text-center">
      <component :is="managementIcons[section.icon]" class="mx-auto h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
      <h2 class="mt-3 text-[13px] font-semibold text-text-primary">{{ section.title }} is not available yet</h2>
      <p class="mx-auto mt-1 max-w-sm text-[12px] text-text-secondary">{{ section.description }}</p>
    </div>
  </section>
</template>
