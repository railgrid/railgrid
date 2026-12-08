<script setup lang="ts">
// The production add-on of an add-on project, in the Publishing tab: the
// add-on the promotion asked for and its place in the organization's
// catalog, the promotion's steps and what it waits for, the production
// Instance, and what binding it and approving its pages take. The promotion
// itself is the tab's Deploy, as for every project.
import { computed } from 'vue'
import { Check, CircleAlert, Loader2, X } from 'lucide-vue-next'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import type { AddonTarget } from '@portal/addons/addonContext'

import { addonCatalogState } from './addonProduction'
import type { ProjectAddonPromotion, ProjectProviderBinding, RailgridContext } from './types'

const props = defineProps<{
  ctx: RailgridContext
  addon: ProjectAddonPromotion
  instance?: string
  production?: ProjectProviderBinding | null
}>()

const catalog = computed(() => addonCatalogState(props.addon, props.production))
// The add-on's own page in this workspace, where an admin approves its
// pages; the console shows the catalog when the workspace has not bound it.
const addonTarget = computed<AddonTarget>(() => props.addon.addon ? { addon: props.addon.addon } : { console: 'home' })
const addonHref = computed(() => addonTargetHref(props.ctx, addonTarget.value))

function stepLabel(state: string): string {
  if (state === 'done') return 'Complete'
  if (state === 'failed') return 'Failed'
  if (state === 'waiting') return 'Waiting'
  return 'Not reached'
}
</script>

<template>
  <section class="grid gap-3 border-t border-border-subtle pt-4" aria-labelledby="addon-production-title">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h4 id="addon-production-title" class="text-[13px] font-semibold text-text-primary">Production add-on</h4>
      <StatusBadge :status="catalog.label" :tone="catalog.tone" />
    </div>
    <p class="text-[12px] leading-5 text-text-secondary" role="status">{{ catalog.detail }}</p>

    <dl class="grid gap-2 text-[12px]">
      <div class="addon-production-row grid gap-1"><dt class="text-text-muted">Catalog name</dt><dd class="wrap-anywhere font-medium text-text-primary">{{ addon.displayName }}</dd></div>
      <div class="addon-production-row grid gap-1"><dt class="text-text-muted">Add-on</dt><dd class="wrap-anywhere font-mono">{{ addon.addon || 'Named by the hub when asked for' }}</dd></div>
      <div class="addon-production-row grid gap-1"><dt class="text-text-muted">AddonRequest</dt><dd class="wrap-anywhere font-mono">{{ addon.request || 'Asked for by the first promotion' }}</dd></div>
      <div v-if="addon.author" class="addon-production-row grid gap-1"><dt class="text-text-muted">Asked for by</dt><dd class="wrap-anywhere">{{ addon.author }}</dd></div>
      <div class="addon-production-row grid gap-1">
        <dt class="text-text-muted">Production instance</dt>
        <dd class="wrap-anywhere"><span class="font-mono">{{ instance || 'Not created' }}</span><span v-if="production?.phase" class="text-text-secondary"> · {{ production.phase }}</span></dd>
      </div>
    </dl>

    <ol class="m-0 grid list-none gap-2 p-0" role="list" aria-label="Production add-on steps">
      <li
        v-for="step in addon.steps"
        :key="step.name"
        class="grid grid-cols-[18px_minmax(0,1fr)] items-start gap-2"
        :class="step.state === 'failed' ? 'text-danger' : step.state === 'done' ? 'text-success' : step.state === 'waiting' ? 'text-warning' : 'text-text-muted'"
      >
        <span class="flex h-[18px] w-[18px] items-center justify-center" aria-hidden="true">
          <Check v-if="step.state === 'done'" class="h-3.5 w-3.5" :stroke-width="2" />
          <X v-else-if="step.state === 'failed'" class="h-3.5 w-3.5" :stroke-width="2" />
          <Loader2 v-else-if="step.state === 'waiting'" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" />
          <span v-else class="h-1.5 w-1.5 rounded-full bg-current" />
        </span>
        <span class="min-w-0">
          <span class="block text-[12px] font-medium">{{ step.name }} <span class="font-normal text-text-muted">· {{ stepLabel(step.state) }}</span></span>
          <span v-if="step.message" class="block text-[11px] leading-4 text-text-secondary">{{ step.message }}</span>
        </span>
      </li>
    </ol>

    <p v-if="!addon.mayPromote && addon.refusal" class="flex items-start gap-2 text-[12px] leading-5 text-warning" role="status">
      <CircleAlert class="mt-0.5 h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />{{ addon.refusal }}
    </p>

    <div class="grid gap-2 border-t border-border-subtle pt-3 text-[12px] leading-5 text-text-secondary">
      <p><span class="font-medium text-text-primary">Binding.</span> {{ addon.bindingNote }}</p>
      <p>
        <span class="font-medium text-text-primary">Pages.</span> {{ addon.pagesNote }}
        <a
          v-if="addonHref"
          :href="addonHref"
          class="font-medium text-accent hover:underline"
          @click="followAddonTarget(ctx, addonTarget, $event)"
        >{{ addon.addon ? 'Open the add-on in this workspace' : 'Open Add-ons' }}</a>
      </p>
    </div>
  </section>
</template>

<style scoped>
@container ai-workbench-pane (min-width: 28rem) {
  .addon-production-row { grid-template-columns: 9.375rem minmax(0, 1fr); }
}
</style>
