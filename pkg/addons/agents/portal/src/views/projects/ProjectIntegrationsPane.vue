<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Loader2, RefreshCw, Users, Wrench } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { ApiClient } from '../../api'
import {
  getProjectView,
  type ProjectView,
} from '../../projectsApi'
import { safeExternalHref } from '../../chat/delegatedWorkbench'
import { useProjectAuthentication } from './useProjectAuthentication'
import type { AppStore } from '../../store'
import { useStoreRevision } from '../../vue/runtime'
import AgentsWorkbenchSection from '../AgentsWorkbenchSection.vue'

const props = defineProps<{ store: AppStore; api: ApiClient; projectName: string; active?: boolean }>()
const emit = defineEmits<{ 'open-share': []; 'open-tab': [tab: string] }>()

const revision = useStoreRevision(() => props.store)
const toolConnections = computed(() => { revision.value; return props.store.toolConnections.data })

const loading = ref(false)
const error = ref('')
const projectView = ref<ProjectView | null>(null)

let loadSerial = 0

const {
  authentication,
  authBadge,
  authSubtitle,
  canToggleAuth,
  loadAuthentication,
  resetAuthentication,
  toggleAuthentication,
  togglingAuth,
} = useProjectAuthentication({
  getCtx: () => props.api.ctx,
  getProjectName: () => props.projectName,
  loading,
})

const visibilityLabel = computed(() => {
  const vis =
    projectView.value?.sharing?.preview?.mode ||
    projectView.value?.sharing?.visibility ||
    projectView.value?.sharing?.accessMode
  if (vis === 'public') return 'Public'
  if (vis === 'restricted') return 'Restricted'
  return 'Workspace'
})

const syncConflict = computed(() => Boolean(projectView.value?.sourceWorkspace?.syncConflict))
const safePullRequestURL = computed(() =>
  safeExternalHref(projectView.value?.sourceWorkspace?.pullRequestURL),
)
const syncConflictMessage = computed(() => {
  const paths = projectView.value?.sourceWorkspace?.conflictPaths ?? []
  return paths.length
    ? `Auto-publish paused due to upstream conflicts in: ${paths.join(', ')}.`
    : 'Auto-publish paused because the shared SourceWorkspace diverged from upstream.'
})
const hasDevOverrides = computed(() => Boolean(
  devOverrides.value?.installCommand
  || devOverrides.value?.startCommand
  || devOverrides.value?.watchPaths?.length,
))
const repoPath = computed(() => projectView.value?.repository?.path?.trim() || '.')
const repoBranch = computed(() =>
  projectView.value?.repository?.branch?.trim() || projectView.value?.sourceWorkspace?.branch?.trim() || '',
)
const repoIncludePaths = computed(() => projectView.value?.repository?.includePaths ?? [])
const repoPublishMode = computed(() =>
  projectView.value?.repository?.publishMode === 'pullRequest' ? 'pullRequest' : 'direct',
)
const repoBaseBranch = computed(() => projectView.value?.repository?.baseBranch?.trim() || '')
const repoWorkflowFile = computed(() => projectView.value?.repository?.workflowFile?.trim() || '')
const repoPackagePrefix = computed(() => projectView.value?.repository?.packagePrefix?.trim() || '')
const sourceWorkspaceRef = computed(() =>
  projectView.value?.sourceWorkspaceRef?.trim() || projectView.value?.sourceWorkspace?.name?.trim() || '',
)
const devOverrides = computed(() => projectView.value?.development)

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
  loading.value = true
  error.value = ''
  try {
    const [viewRes] = await Promise.allSettled([
      getProjectView(props.api.ctx, targetProject),
      loadAuthentication(targetProject),
    ])
    if (serial !== loadSerial || props.projectName !== targetProject) return
    if (viewRes.status === 'fulfilled') {
      projectView.value = viewRes.value
    } else {
      error.value = viewRes.reason instanceof Error ? viewRes.reason.message : 'Could not load project integration status.'
    }
  } finally {
    if (serial === loadSerial && props.projectName === targetProject) {
      loading.value = false
    }
  }
}

