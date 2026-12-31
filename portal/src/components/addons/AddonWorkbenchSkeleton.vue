<!--
  Neutral 48px workbench skeleton shown by AddonPage.vue before a non-chat
  full-bleed add-on bundle mounts, matching WorkbenchHeader height and surface
  tokens without flashing standard padded page chrome.
-->
<script setup lang="ts">
withDefaults(defineProps<{
  label?: string
}>(), {
  label: 'Loading…',
})
</script>

<template>
  <div class="flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-surface" role="status" aria-busy="true">
    <span class="sr-only">{{ label }}</span>
    <div class="flex h-12 shrink-0 items-center justify-between gap-3 border-b border-border-subtle bg-surface-raised px-3">
      <div class="flex items-center gap-2.5">
        <div class="shimmer h-6 w-6 rounded bg-surface-overlay" aria-hidden="true" />
        <div class="shimmer h-3.5 w-32 rounded bg-surface-overlay" aria-hidden="true" />
      </div>
      <div class="flex items-center gap-2">
        <div class="shimmer h-7 w-7 rounded bg-surface-overlay" aria-hidden="true" />
        <div class="shimmer h-7 w-20 rounded bg-surface-overlay" aria-hidden="true" />
      </div>
    </div>
    <div class="flex-1 p-4">
      <div class="shimmer h-full w-full rounded-lg bg-surface-overlay/50" aria-hidden="true" />
    </div>
  </div>
</template>
