<script setup lang="ts">
import ResourceDeleteFailure from '../portalkit/ResourceDeleteFailure.vue'
import type { PublishPageResource } from '../portalkit/page-context'
import ResourceTimestamp from '../portalkit/ResourceTimestamp.vue'
import { portalHref } from '../portalkit/navigation'
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { Boxes, CalendarClock, FileCode2, RefreshCw } from 'lucide-vue-next'
import StatusBadge from '../portalkit/StatusBadge.vue'
import ViewValue from '../components/ViewValue.vue'
import { api, isContextChangedError } from '../api'
import ActionMenu, { type ActionMenuItem } from '../portalkit/ActionMenu.vue'
import ConditionsPanel, { type ConditionInfo } from '../portalkit/ConditionsPanel.vue'
import ResourcePage from '../portalkit/ResourcePage.vue'
import ResourceBackLink from '../portalkit/ResourceBackLink.vue'
import ResourceSectionCard from '../portalkit/ResourceSectionCard.vue'
import ResourceStatCards, { type ResourceStatCard } from '../portalkit/ResourceStatCards.vue'
import ResourceTable from '../portalkit/ResourceTable.vue'
import { confirmDialog } from '../portalkit/confirm'
import { toast } from '../portalkit/toast'
import {
  createAdaptiveRefreshTimer,
  createLatestRefreshController,
  FAST_REFRESH_MS,
  sameResourceIdentity,
  STABLE_REFRESH_MS,
  type ResourceRefreshMode,
  type ResourceTombstones,
} from '../refresh'
import { resolve } from '../view'
import { REASON_INSTANCE_NOT_FOUND, type Instance, type RailgridContext, type TemplateView } from '../types'

const props = defineProps<{ agentThreadReturn?: RailgridContext['agentThreadReturn']; instanceName: string; tombstones: ResourceTombstones; publishPageResource?: PublishPageResource }>()
const emit = defineEmits<{ (e: 'navigate', view: string): void }>()

const inst = ref<Instance | null>(null)
const view = ref<TemplateView | null>(null)
const loading = ref(false)
const refreshMode = ref<ResourceRefreshMode>('foreground')
const loaded = ref(false)
const error = ref<string | null>(null)
const deleting = ref(false)
const detailRoot = ref<HTMLElement | null>(null)
const deleteError = ref<{ name: string; uid?: string; message: string } | null>(null)
const conditionsSection = ref<InstanceType<typeof ResourceSectionCard> | null>(null)
let active = true
let mounted = false
let navigatingAway = false
let acceptedDeletingIdentity: { name: string; uid?: string } | null = null

// Only publish an identity after the page has successfully read it. A failed
// refresh clears the hint; an old response cannot republish after navigation.
watch([inst, error, () => props.publishPageResource], ([instance, readError, publish]) => {
  publish?.(instance && !readError ? {
    apiVersion: 'infrastructure.railgrid.ai/v1alpha1', kind: 'Instance', resource: 'instances',
    name: instance.name, uid: instance.uid, readTool: 'get_instance',
  } : null)
}, { immediate: true, flush: 'post' })
onUnmounted(() => props.publishPageResource?.(null))

const DELETING_MESSAGE = 'Deletion is in progress while provisioned resources are cleaned up.'

function instanceIsDeleting(instance: Instance): boolean {
  return Boolean(instance.deletionTimestamp) || props.tombstones.has(instance.name, instance.uid)
}

const deletionInProgress = computed(() => deleting.value || Boolean(inst.value && instanceIsDeleting(inst.value)))
const foregroundLoading = computed(() => loading.value && refreshMode.value === 'foreground')
const actionItems = computed<ActionMenuItem[]>(() => [{
  id: 'delete',
  label: deleting.value || deletionInProgress.value ? 'Deleting instance…' : 'Delete instance',
  tone: 'danger',
  disabled: !inst.value || foregroundLoading.value || deleting.value || deletionInProgress.value,
  busy: deleting.value,
}])
const displayedPhase = computed(() => deletionInProgress.value ? 'Deleting' : inst.value?.phase ?? '')
const needsConditionReview = computed(() =>
  !deletionInProgress.value && ['failed', 'error'].includes(displayedPhase.value.toLowerCase()) && conditions.value.length > 0,
)
const displayedMessage = computed(() => {
  if (!inst.value) return undefined
  return deletionInProgress.value ? DELETING_MESSAGE : inst.value.message
})

