<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Loader2, RefreshCw, Users, Wrench } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import {
  describeProjectAuthentication,
  getProjectAuthentication,
  getProjectView,
  setProjectAuthentication,
  type ProjectAuthentication,
  type ProjectView,
} from '../../projectsApi'
import type { AppStore } from '../../store'
import { useStoreRevision } from '../../vue/runtime'
import AgentsWorkbenchSection from '../AgentsWorkbenchSection.vue'

const props = defineProps<{ store: AppStore; api: ApiClient; projectName: string; active?: boolean }>()
const emit = defineEmits<{ 'open-share': []; 'open-tab': [tab: string] }>()

const revision = useStoreRevision(() => props.store)
const toolConnections = computed(() => { revision.value; return props.store.toolConnections.data })

const loading = ref(false)
const togglingAuth = ref(false)
const error = ref('')
const authError = ref('')
const projectView = ref<ProjectView | null>(null)
const authentication = ref<ProjectAuthentication | null>(null)

let loadSerial = 0
let authSerial = 0

const authView = computed(() =>
  describeProjectAuthentication(authentication.value, {
    loading: loading.value,
    error: authError.value,
    toggling: togglingAuth.value,
  }),
)
const authBadge = computed(() => authView.value.badge)
const authSubtitle = computed(() => authView.value.subtitle)
const canToggleAuth = computed(() => authView.value.canToggle)

const visibilityLabel = computed(() => {
  const vis =
    projectView.value?.sharing?.preview?.mode ||
    projectView.value?.sharing?.visibility ||
    projectView.value?.sharing?.accessMode
  if (vis === 'public') return 'Public'
  if (vis === 'restricted') return 'Restricted'
  return 'Workspace'
})

function connectionReady(conn: (typeof toolConnections.value)[number]): { label: string; tone: 'success' | 'warning' | 'muted' } {
  const ready = conn.status?.conditions?.find(c => c.type === 'Ready')
  if (ready?.status === 'True') return { label: 'READY', tone: 'success' }
  if (ready?.status === 'False') return { label: 'ATTENTION', tone: 'warning' }
  return { label: 'CONNECTED', tone: 'success' }
}

async function load(): Promise<void> {
  if (!props.projectName) return
  const targetProject = props.projectName
  const serial = ++loadSerial
  const currentAuthSerial = ++authSerial
  loading.value = true
  error.value = ''
  authError.value = ''
  try {
    const [viewRes, authRes] = await Promise.allSettled([
      getProjectView(props.api.ctx, targetProject),
      getProjectAuthentication(props.api.ctx, targetProject),
    ])
    if (serial !== loadSerial || props.projectName !== targetProject) return
    if (viewRes.status === 'fulfilled') {
      projectView.value = viewRes.value
    } else {
      error.value = viewRes.reason instanceof Error ? viewRes.reason.message : 'Could not load project integration status.'
    }
    if (authRes.status === 'fulfilled') {
      if (currentAuthSerial === authSerial) authentication.value = authRes.value
    } else if (currentAuthSerial === authSerial) {
      authentication.value = null
      authError.value = authRes.reason instanceof Error ? authRes.reason.message : 'Could not load Railgrid Auth status.'
    }
  } finally {
    if (serial === loadSerial && props.projectName === targetProject) {
      loading.value = false
    }
  }
}

async function toggleAuthentication(): Promise<void> {
  const targetProject = props.projectName
  if (!targetProject || !authentication.value || togglingAuth.value) return
  const nextEnabled = !authentication.value.enabled
  if (nextEnabled && !authentication.value.supported) return
  const currentAuthSerial = ++authSerial
  togglingAuth.value = true
  try {
    const res = await setProjectAuthentication(props.api.ctx, targetProject, nextEnabled)
    if (currentAuthSerial === authSerial && props.projectName === targetProject) {
      authentication.value = res
      authError.value = ''
    }
    toast('ok', res.enabled ? 'Railgrid Auth enabled. Runtime is updating.' : 'Railgrid Auth disabled.')
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not update Railgrid Auth.')
  } finally {
    if (props.projectName === targetProject) {
      togglingAuth.value = false
    }
  }
}

watch(() => props.projectName, () => {
  loadSerial++
  authSerial++
  loading.value = false
  togglingAuth.value = false
  error.value = ''
  authError.value = ''
  projectView.value = null
  authentication.value = null
})

