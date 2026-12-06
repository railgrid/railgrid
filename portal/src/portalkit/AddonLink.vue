<!--
  A link to another page of the workspace from an add-on's page: another
  add-on's page (addon + path) or a console page (console). It is a real
  <a href>; a plain click goes through the console's router without a reload,
  unless the link opens elsewhere (target="_blank"). Classes, target, rel and
  listeners pass through to the <a>. See portal/src/addons/addonLinks.ts.
-->
<script setup lang="ts">
import { computed } from 'vue'
import type { AddonContext, AddonTarget, ConsolePage } from '../addons/addonContext'
import { addonTargetHref, followAddonTarget } from '../addons/addonLinks'

const props = defineProps<{
  ctx: Pick<AddonContext, 'basePath'> & Partial<Pick<AddonContext, 'hrefFor' | 'navigateTo'>> | null | undefined
  addon?: string
  path?: string
  console?: ConsolePage
  replace?: boolean
}>()

const target = computed<AddonTarget | null>(() => {
  if (props.console) return { console: props.console }
  if (props.addon) return props.path ? { addon: props.addon, path: props.path } : { addon: props.addon }
  return null
})
const href = computed(() => (target.value ? addonTargetHref(props.ctx, target.value) : undefined))

function click(event: MouseEvent) {
  if (target.value && href.value) followAddonTarget(props.ctx, target.value, event, { replace: props.replace })
}
</script>

<template>
  <a :href="href" @click="click"><slot /></a>
</template>