function acceptedDeletingInstance(instance: Instance): boolean {
  if (!acceptedDeletingIdentity || acceptedDeletingIdentity.name !== instance.name) return false
  return acceptedDeletingIdentity.uid === undefined || instance.uid === undefined ||
    acceptedDeletingIdentity.uid === instance.uid
}

const conditions = computed<ConditionInfo[]>(() => (inst.value?.conditions ?? []).map(condition => ({
  type: condition.type,
  status: condition.status,
  reason: condition.reason,
  message: condition.message,
  lastTransitionTime: condition.time,
})))
function reviewConditions(): void {
  const section = conditionsSection.value?.$el as HTMLElement | undefined
  section?.focus()
}
const conditionObservedGeneration = computed(() => {
  if (inst.value?.observedGeneration !== undefined) return inst.value.observedGeneration
  return undefined
})
const childRows = computed<Array<Record<string, unknown>>>(() => (inst.value?.children ?? []).map(child => ({
  ...child,
  rowID: `${child.apiVersion}/${child.kind}/${child.namespace}/${child.name}`,
  namespaceLabel: child.namespace || '—',
  phaseLabel: child.phase || '—',
})))
const detailGroups = computed(() => {
  const instance = inst.value
  if (!instance) return []
  return (view.value?.detail ?? [])
    .map(group => ({
      ...group,
      fields: group.fields
        .map(field => ({ field, value: resolve(field, instance) }))
        .filter(({ value }) => !value.empty),
    }))
    .filter(group => group.fields.length > 0)
})

const readState = computed<boolean | null>(() => {
  if (loaded.value) return true
  if (error.value) return false
  return loading.value ? false : null
})

const statCards = computed<ResourceStatCard[]>(() => [
  {
    id: 'template',
    label: 'Template',
    value: inst.value?.template || '—',
    icon: FileCode2,
    mono: true,
  },
  {
    id: 'children',
    label: 'Child resources',
    value: inst.value?.children?.length ?? 0,
    detail: 'Reported by controller',
    icon: Boxes,
  },
  {
    id: 'created',
    label: 'Created',
    value: inst.value?.createdAt || '—',
    detail: 'Instance creation time',
    icon: CalendarClock,
    mono: true,
  },
])

function errorMessage(error: unknown, fallback: string): string {
  const value = error as { reason?: string; message?: string }
  return value.reason ? `${value.reason}: ${value.message || fallback}` : value.message || fallback
}

function refreshCadence(): number {
  if (!loaded.value || error.value || deletionInProgress.value || inst.value?.phase !== 'Ready') {
    return FAST_REFRESH_MS
  }
  return STABLE_REFRESH_MS
}

const pollTimer = createAdaptiveRefreshTimer(
  () => { if (!navigatingAway) void load('background') },
  refreshCadence,
)

const refresh = createLatestRefreshController(async (requestID, mode) => {
  refreshMode.value = mode
  loading.value = true
  try {
    const instance = await api.getInstance(props.instanceName)
    if (!refresh.isCurrent(requestID)) return
    if (props.tombstones.has(instance.name, instance.uid) && !acceptedDeletingInstance(instance)) {
      navigatingAway = true
      emit('navigate', 'instances')
      return
    }
    if (instance.deletionTimestamp) {
      props.tombstones.add(instance.name, instance.uid)
      acceptedDeletingIdentity = { name: instance.name, uid: instance.uid }
    } else if (acceptedDeletingIdentity && !acceptedDeletingInstance(instance)) {
      acceptedDeletingIdentity = null
    }
    let nextView = view.value
    try {
      nextView = (await api.getTemplate(instance.template)).template.view ?? null
    } catch (caught) {
      if (isContextChangedError(caught)) throw caught
      // Presentation metadata is secondary to the instance read. Keep the
      // last successful detail view during a transient template failure.
    }
    if (!refresh.isCurrent(requestID)) return
    inst.value = instance
    view.value = nextView
    loaded.value = true
    error.value = null
  } catch (caught) {
    if (!refresh.isCurrent(requestID) || isContextChangedError(caught)) return
    const reason = (caught as { reason?: string }).reason
    if (reason === REASON_INSTANCE_NOT_FOUND &&
      (props.tombstones.has(props.instanceName) || (inst.value && instanceIsDeleting(inst.value)))) {
      navigatingAway = true
      emit('navigate', 'instances')
      return
    }
    error.value = errorMessage(caught, 'failed to get instance')
  } finally {
    if (refresh.isCurrent(requestID)) {
      loading.value = false
      if (mounted && active && !navigatingAway) pollTimer.schedule()
    }
  }
})

