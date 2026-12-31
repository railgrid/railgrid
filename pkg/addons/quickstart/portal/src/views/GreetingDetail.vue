<script setup lang="ts">
// One Greeting: its spec, its status and conditions, and the add-on's verb.
// Publishes passive view state so the floating Workspace Assistant overlay
// knows which Greeting is open without adding a competing header button.
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { isKubeNotFound } from '@portal/portalkit/kube'
import { useWatchRefresh } from '@portal/portalkit/useWatch'
import { Hand, Trash2 } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { errorMessage, type GreetResult, type GreetingsAPI } from '../api'
import { greetingStatus, type Greeting } from '../addon'
import type { AssistantEvent, QuickstartContext } from '../context'
import { askToDelete, remove } from './remove'

const props = defineProps<{
  api: GreetingsAPI
  ctx: QuickstartContext
  name: string
  cited: AssistantEvent | null
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent, options?: { replace?: boolean }) => void
}>()
const emit = defineEmits<{ 'dismiss-cited': [] }>()

const greeting = ref<Greeting | null>(null)
const loaded = ref(false)
const loading = ref(false)
const error = ref<string | null>(null)
const greetResult = ref<GreetResult | null>(null)
const greetError = ref('')
const greetBusy = ref(false)
const deleting = ref(false)

async function load() {
  loading.value = true
  try {
    greeting.value = await props.api.get(props.name)
    error.value = null
  } catch (e) {
    error.value = isKubeNotFound(e) ? `There is no Greeting ${props.name} in this workspace.` : errorMessage(e)
  } finally {
    loaded.value = true
    loading.value = false
  }
}
void load()
// Read again whenever the Greeting changes: the add-on writes its status a
// moment after it is created or edited.
useWatchRefresh(() => ({ fetch: props.ctx.fetch, targets: [props.api.watchTarget(props.name)] }), load)
// The person opened this Greeting from the assistant's reply: read it again,
// the assistant may have changed it. Every event is a new object, so a
// second citation of the same Greeting reads it again too.
const citedHere = computed(() => props.cited?.name === props.name)
watch(() => props.cited, event => { if (event?.name === props.name) void load() })

const status = computed(() => (greeting.value ? greetingStatus(greeting.value) : ''))

function publishViewState() {
  const g = greeting.value
  if (!g) {
    props.ctx.publishViewState?.(null)
    return
  }
  const location: Record<string, string | number | boolean> = {
    resource: props.name.slice(0, 128),
  }
  const greets = (g.spec?.name ?? '').replace(/[\x00-\x1f\x7f]/g, ' ').trim().slice(0, 128)
  if (greets) location.greets = greets
  if (status.value) location.status = status.value.slice(0, 128)
  props.ctx.publishViewState?.({ mode: 'detail', location })
}
watch([greeting, status, () => props.ctx], publishViewState, { immediate: true })
onBeforeUnmount(() => props.ctx.publishViewState?.(null))

// greet calls the add-on's verb, which answers with the Greeting's message
// and who asked.
async function greet() {
  greetBusy.value = true
  greetError.value = ''
  greetResult.value = null
  try {
    greetResult.value = await props.api.greet(props.name)
  } catch (e) {
    greetError.value = errorMessage(e)
  } finally {
    greetBusy.value = false
  }
}

async function destroy() {
  if (!(await askToDelete(props.name))) return
  deleting.value = true
  try {
    await remove(props.api, props.name, greeting.value?.metadata.uid)
    props.go('greetings', undefined, { replace: true })
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <ResourceBackLink :href="href('greetings') ?? ''" @back="go('greetings')">Greetings</ResourceBackLink>
  <ResourcePage
    :title="name"
    kind="Greeting"
    :loaded="loaded && !!greeting"
    :loading="loading"
    :error="error"
    :stale="!!greeting && !!error"
    retryable
    @retry="load"
  >
    <template v-if="status" #status><StatusBadge :status="status" /></template>
    <template #actions>
      <button class="k-btn k-btn--primary" type="button" :disabled="greetBusy || !greeting" @click="greet">
        <Hand :size="14" aria-hidden="true" /> {{ greetBusy ? 'Greeting…' : 'Greet' }}
      </button>
      <button class="k-btn k-btn--danger" type="button" :disabled="deleting || !greeting" @click="destroy">
        <Trash2 :size="14" aria-hidden="true" /> {{ deleting ? 'Deleting…' : 'Delete' }}
      </button>
    </template>

    <div class="qs-sections">
    <InlineNotification
      v-if="citedHere"
      tone="info"
      message="Opened from the assistant's reply. This is the Greeting as it is now."
      dismissible
      @dismiss="emit('dismiss-cited')"
    />
    <InlineNotification
      v-if="greetResult"
      tone="success"
      :title="greetResult.message"
      :message="`Said to ${greetResult.to} by the add-on's greet verb.`"
      dismissible
      @dismiss="greetResult = null"
    />
    <InlineNotification v-if="greetError" tone="error" :message="`Greet failed: ${greetError}`" dismissible @dismiss="greetError = ''" />

    <template v-if="greeting">
      <ResourceSectionCard title="Spec" description="What the Greeting asks for.">
        <dl class="qs-facts">
          <dt>Greets</dt><dd>{{ greeting.spec?.name || '—' }}</dd>
          <dt>Created</dt><dd>{{ greeting.metadata.creationTimestamp || '—' }}</dd>
        </dl>
      </ResourceSectionCard>
      <ResourceSectionCard title="Status" description="What the add-on made of it.">
        <dl class="qs-facts">
          <dt>Message</dt><dd>{{ greeting.status?.message || 'Not written yet' }}</dd>
          <dt>Generation</dt><dd>{{ greeting.metadata.generation ?? '—' }} (observed {{ greeting.status?.observedGeneration ?? '—' }})</dd>
        </dl>
      </ResourceSectionCard>
      <ConditionsPanel
        :conditions="greeting.status?.conditions ?? []"
        :generation="greeting.metadata.generation"
        :observed-generation="greeting.status?.observedGeneration"
        empty-text="The add-on has not reported on this Greeting yet."
      />
    </template>
    </div>
  </ResourcePage>
</template>
