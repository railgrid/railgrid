<script setup lang="ts">
// Who is on call: a question about every Rota of the workspace at once,
// which no single object answers. The page asks the add-on's backend
// (GET …/on-call and GET …/shifts), which answers from the shifts its
// reconciler planned into its database, and asks again when a Rota changes.
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceStatCards from '@portal/portalkit/ResourceStatCards.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import { useWatchRefresh } from '@portal/portalkit/useWatch'
import { Plus } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { errorMessage, type OncallAPI } from '../api'
import type { Shift } from '../addon'
import type { QuickstartContext } from '../context'
import { routePath } from '../routes'

const props = defineProps<{
  api: OncallAPI
  ctx: QuickstartContext
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent) => void
}>()

const onCall = ref<Shift[]>([])
const week = ref<Shift[]>([])
const person = ref('')
const loaded = ref(false)
const loading = ref(false)
const error = ref<string | null>(null)

async function load() {
  loading.value = true
  try {
    const [now, next] = await Promise.all([
      props.api.onCall(),
      props.api.shifts({ person: person.value.trim() || undefined }),
    ])
    onCall.value = now.onCall
    week.value = next.shifts
    error.value = null
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    loaded.value = true
    loading.value = false
  }
}
void load()
// A Rota created, changed or deleted is a new plan: ask again.
useWatchRefresh(() => ({ fetch: props.ctx.fetch, targets: [props.api.watchTarget()] }), load)

const cards = computed(() => onCall.value.map(s => ({ id: s.rota, label: s.rota, value: s.person, detail: `until ${new Date(s.end).toLocaleString()}` })))
const columns = [
  { key: 'rota', label: 'Rota', primary: true },
  { key: 'person', label: 'On call' },
  { key: 'start', label: 'From' },
  { key: 'end', label: 'Until' },
]
const rows = computed(() => week.value.map(s => ({ ...s, key: `${s.rota}/${s.start}` })))
const detail = (name: unknown) => routePath({ page: 'detail', name: String(name) })

function publishViewState() {
  if (!loaded.value) return
  props.ctx.publishViewState?.({
    mode: 'on-call',
    location: {
      activeRotas: onCall.value.length,
      upcomingShifts: week.value.length,
    },
  })
}
watch([loaded, () => onCall.value.length, () => week.value.length, () => props.ctx], publishViewState, { immediate: true })
onBeforeUnmount(() => props.ctx.publishViewState?.(null))
</script>

<template>
  <ResourcePage
    variant="collection"
    title="On call"
    subtitle="Who is on call now on every rota, and the shifts of the next seven days: answered by the add-on's backend from its database."
    :loaded="loaded"
    :loading="loading"
    :error="error"
    :stale="loaded && !!error"
    retryable
    @retry="load"
  >
    <template #actions>
      <a class="k-btn k-btn--primary" :href="href('new')" @click="go('new', $event)">
        <Plus :size="14" aria-hidden="true" /> New rota
      </a>
    </template>

    <div class="qs-sections">
      <InlineNotification v-if="loaded && !error && onCall.length === 0" tone="info" message="Nobody is on call right now: no rota has a shift now." />
      <ResourceStatCards v-if="cards.length" :cards="cards" aria-label="On call now" />
      <ResourceSectionCard title="The next seven days" description="Every rota's shifts, earliest first.">
        <form class="qs-field" @submit.prevent="load">
          <label class="qs-field-label" for="oc-person">Only the shifts of</label>
          <input id="oc-person" v-model="person" class="k-input" placeholder="Everyone" autocomplete="off" @change="load" />
        </form>
        <ResourceTable
          :columns="columns"
          :rows="rows"
          variant="simple"
          aria-label="Shifts of the next seven days"
          row-key="key"
          :loaded="loaded"
          :loading="loading"
          empty-text="No shifts in the next seven days."
          @row-click="(row) => go(detail(row.rota))"
        >
          <template #rota="{ value }">
            <a class="k-btn k-btn--ghost k-table-resource-link" :href="href(detail(value))" @click.stop="go(detail(value), $event)">{{ value }}</a>
          </template>
          <template #start="{ value }"><ResourceTimestamp :value="String(value)" label="From" /></template>
          <template #end="{ value }"><ResourceTimestamp :value="String(value)" label="Until" /></template>
        </ResourceTable>
      </ResourceSectionCard>
    </div>
  </ResourcePage>
</template>
