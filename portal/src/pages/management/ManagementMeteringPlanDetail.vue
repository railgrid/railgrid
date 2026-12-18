<script setup lang="ts">
// One plan, spelled out for the manager reading it: what each limit counts,
// how much the plan allows, what happens at the limit, whether the plan is
// sold, and which organizations are on it.
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { meteringMeters } from '@/components/metering-meters'
import CopyValue from '@/portalkit/CopyValue.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import { planLimitRows, unlistedMeters, type MeteringPlanRow } from '@/lib/meteringApi'

const props = defineProps<{
  plan: MeteringPlanRow
  // The organizations whose entitlement names the plan.
  organizations: Array<{ name: string; displayName: string }>
  // The resources counted into each meter at admission; null when not known.
  resources: ReadonlyMap<string, string[]> | null
}>()

const limits = computed(() => planLimitRows(props.plan.limits, meteringMeters, props.resources))
const unlisted = computed(() => unlistedMeters(props.plan.limits, meteringMeters))

const SHOWN = 12
const shown = computed(() => props.organizations.slice(0, SHOWN))
const more = computed(() => props.organizations.length - shown.value.length)

const enforceLabel: Record<string, string> = { Hard: 'Hard limit', Soft: 'Soft limit', Meter: 'Metered' }
const limitColumns = [
  { key: 'label', label: 'Counted', primary: true },
  { key: 'allowance', label: 'Allowed', align: 'end' as const },
  { key: 'enforce', label: 'At the limit' },
  { key: 'counting', label: 'Read as' },
]
const limitRows = computed(() => limits.value.map((limit) => ({ ...limit })))
</script>

<template>
  <div class="flex min-w-0 flex-col gap-5">
    <dl class="plan-facts">
      <div>
        <dt class="k-eyebrow">Plan name</dt>
        <dd><CopyValue :value="plan.name" :label="`Copy the name of the plan ${plan.displayName}`" /></dd>
      </div>
      <div>
        <dt class="k-eyebrow">Sold</dt>
        <dd v-if="plan.sellable" class="min-w-0">
          <span class="text-text-primary">Organizations can buy it at checkout.</span>
          <span class="mt-1 flex min-w-0 items-center gap-2 text-text-secondary">Price <CopyValue :value="plan.priceID" :label="`Copy the price ID of ${plan.displayName}`" /></span>
        </dd>
        <dd v-else class="text-text-secondary">No. It names no price, so only a manager can put an organization on it.</dd>
      </div>
      <div>
        <dt class="k-eyebrow">Availability</dt>
        <dd class="text-text-secondary">{{ plan.archived ? 'Archived: kept for the organizations on it, not offered to others.' : 'A manager can move any organization to it.' }}</dd>
      </div>
    </dl>

    <div class="min-w-0">
      <h3 class="k-eyebrow mb-2">What the plan allows</h3>
      <ResourceTable
        v-if="limits.length"
        class="plan-limits-table"
        variant="simple"
        :columns="limitColumns"
        :rows="limitRows"
        row-key="meter"
        :interactive="false"
        loaded
        aria-label="What the plan allows"
      >
        <template #label="{ row }">
          <span class="font-medium text-text-primary">{{ row.label }}</span>
          <span v-if="row.description" class="plan-limits__note">{{ row.description }}</span>
          <span v-if="(row.resources as string[]).length" class="plan-limits__note">Counts {{ (row.resources as string[]).join(', ') }}</span>
          <span class="plan-limits__id">{{ row.meter }}</span>
        </template>
        <template #allowance="{ row }"><span class="k-cell-mono tabular-nums">{{ row.allowance }}</span></template>
        <template #enforce="{ row }">
          <span class="k-badge k-badge--muted k-badge--label">{{ enforceLabel[String(row.enforce)] ?? row.enforce }}</span>
          <span class="plan-limits__note">{{ row.effect }}</span>
        </template>
        <template #counting="{ row }"><span class="text-text-secondary">{{ row.counting }}</span></template>
      </ResourceTable>
      <p v-else class="text-[12px] text-text-secondary">The plan sets no limits.</p>
      <p v-if="unlisted.length" class="mt-2 text-[12px] text-text-secondary">
        No limit set for: {{ unlisted.map(meter => meter.label).join(', ') }}.
      </p>
      <p class="mt-2 text-[11px] text-text-muted">An organization's overrides replace these per meter. Its row under Organizations shows the limits in force.</p>
    </div>

    <div class="min-w-0">
      <h3 class="k-eyebrow mb-1">Organizations on the plan ({{ organizations.length }})</h3>
      <p v-if="organizations.length" class="text-[12px] text-text-secondary">
        <template v-for="(org, index) in shown" :key="org.name">
          <RouterLink class="text-accent hover:underline" :to="{ path: '/management/organizations', query: { q: org.name } }">{{ org.displayName }}</RouterLink><span v-if="index < shown.length - 1">, </span>
        </template>
        <span v-if="more > 0"> and {{ more }} more</span>
      </p>
      <p v-else class="text-[12px] text-text-secondary">None.</p>
    </div>
  </div>
</template>

<style scoped>
.plan-facts { display: grid; padding-top: 8px; grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr)); gap: 16px 40px; margin: 0; font-size: 12px; }
.plan-facts > div { min-width: 0; }
.plan-facts dd { margin: 4px 0 0; min-width: 0; overflow-wrap: anywhere; }
.plan-limits-table :deep(.k-table__cell) { white-space: normal; overflow-wrap: anywhere; vertical-align: top; }
.plan-limits__note { display: block; overflow-wrap: anywhere; margin-top: 3px; color: var(--color-text-secondary); line-height: 1.5; }
.plan-limits__id { display: block; margin-top: 2px; font-family: var(--font-mono); font-size: 11px; color: var(--color-text-muted); }
</style>
