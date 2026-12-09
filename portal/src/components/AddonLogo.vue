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
  An add-on's mark inside a square frame. SVG data-URI logos render as a mask
  in currentColor so they stay legible across themes at the proper optical icon
  size; raster images render inside a padded inset.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { Blocks } from 'lucide-vue-next'

const props = withDefaults(defineProps<{
  logo?: string
  size?: 'sm' | 'lg'
  active?: boolean
}>(), {
  logo: '',
  size: 'sm',
  active: true,
})

// Only base64 reaches the style: nothing in it can end the url().
const mask = computed(() => {
  const match = /^data:image\/svg\+xml;base64,[A-Za-z0-9+/=]+$/.exec(props.logo ?? '')
  return match ? `url("${match[0]}")` : ''
})
</script>

<template>
  <span
    class="flex shrink-0 items-center justify-center overflow-hidden rounded-md border border-border-subtle bg-surface"
    :class="size === 'lg' ? 'h-14 w-14' : 'h-8 w-8'"
  >
    <span
      v-if="mask"
      class="addon-logo__mask"
      :class="[size === 'lg' ? 'h-6 w-6' : 'h-4 w-4', active ? 'text-accent' : 'text-text-secondary']"
      :style="{ '--addon-logo': mask }"
      aria-hidden="true"
    />
    <img
      v-else-if="logo"
      :src="logo"
      alt=""
      class="h-full w-full object-contain"
      :class="size === 'lg' ? 'p-2' : 'p-1.5'"
    />
    <Blocks
      v-else
      :class="size === 'lg' ? 'h-6 w-6' : 'h-4 w-4'"
      class="text-text-muted"
      :stroke-width="1.5"
      aria-hidden="true"
    />
  </span>
</template>

<style scoped>
.addon-logo__mask {
  display: block;
  flex: none;
  background-color: currentColor;
  -webkit-mask: var(--addon-logo) center / contain no-repeat;
  mask: var(--addon-logo) center / contain no-repeat;
}
</style>
