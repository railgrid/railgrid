<script setup lang="ts">
// One Rota: the rota (an object in kcp: its spec, status and conditions),
// who is on call on it now and its shifts of the next two weeks (asked of
// the add-on's backend, which answers from its database), and a question to
// the workspace's assistant about it.
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { isKubeNotFound } from '@portal/portalkit/kube'
import { useWatchRefresh } from '@portal/portalkit/useWatch'
import { MessageSquare, Trash2 } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { errorMessage, type OncallAPI } from '../api'
import { rotaStatus, type Rota, type Shift } from '../addon'
import { canAskAssistant, type AssistantEvent, type QuickstartContext } from '../context'
import { askToDelete, remove } from './remove'

const props = defineProps<{
  api: OncallAPI
  ctx: QuickstartContext
  name: string
  cited: AssistantEvent | null
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent, options?: { replace?: boolean }) => void
}>()
const emit = defineEmits<{ 'dismiss-cited': [] }>()

const rota = ref<Rota | null>(null)
const loaded = ref(false)
const loading = ref(false)
const error = ref<string | null>(null)
const deleting = ref(false)

async function load() {
  loading.value = true
  try {
    rota.value = await props.api.get(props.name)
    error.value = null
  } catch (e) {
    error.value = isKubeNotFound(e) ? `There is no Rota ${props.name} in this workspace.` : errorMessage(e)
  } finally {
    loaded.value = true
    loading.value = false
  }
}
void load()
// Read the Rota again whenever it changes: the add-on plans its shifts and
// writes its status a moment after it is created or edited.
useWatchRefresh(() => ({ fetch: props.ctx.fetch, targets: [props.api.watchTarget(props.name)] }), load)

// The shifts are rows the backend answers with, not objects: they are read
// again whenever the status says a new plan is in (observedGeneration).
const shifts = ref<Shift[]>([])
const now = ref<Shift | null>(null)
const shiftsLoaded = ref(false)
const shiftsLoading = ref(false)
const shiftsError = ref<string | null>(null)

async function loadShifts() {
  shiftsLoading.value = true
  try {
    const from = new Date()
    const [window, onCall] = await Promise.all([
      props.api.shifts({ rota: props.name, from, to: new Date(from.getTime() + 14 * 24 * 3600 * 1000) }),
      props.api.onCall(props.name),
    ])
    shifts.value = window.shifts
    now.value = onCall.onCall[0] ?? null
    shiftsError.value = null
  } catch (e) {
    shiftsError.value = errorMessage(e)
  } finally {
    shiftsLoaded.value = true
    shiftsLoading.value = false
  }
}
watch(() => rota.value?.status?.observedGeneration, () => void loadShifts(), { immediate: true })

const columns = [
  { key: 'person', label: 'On call', primary: true },
  { key: 'start', label: 'From' },
  { key: 'end', label: 'Until' },
]
const rows = computed(() => shifts.value.map(s => ({ ...s, key: s.start })))
const status = computed(() => (rota.value ? rotaStatus(rota.value) : ''))

const citedHere = computed(() => props.cited?.name === props.name)
watch(() => props.cited, event => { if (event?.name === props.name) void load() })

const showAsk = computed(() => canAskAssistant(props.ctx))
// ask drafts a question about this Rota in the console's assistant; the
// person reads it and sends it. The assistant answers with the add-on's
// tools, which ask the same backend.
function ask() {
  const members = (rota.value?.spec?.members ?? []).map(m => m.name).join(', ')
  props.ctx.askAssistant?.(`Look at the on-call Rota "${props.name}" in this workspace (members: ${members}). Who is on call now and next, and is anyone on call more than their fair share in the next two weeks?`)
}

async function destroy() {
  if (!(await askToDelete(props.name))) return
  deleting.value = true
  try {
    await remove(props.api, props.name, rota.value?.metadata.uid)
    props.go('rotas', undefined, { replace: true })
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <ResourceBackLink :href="href('rotas') ?? ''" @back="go('rotas', $event)">Rotas</ResourceBackLink>
  <ResourcePage
    :title="name"
    kind="Rota"
    :loaded="loaded && !!rota"
    :loading="loading"
    :error="error"
    :stale="!!rota && !!error"
    retryable
    @retry="load"
  >
    <template v-if="status" #status><StatusBadge :status="status" /></template>
    <template #actions>
      <button v-if="showAsk" class="k-btn k-btn--ghost" type="button" :disabled="!rota" @click="ask">
        <MessageSquare :size="14" aria-hidden="true" /> Ask the assistant
      </button>
      <button class="k-btn k-btn--danger" type="button" :disabled="deleting || !rota" @click="destroy">
        <Trash2 :size="14" aria-hidden="true" /> {{ deleting ? 'Deleting…' : 'Delete' }}
      </button>
    </template>

    <div class="qs-sections">
    <InlineNotification
      v-if="citedHere"
      tone="info"
      message="Opened from the assistant's reply. This is the Rota as it is now."
      dismissible
      @dismiss="emit('dismiss-cited')"
    />
    <template v-if="rota">
      <ResourceSectionCard title="Now" description="Asked of the add-on's backend: GET …/on-call/<rota>.">
        <dl class="qs-facts">
          <dt>On call</dt><dd>{{ now?.person ?? 'Nobody: no shift now' }}</dd>
          <dt>Until</dt><dd><ResourceTimestamp v-if="now" :value="now.end" label="Shift ends" /><span v-else>—</span></dd>
        </dl>
      </ResourceSectionCard>
      <ResourceSectionCard title="Rota" description="What the Rota asks for, and what the add-on planned.">
        <dl class="qs-facts">
          <dt>Members</dt><dd>{{ (rota.spec?.members ?? []).map(m => m.name).join(', ') || '—' }}</dd>
          <dt>Starts</dt><dd><ResourceTimestamp v-if="rota.spec?.start" :value="rota.spec.start" label="First shift" /></dd>
          <dt>Shifts</dt><dd>{{ rota.spec?.shiftHours ?? 24 }} hours each, {{ rota.spec?.weeks ?? 4 }} weeks ahead</dd>
          <dt>Planned</dt><dd>{{ rota.status?.shifts ?? 0 }} shifts</dd>
        </dl>
      </ResourceSectionCard>
      <ResourceSectionCard title="The next two weeks" description="Rows of the add-on's database, asked of its backend: GET …/shifts?rota=.">
        <ResourceTable
          :columns="columns"
          :rows="rows"
          variant="simple"
          aria-label="Shifts"
          row-key="key"
          :loaded="shiftsLoaded"
          :loading="shiftsLoading"
          :error="shiftsError"
          retryable
          empty-text="No shifts in the next two weeks."
          @retry="loadShifts()"
        >
          <template #start="{ value }"><ResourceTimestamp :value="String(value)" label="From" /></template>
          <template #end="{ value }"><ResourceTimestamp :value="String(value)" label="Until" /></template>
        </ResourceTable>
      </ResourceSectionCard>
      <ConditionsPanel
        :conditions="rota.status?.conditions ?? []"
        :generation="rota.metadata.generation"
        :observed-generation="rota.status?.observedGeneration"
        empty-text="The add-on has not planned this Rota yet."
      />
    </template>
    </div>
  </ResourcePage>
</template>
