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

<!--
  The add-on docks: for every add-on the workspace has bound whose Addon says
  spec.ui.dock, its element mounted once over every page (AddonDock.vue,
  addons/dockContext.ts), outside the routed page so it survives navigation.

  The layer is fixed, full viewport and lets every pointer event through to
  the page: each dock's element takes them only on what it draws. It sits
  above the page and the terminal dock, just below the Agents panel (whose
  room it is told to keep clear of anyway), and below menus, modals and
  toasts.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { gettingStartedFocused } from '@/composables/gettingStartedFocus'
import { useDockInsets } from '@/composables/useDockInsets'
import { useAddonDocksStore } from '@/stores/addonDocks'
import { useAuthStore } from '@/stores/auth'
import AddonDock from './AddonDock.vue'

const docks = useAddonDocksStore()
const auth = useAuthStore()

// insets are what a dock keeps clear at each edge: the navigation docked
// there (a rail at a side, a bar at the top or bottom), the Agents panel (all
// of the viewport when it is full screen) and the terminal dock, plus the
// Agents launcher's corner at the bottom right (bottomRight). The page layout
// reads the same (AppLayout.vue).
const { insets } = useDockInsets()

// identity keys every dock: a new workspace, cluster or person is a new
// element with a new context, never the old one told again.
const identity = computed(() => `${docks.scope}|${docks.cluster}|${auth.user?.userId || auth.user?.email || ''}`)
</script>

<template>
  <div v-if="docks.docks.length" v-show="!gettingStartedFocused" class="addon-docks">
    <AddonDock v-for="dock in docks.docks" :key="`${identity}|${dock.name}`" :addon="dock.name" :insets="insets" />
  </div>
</template>

<style scoped>
.addon-docks {
  position: fixed;
  inset: 0;
  z-index: calc(var(--k-layer-menu, 1000) - 10);
  pointer-events: none;
}
</style>