function load(mode: ResourceRefreshMode = 'foreground'): Promise<void> {
  if (mode === 'foreground' && loading.value) refreshMode.value = 'foreground'
  return refresh.request(mode)
}

function refreshFromHeader(): void {
  if (foregroundLoading.value || deleting.value || deletionInProgress.value) return
  void load('foreground')
}

watch(
  () => props.instanceName,
  () => {
    refresh.invalidate()
    navigatingAway = false
    acceptedDeletingIdentity = null
    inst.value = null
    view.value = null
    loaded.value = false
    error.value = null
    deleteError.value = null
    void load()
  },
  { immediate: true },
)

async function executeDelete() {
  if (deleting.value || deletionInProgress.value || !inst.value) return
  const expectedInstance = inst.value
  const confirmed = await confirmDialog({
    title: 'Delete instance',
    message: `"${props.instanceName}" and the resources it provisioned, including its bridged credentials Secret, will be permanently deleted.`,
    irreversibleMessage: `Deleting "${props.instanceName}" cannot be undone.`,
    confirmLabel: 'Delete instance',
    danger: true,
    verificationText: props.instanceName,
    verificationLabel: 'the instance name',
  })
  if (!confirmed || !active || !sameResourceIdentity(expectedInstance, inst.value) || instanceIsDeleting(inst.value)) return

  const deletingInstance = inst.value
  deleting.value = true
  try {
    await api.deleteInstance(deletingInstance.name, deletingInstance.uid)
    if (active) {
      if (deleteError.value?.name === deletingInstance.name && deleteError.value.uid === deletingInstance.uid) deleteError.value = null
      props.tombstones.add(deletingInstance.name, deletingInstance.uid)
      toast('info', `Instance deletion requested for ${deletingInstance.name}.`)
      navigatingAway = true
      emit('navigate', 'instances')
    }
  } catch (caught) {
    if (active && sameResourceIdentity(deletingInstance, inst.value) && !isContextChangedError(caught)) deleteError.value = { name: deletingInstance.name, uid: deletingInstance.uid, message: errorMessage(caught, 'delete failed') }
  } finally {
    deleting.value = false
  }
}


async function dismissDeleteError() {
  deleteError.value = null
  await nextTick()
  detailRoot.value?.querySelector<HTMLElement>('.k-resource-page__title')?.focus({ preventScroll: true })
}

function selectAction(action: string) {
  if (action === 'delete') void executeDelete()
}

function goBack() {
  if (deleting.value || deletionInProgress.value) return
  if (props.agentThreadReturn) props.agentThreadReturn.navigate()
  else emit('navigate', 'instances')
}

onMounted(() => {
  mounted = true
  if (!loading.value) pollTimer.schedule()
})
onUnmounted(() => {
  active = false
  mounted = false
  pollTimer.stop()
  refresh.stop()
})
</script>

