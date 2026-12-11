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
import type { AddonTint } from '@/lib/addonsCatalog'

type AddonLogoSize = 'xs' | 'sm' | 'md' | 'row' | 'lg' | 'hero'

const SIZE_CLASSES: Record<AddonLogoSize, { frame: string; icon: string; imgPad: string }> = {
  xs: { frame: 'h-4 w-4', icon: 'h-4 w-4', imgPad: 'p-0' },
  sm: { frame: 'h-8 w-8', icon: 'h-4 w-4', imgPad: 'p-1.5' },
  md: { frame: 'h-10 w-10', icon: 'h-5 w-5', imgPad: 'p-2' },
  row: { frame: 'h-11 w-11', icon: 'h-5 w-5', imgPad: 'p-2' },
  lg: { frame: 'h-14 w-14', icon: 'h-6 w-6', imgPad: 'p-2' },
  hero: { frame: 'h-7 w-7 sm:h-8 sm:w-8', icon: 'h-7 w-7 sm:h-8 sm:w-8', imgPad: 'p-0' },
}

const TINT_VARS: Record<AddonTint, { fg: string; bg: string }> = {
  violet: { fg: 'var(--addon-tint-violet)', bg: 'var(--addon-tint-violet-bg)' },
  indigo: { fg: 'var(--addon-tint-indigo)', bg: 'var(--addon-tint-indigo-bg)' },
  sky: { fg: 'var(--addon-tint-sky)', bg: 'var(--addon-tint-sky-bg)' },
  emerald: { fg: 'var(--addon-tint-emerald)', bg: 'var(--addon-tint-emerald-bg)' },
  amber: { fg: 'var(--addon-tint-amber)', bg: 'var(--addon-tint-amber-bg)' },
  rose: { fg: 'var(--addon-tint-rose)', bg: 'var(--addon-tint-rose-bg)' },
}

const props = withDefaults(defineProps<{
  logo?: string
  size?: AddonLogoSize
  active?: boolean
  frameless?: boolean
  tint?: AddonTint
}>(), {
  logo: '',
  size: 'sm',
  active: true,
  frameless: false,
  tint: undefined,
})

// Only base64 reaches the style: nothing in it can end the url().
const mask = computed(() => {
  const match = /^data:image\/svg\+xml;base64,[A-Za-z0-9+/=]+$/.exec(props.logo ?? '')
  return match ? `url("${match[0]}")` : ''
})

const sizeClasses = computed(() => SIZE_CLASSES[props.size] ?? SIZE_CLASSES.sm)
const tintVars = computed(() => (props.tint ? TINT_VARS[props.tint] : undefined))
</script>

<template>
  <span
    class="flex shrink-0 items-center justify-center"
    :class="[
      sizeClasses.frame,
      frameless ? '' : 'overflow-hidden rounded-lg border border-border-subtle',
      !frameless && !tintVars ? 'bg-surface' : '',
    ]"
    :style="!frameless && tintVars ? { backgroundColor: tintVars.bg } : undefined"
  >
    <span
      v-if="mask"
      class="addon-logo__mask"
      :class="[sizeClasses.icon, !tintVars ? (active ? 'text-accent' : 'text-text-secondary') : '']"
      :style="{
        '--addon-logo': mask,
        ...(tintVars ? { color: tintVars.fg } : {}),
      }"
      aria-hidden="true"
    />
    <img
      v-else-if="logo"
      :src="logo"
      alt=""
      class="h-full w-full object-contain"
      :class="sizeClasses.imgPad"
    />
    <Blocks
      v-else
      :class="[sizeClasses.icon, !tintVars ? 'text-text-muted' : '']"
      :style="tintVars ? { color: tintVars.fg } : undefined"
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
