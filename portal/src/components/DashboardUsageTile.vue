<script setup lang="ts">
// The organization's usage against its plan, on the workspace dashboard. It
// renders only where the platform meters usage: without metering, or while
// the hub cannot say, the dashboard shows no trace of it.
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ArrowUpRight, RefreshCw } from 'lucide-vue-next'
import { authSessionRevision } from '@/auth/token'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore, type OrgBilling } from '@/stores/tenant'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { canUpgradeDefaultPlan, scopedBillingSettingsLocation } from '@/lib/billing-flow'
import MeteringUsageList from '@/components/MeteringUsageList.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'

const emit = defineEmits<{
  'installed-change': [installed: boolean]
}>()

const tenant = useTenantStore()
const auth = useAuthStore()
const { scopePath } = useScopedNavigation()
const billing = ref<OrgBilling | null>(null)
const meteringInstalled = computed(() => Boolean(billing.value?.installed))
const loading = ref(false)
const failed = ref(false)
const retryButton = ref<HTMLButtonElement | null>(null)
const refreshButton = ref<HTMLButtonElement | null>(null)
const heading = ref<HTMLElement | null>(null)
let generation = 0
let controller: AbortController | undefined

const planName = computed(() => billing.value?.planDisplayName || billing.value?.plan || billing.value?.defaultPlan)
const canUpgrade = computed(() => canUpgradeDefaultPlan(billing.value))
// The billing panel of the organization's settings, without leaving the workspace.
const billingPath = computed(() => scopedBillingSettingsLocation(scopePath))
const upgradePath = computed(() => scopedBillingSettingsLocation(scopePath, { review: true }))
const recordedAt = computed(() => {
  const end = billing.value?.window?.end
  if (!end) return null
  const date = new Date(end)
  return Number.isNaN(date.getTime()) ? null : date.toISOString()
})

async function load() {
  if (loading.value) return
  const current = ++generation
  controller?.abort()
  const org = tenant.orgUUID
  if (!org) return
  controller = new AbortController()
  const session = authSessionRevision()
  loading.value = true
  try {
    const result = await tenant.fetchOrgBilling(org, AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]))
    if (current !== generation || org !== tenant.orgUUID || session !== authSessionRevision()) return
    const returnFocus = typeof document !== 'undefined' && document.activeElement === retryButton.value
    billing.value = result
    failed.value = false
    if (returnFocus) {
      await nextTick()
      if (current === generation && document.activeElement === document.body) heading.value?.focus()
    }
  } catch {
    if (current === generation && org === tenant.orgUUID && session === authSessionRevision()) {
      const returnFocus = typeof document !== 'undefined' && document.activeElement === refreshButton.value
      failed.value = true
      if (returnFocus) {
        await nextTick()
        if (current === generation && document.activeElement === document.body) retryButton.value?.focus()
      }
    }
  } finally {
    if (current === generation) loading.value = false
  }
}

watch([() => tenant.orgUUID, () => auth.user?.userId], () => {
  ++generation
  controller?.abort()
  billing.value = null
  failed.value = false
  loading.value = false
  void load()
}, { immediate: true })

watch(meteringInstalled, (installed) => {
  emit('installed-change', installed)
}, { immediate: true })

onBeforeUnmount(() => {
  ++generation
  controller?.abort()
  emit('installed-change', false)
})
</script>

<template>
  <section v-if="billing?.installed" class="dashboard-usage rounded-xl border border-border-subtle bg-surface-raised p-5" aria-label="Plan usage" :aria-busy="loading">
    <header class="dashboard-usage__header">
      <div class="min-w-0">
        <h2 ref="heading" tabindex="-1" class="text-sm font-semibold text-text-primary">{{ planName ? `${planName} plan usage` : 'Plan usage' }}</h2>
        <p class="mt-1 text-xs text-text-secondary">Shared across all workspaces in this organization.</p>
      </div>
      <div class="dashboard-usage__actions">
        <router-link v-if="canUpgrade" :to="upgradePath" class="k-btn k-btn--ghost text-xs">
          Upgrade plan <ArrowUpRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        </router-link>
        <router-link v-else :to="billingPath" class="k-btn k-btn--ghost text-xs">Plan &amp; billing</router-link>
      </div>
    </header>

    <div v-if="failed" class="dashboard-usage__error mt-4 text-xs text-text-secondary" role="status">
      <p>Couldn’t refresh usage. Showing the last available measurements.</p>
      <button ref="retryButton" type="button" class="k-btn k-btn--ghost text-xs" :aria-disabled="loading" @click="load">{{ loading ? 'Retrying…' : 'Retry' }}</button>
    </div>
    <MeteringUsageList class="mt-4" :limits="billing.limits" :usage="billing.usage" :window="billing.window ?? null" variant="compact" :meter-to="billingPath" />
    <footer class="dashboard-usage__footer mt-3 text-xs text-text-secondary">
      <span v-if="recordedAt">Usage recorded <ResourceTimestamp class="dashboard-usage__timestamp" :value="recordedAt" label="Usage recorded" /></span>
      <span v-else>Latest reported usage</span>
      <button v-if="!failed" ref="refreshButton" type="button" class="k-dashboard-action dashboard-usage__refresh" :aria-disabled="loading" @click="load">
        <RefreshCw class="dashboard-usage__refresh-icon h-3 w-3" :class="loading ? 'k-spin' : ''" :stroke-width="1.75" aria-hidden="true" />{{ loading ? 'Refreshing…' : 'Refresh' }}
      </button>
    </footer>
  </section>
</template>

<style scoped>
.dashboard-usage { width: 100%; min-width: 0; }
.dashboard-usage__header, .dashboard-usage__footer, .dashboard-usage__error { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px 24px; }
.dashboard-usage__actions { flex-shrink: 0; }
.dashboard-usage__footer { align-items: baseline; }
.dashboard-usage__timestamp { vertical-align: baseline; margin-inline-start: 4px; }
.dashboard-usage__refresh { display: inline-block; }
.dashboard-usage__refresh-icon { display: inline-block; vertical-align: middle; margin-inline-end: 6px; }
.dashboard-usage__refresh[aria-disabled="true"] { cursor: wait; }
</style>