watch([() => props.projectName, () => props.active], ([name, active]) => {
  if (name && active) void load()
}, { immediate: true })
</script>

<template>
  <AIWorkbenchPane
    title="Integrations"
    description="Identity, repository runtime, and workspace tool connections available to this project."
  >
    <template #actions>
      <button
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="loading"
        aria-label="Refresh integrations"
        @click="load"
      >
        <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ loading ? 'Refreshing…' : 'Refresh' }}</span>
      </button>
    </template>

    <InlineNotification
      v-if="error"
      tone="warning"
      title="Could not refresh project integrations"
      :message="error"
      action-label="Retry"
      @action="load"
    />

    <AgentsWorkbenchSection
      title="Access &amp; identity"
      :description="`Workspace identity headers and preview access rules for ${projectName}.`"
    >
      <template #actions>
        <button type="button" class="k-btn k-btn--ghost" @click="emit('open-share')">
          <Users :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span>Manage access</span>
        </button>
      </template>

      <div class="agents-project-kv">
        <div class="agents-project-kv__row">
          <div>
            <strong>Railgrid SSO Identity</strong>
            <p class="muted agents-kv-sub">{{ authSubtitle }}</p>
          </div>
          <div class="agents-project-kv__controls">
            <StatusBadge :status="authBadge.label" :tone="authBadge.tone" />
            <button
              v-if="authentication"
              type="button"
              class="k-btn k-btn--sm"
              :class="authentication.enabled ? 'k-btn--ghost' : 'k-btn--primary'"
              :disabled="!canToggleAuth"
              @click="toggleAuthentication"
            >
              <Loader2 v-if="togglingAuth" class="k-spin" :size="13" aria-hidden="true" />
              <span>{{ togglingAuth ? 'Saving…' : authentication.enabled ? 'Disable' : 'Enable' }}</span>
            </button>
          </div>
        </div>
        <div class="agents-project-kv__row">
          <div>
            <strong>Preview visibility</strong>
            <p class="muted agents-kv-sub">Controls who can open this project’s preview URL.</p>
          </div>
          <StatusBadge :status="visibilityLabel.toUpperCase()" :tone="visibilityLabel === 'Public' ? 'warning' : 'muted'" />
        </div>
      </div>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection
      title="Repository &amp; runtime"
      description="Live source repository and sandbox runtime links backing this project."
    >
      <div class="agents-project-kv">
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Git repository</span>
          <span v-if="projectView?.repository?.ref" class="agents-project-kv__value">
            <code>{{ projectView.repository.ref }}</code>
          </span>
          <span v-else class="muted">Managed workspace</span>
        </div>
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Dev preview runtime</span>
          <StatusBadge
            :status="projectView?.previewURL ? 'READY' : 'STARTING'"
            :tone="projectView?.previewURL ? 'success' : 'muted'"
          />
        </div>
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Production runtime</span>
          <StatusBadge
            :status="projectView?.productionURL ? 'LIVE' : 'NOT DEPLOYED'"
            :tone="projectView?.productionURL ? 'success' : 'muted'"
          />
        </div>
      </div>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection
      :title="`Workspace tool connections (${toolConnections.length})`"
      :description="`Tenant-scoped connectors available to ${projectName} and its bound agent threads.`"
    >
      <template #actions>
        <button type="button" class="k-btn k-btn--ghost" @click="emit('open-tab', 'tools')">
          <Wrench :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span>Open Tools tab</span>
        </button>
      </template>

      <div v-if="toolConnections.length === 0" class="muted agents-empty-inline">
        No additional tool connections configured in this workspace yet.
      </div>
      <ul v-else class="agents-integrations-list" role="list">
        <li v-for="conn in toolConnections" :key="conn.metadata.name" class="agents-integrations-item">
          <div class="agents-integrations-item__info">
            <code>{{ conn.spec?.displayName || conn.metadata.name }}</code>
            <span v-if="conn.spec?.type || conn.spec?.url" class="muted">
              {{ [conn.spec?.type, conn.spec?.url].filter(Boolean).join(' · ') }}
            </span>
          </div>
          <StatusBadge :status="connectionReady(conn).label" :tone="connectionReady(conn).tone" />
        </li>
      </ul>
    </AgentsWorkbenchSection>
  </AIWorkbenchPane>
</template>