<template>
  <section ref="detailRoot" class="instance-detail">
    <ResourceBackLink
      class="instance-detail__back"
      :href="agentThreadReturn?.href ?? portalHref('/ui/providers/infrastructure/instances')"
      :disabled="deleting || deletionInProgress"
      @back="goBack"
    >
      {{ agentThreadReturn ? 'Back to agent thread' : 'Instances' }}
    </ResourceBackLink>

    <ResourcePage
      :title="inst?.name || instanceName"
      kind="Instance"
      :loaded="readState"
      :loading="loading"
      :refresh-mode="refreshMode"
      :error="error"
      :stale="loaded && !!error"
      retryable
      @retry="load('foreground')"
    >
      <template #meta>
        <span>Infrastructure</span>
        <span v-if="inst" aria-hidden="true">·</span>
        <span v-if="inst?.template">Template <code>{{ inst.template }}</code></span>
        <span v-else-if="inst" class="muted">Template metadata unavailable</span>
      </template>
      <template v-if="inst" #status>
        <span class="instance-status-label">Status</span>
        <StatusBadge
          :status="displayedPhase"
          :tone="displayedPhase === 'Deleting' ? 'warning' : null"
          :title="displayedMessage"
        />
      </template>
      <template #actions>
        <div class="instance-detail__actions" role="group" aria-label="Instance actions">
          <button
            class="k-btn k-btn--ghost icon-text"
            type="button"
            aria-label="Refresh instance"
            :disabled="deleting || deletionInProgress"
            :aria-disabled="foregroundLoading || undefined"
            :aria-busy="foregroundLoading || undefined"
            @click="refreshFromHeader"
          >
            <RefreshCw :size="14" :class="{ 'k-spin': foregroundLoading }" aria-hidden="true" />
            {{ foregroundLoading ? 'Refreshing…' : 'Refresh' }}
          </button>
          <ActionMenu
            label="More instance actions"
            :busy="deletionInProgress" busy-label="Deleting instance…"
            :items="actionItems"
            :disabled="!inst || foregroundLoading || deleting || deletionInProgress"
            @select="selectAction"
          />
        </div>
      </template>
      <template #summary>
        <div class="instance-detail__summary">
          <div v-if="needsConditionReview" class="instance-detail__attention">
            <p>Review the controller conditions for more information about this instance.</p>
            <button class="k-btn k-btn--ghost" type="button" @click="reviewConditions">Review conditions</button>
          </div>
          <ResourceStatCards :cards="statCards" density="compact" aria-label="Instance summary">
            <template #value-created><ResourceTimestamp :value="inst?.createdAt" label="Instance created" /></template>
          </ResourceStatCards>
        </div>
      </template>
      <template #body>
        <p v-if="deleting" class="instance-message" role="status" aria-live="polite">Requesting deletion of this instance…</p>
        <ResourceDeleteFailure v-if="deleteError" :title="`Could not delete instance ${deleteError.name}`" :message="deleteError.message" retry-hint="Use Delete to try again." @dismiss="dismissDeleteError" />

        <div v-if="inst" class="instance-detail__sections">
          <template v-if="detailGroups.length">
            <ResourceSectionCard
              v-for="(group, groupIndex) in detailGroups"
              :id="`instance-detail-group-${groupIndex}`"
              :key="group.title || groupIndex"
              :title="group.title || ''"
            >
              <dl class="detail-fields">
                <div v-for="entry in group.fields" :key="entry.field.label" class="detail-field">
                  <dt>{{ entry.field.label }}</dt>
                  <dd><ViewValue :value="entry.value" :interactive="!deletionInProgress" /></dd>
                </div>
              </dl>
            </ResourceSectionCard>
          </template>

          <ResourceSectionCard v-else id="instance-values" title="Values">
            <pre>{{ JSON.stringify(inst.values, null, 2) }}</pre>
          </ResourceSectionCard>

          <ResourceSectionCard ref="conditionsSection" id="instance-conditions" tabindex="-1" eyebrow="Diagnostics" title="Conditions" description="Controller conditions and generation freshness for this instance.">
            <ConditionsPanel
              :show-title="false"
              :conditions="conditions"
              :generation="inst.generation"
              :observed-generation="conditionObservedGeneration"
            />
          </ResourceSectionCard>

          <ResourceSectionCard id="instance-children" eyebrow="Provisioned resources" title="Child resources" description="Resources reported by the infrastructure controller for this instance.">
            <ResourceTable
              :columns="[
                { key: 'kind', label: 'Kind' },
                { key: 'name', label: 'Name', primary: true },
                { key: 'namespaceLabel', label: 'Namespace' },
                { key: 'phaseLabel', label: 'Phase' },
              ]"
              :rows="childRows"
              aria-label="Instance child resources"
              row-key="rowID"
              :interactive="false"
              empty-text="No child resources have been reported yet."
            >
              <template #kind="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
              <template #name="{ value }"><span class="k-cell-mono">{{ value }}</span></template>
              <template #phaseLabel="{ value }"><StatusBadge :status="String(value)" /></template>
            </ResourceTable>
          </ResourceSectionCard>
        </div>
      </template>
    </ResourcePage>
  </section>
</template>