watch(() => props.projectName, () => {
  loadSerial++
  resetAuthentication()
  loading.value = false
  error.value = ''
  projectView.value = null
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

    <InlineNotification
      v-if="syncConflict"
      tone="warning"
      title="SourceWorkspace sync conflict"
      :message="syncConflictMessage"
      action-label="Refresh"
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
        <div v-if="sourceWorkspaceRef" class="agents-project-kv__row">
          <span class="agents-project-kv__label">SourceWorkspace</span>
          <span class="agents-project-kv__value">
            <code>{{ sourceWorkspaceRef }}</code>
            <span v-if="projectView?.sourceWorkspace?.headCommitSHA" class="muted agents-kv-sub">
              {{ projectView.sourceWorkspace.headCommitSHA.slice(0, 7) }}
            </span>
          </span>
        </div>
        <div v-if="repoBranch || repoPath !== '.'" class="agents-project-kv__row">
          <span class="agents-project-kv__label">Scope</span>
          <span class="agents-project-kv__value">
            <code v-if="repoBranch">{{ repoBranch }}</code>
            <span v-if="repoBranch" class="muted"> · </span>
            <code>{{ repoPath }}</code>
          </span>
        </div>
        <div v-if="repoIncludePaths.length" class="agents-project-kv__row">
          <span class="agents-project-kv__label">Shared includePaths</span>
          <span class="agents-project-kv__value">
            <code>{{ repoIncludePaths.join(', ') }}</code>
          </span>
        </div>
        <div v-if="projectView?.repository?.ref" class="agents-project-kv__row">
          <span class="agents-project-kv__label">Publish mode</span>
          <span class="agents-project-kv__value">
            <StatusBadge
              :status="repoPublishMode === 'pullRequest' ? 'PULL REQUEST' : 'DIRECT'"
              :tone="repoPublishMode === 'pullRequest' ? 'warning' : 'muted'"
            />
            <span v-if="repoPublishMode === 'pullRequest' && repoBaseBranch" class="muted agents-kv-sub">
              base: {{ repoBaseBranch }}
            </span>
          </span>
        </div>
        <div v-if="safePullRequestURL" class="agents-project-kv__row">
          <span class="agents-project-kv__label">Open pull request</span>
          <a
            :href="safePullRequestURL"
            target="_blank"
            rel="noopener noreferrer"
            class="agents-project-kv__value"
          ><code>{{ projectView?.sourceWorkspace?.pullRequestRef || 'View PR' }}</code></a>
        </div>
        <div v-if="repoWorkflowFile" class="agents-project-kv__row">
          <span class="agents-project-kv__label">CI workflow file</span>
          <code>{{ repoWorkflowFile }}</code>
        </div>
        <div v-if="repoPackagePrefix" class="agents-project-kv__row">
          <span class="agents-project-kv__label">Package prefix</span>
          <code>{{ repoPackagePrefix }}</code>
        </div>
        <div v-if="hasDevOverrides" class="agents-project-kv__row">
          <span class="agents-project-kv__label">Dev overrides</span>
          <span class="agents-project-kv__value">
            <code v-if="devOverrides?.installCommand">{{ devOverrides.installCommand }}</code>
            <span v-if="devOverrides?.installCommand && (devOverrides?.startCommand || devOverrides?.watchPaths?.length)" class="muted"> · </span>
            <code v-if="devOverrides?.startCommand">{{ devOverrides.startCommand }}</code>
            <span v-if="devOverrides?.startCommand && devOverrides?.watchPaths?.length" class="muted"> · </span>
            <code v-if="devOverrides?.watchPaths?.length">watch: {{ devOverrides.watchPaths.join(', ') }}</code>
          </span>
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
