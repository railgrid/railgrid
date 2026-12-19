<script setup lang="ts">
import { computed } from 'vue'
import { PanelRightOpen } from 'lucide-vue-next'
import type { AddonContext } from '@portal/addons/addonContext'
import { dockButtons, openDockForPage } from '../dockButtons'

// One button per dock the workspace has mounted, opening it beside the
// thread on view. ctx is replaced whenever the set of docks changes, so
// reading it in a computed follows them.
const props = defineProps<{
  ctx: AddonContext
}>()

const buttons = computed(() => dockButtons(props.ctx))
</script>

<template>
  <button
    v-for="button in buttons"
    :key="button.addon"
    type="button"
    class="k-btn k-btn--ghost k-btn--sm agents-dock-btn"
    :aria-label="button.label"
    :title="button.label"
    :data-dock-button="button.addon"
    @click="openDockForPage(ctx, button.addon)"
  >
    <PanelRightOpen :size="13" :stroke-width="1.75" aria-hidden="true" />
    <span>{{ button.displayName }}</span>
  </button>
</template>
