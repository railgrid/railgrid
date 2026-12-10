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
  A navigation entry's icon. An add-on's is its own logo: an SVG is drawn as
  a mask in the entry's text colour, so it takes the hover and active colours
  like every other icon; any other image is shown as it is. An entry without
  a logo shows its icon component.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { Blocks, Bot, Layers, MessageSquare, Sparkles } from 'lucide-vue-next'
import type { NavItem } from '@/lib/shellNavigation'

const props = defineProps<{ item: NavItem }>()

const logo = computed(() => props.item.logo ?? '')
// Only base64 reaches the style: nothing in it can end the url().
const mask = computed(() => {
  const match = /^data:image\/svg\+xml;base64,[A-Za-z0-9+/=]+$/.exec(logo.value)
  return match ? `url("${match[0]}")` : ''
})
</script>

<template>
  <span v-if="mask" class="nav-icon nav-icon--mask" :style="{ '--nav-icon': mask }" aria-hidden="true" />
  <img v-else-if="logo" :src="logo" alt="" class="nav-icon rounded-sm object-contain" aria-hidden="true" />
  <Sparkles v-else-if="item.iconName === 'studio'" class="nav-icon" :stroke-width="1.75" aria-hidden="true" />
  <MessageSquare v-else-if="item.iconName === 'threads'" class="nav-icon" :stroke-width="1.75" aria-hidden="true" />
  <Layers v-else-if="item.iconName === 'projects'" class="nav-icon" :stroke-width="1.75" aria-hidden="true" />
  <Bot v-else-if="item.iconName === 'agents'" class="nav-icon" :stroke-width="1.75" aria-hidden="true" />
  <component :is="item.icon ?? Blocks" v-else class="nav-icon" :stroke-width="1.75" aria-hidden="true" />
</template>

<style scoped>
.nav-icon {
  display: block;
  flex: none;
}
.nav-icon--mask {
  background-color: currentColor;
  -webkit-mask: var(--nav-icon) center / contain no-repeat;
  mask: var(--nav-icon) center / contain no-repeat;
}
</style>
