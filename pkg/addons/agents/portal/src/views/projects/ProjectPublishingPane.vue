<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Check, Copy, ExternalLink, Loader2, RefreshCw, Rocket, Users } from 'lucide-vue-next'
import AITimestamp from '@portal/agentkit/AITimestamp.vue'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import {
  describeProjectAuthentication,
  getProjectAuthentication,
  getPromotion,
  listReleases,
  promoteProject,
  setProjectAuthentication,
  type ProjectAuthentication,
  type ProjectPromotion,
  type ProjectRelease,
} from '../../projectsApi'
import AgentsWorkbenchSection from '../AgentsWorkbenchSection.vue'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean }>()
const emit = defineEmits<{ 'open-share': []; promoted: [] }>()

const loading = ref(false)
const promoting = ref(false)
const togglingAuth = ref(false)
const error = ref('')
const authError = ref('')
const promotion = ref<ProjectPromotion | null>(null)
const releases = ref<ProjectRelease[]>([])
const authentication = ref<ProjectAuthentication | null>(null)
const copiedURL = ref(false)

let loadSerial = 0
let authSerial = 0
let copyTimer: ReturnType<typeof setTimeout> | undefined

const productionURL = computed(() => promotion.value?.production?.url || promotion.value?.production?.outputs?.url || '')
const latestRelease = computed(() => releases.value.find(r => r.live) || releases.value[0] || null)
const hasEdgeCapability = computed(() => promotion.value?.edgeAvailable === true || Boolean(promotion.value?.customDomain))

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

function releaseTone(rel: ProjectRelease): 'success' | 'warning' | 'muted' {
  if (rel.live || rel.status?.toLowerCase() === 'ready' || rel.status?.toLowerCase() === 'live') return 'success'
  if (rel.status?.toLowerCase() === 'failed' || rel.status?.toLowerCase() === 'error') return 'warning'
  return 'muted'
}

function releaseStatusLabel(rel: ProjectRelease): string {
  if (rel.live) return 'LIVE'
  return (rel.status || 'RELEASED').toUpperCase()
}

async function copyProductionURL(): Promise<void> {
  if (!productionURL.value || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(productionURL.value)
    copiedURL.value = true
    if (copyTimer) clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { copiedURL.value = false }, 1600)
    toast('ok', 'Production URL copied.')
  } catch {
    toast('error', 'Could not copy production URL.')
  }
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
    const [promoRes, relRes, authRes] = await Promise.allSettled([
      getPromotion(props.api.ctx, targetProject),
      listReleases(props.api.ctx, targetProject),
      getProjectAuthentication(props.api.ctx, targetProject),
    ])
    if (serial !== loadSerial || props.projectName !== targetProject) return
    if (promoRes.status === 'fulfilled') promotion.value = promoRes.value
    else error.value = promoRes.reason instanceof Error ? promoRes.reason.message : 'Publishing status unavailable.'
    if (relRes.status === 'fulfilled') releases.value = relRes.value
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

async function deployProduction(): Promise<void> {
  const targetProject = props.projectName
  if (!targetProject || promoting.value) return
  const commitSHA = latestRelease.value?.commitSHA || promotion.value?.commitSHA
  promoting.value = true
  try {
    const res = await promoteProject(props.api.ctx, targetProject, commitSHA)
    toast('ok', res.url ? `Deployed to ${res.url}` : 'Production deployment started.')
    if (props.projectName === targetProject) {
      emit('promoted')
      await load()
    }
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Production deployment failed.')
  } finally {
    promoting.value = false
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
  promotion.value = null
  releases.value = []
  authentication.value = null
  copiedURL.value = false
})

watch([() => props.projectName, () => props.active], ([name, active]) => {
  if (name && active) void load()
}, { immediate: true })

onBeforeUnmount(() => {
  if (copyTimer) clearTimeout(copyTimer)
})
</script>

<template>
  <AIWorkbenchPane title="Publishing" description="Promote this project to production and manage access.">
    <template #actions>
      <button
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="loading"
        aria-label="Refresh publishing status"
        @click="load"
      >
        <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ loading ? 'Refreshing…' : 'Refresh' }}</span>
      </button>
    </template>

    <InlineNotification
      v-if="error"
      tone="warning"
      title="Production promotion requires Infrastructure"
      :message="error"
      action-label="Retry"
      @action="load"
    />

    <template v-else>
      <AgentsWorkbenchSection
        title="Production deployment"
        :description="productionURL ? 'Serving live production traffic from the latest promoted release.' : 'Running in workspace dev preview until promoted to production.'"
      >
        <template #actions>
          <StatusBadge :status="productionURL ? 'LIVE' : 'DEV'" :tone="productionURL ? 'success' : 'warning'" />
        </template>

        <div v-if="productionURL" class="agents-publishing-url-row">
          <a :href="productionURL" target="_blank" rel="noopener noreferrer" class="agents-publish-url">
            <code>{{ productionURL }}</code>
            <ExternalLink :size="13" :stroke-width="1.75" aria-hidden="true" />
          </a>
          <button
            type="button"
            class="k-btn k-btn--ghost k-btn--sm"
            aria-label="Copy production URL"
            @click="copyProductionURL"
          >
            <Check v-if="copiedURL" :size="13" aria-hidden="true" />
            <Copy v-else :size="13" aria-hidden="true" />
            <span>{{ copiedURL ? 'Copied' : 'Copy' }}</span>
          </button>
        </div>

        <div class="agents-form-actions">
          <button type="button" class="k-btn k-btn--primary" :disabled="promoting" @click="deployProduction">
            <Loader2 v-if="promoting" class="k-spin" :size="14" aria-hidden="true" />
            <Rocket v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ promoting ? 'Deploying…' : productionURL ? 'Redeploy Production' : 'Deploy to Production' }}</span>
          </button>
          <button type="button" class="k-btn k-btn--ghost" @click="emit('open-share')">
            <Users :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>Share &amp; Access</span>
          </button>
        </div>
      </AgentsWorkbenchSection>

      <AgentsWorkbenchSection
        title="Releases"
        :description="`Promoted production snapshots for ${projectName}.`"
      >
        <div v-if="releases.length === 0" class="muted agents-empty-inline">
          No production releases deployed yet.
        </div>
        <ul v-else class="agents-release-list" role="list">
          <li v-for="rel in releases" :key="rel.id" class="agents-release-row">
            <div class="agents-release-row__main">
              <strong class="agents-release-row__title">{{ rel.version || rel.id }}</strong>
              <code v-if="rel.commitSHA">{{ rel.commitSHA.slice(0, 7) }}</code>
              <AITimestamp v-if="rel.createdAt" :value="rel.createdAt" />
            </div>
            <StatusBadge :status="releaseStatusLabel(rel)" :tone="releaseTone(rel)" />
          </li>
        </ul>
      </AgentsWorkbenchSection>
    </template>

      <AgentsWorkbenchSection
        title="Access &amp; custom domains"
        :description="`Authentication enforcement and edge hostname routing for ${projectName}.`"
      >
        <template #actions>
          <button type="button" class="k-btn k-btn--ghost" @click="emit('open-share')">Manage access</button>
        </template>

        <div class="agents-project-kv">
          <div class="agents-project-kv__row">
            <div>
              <strong>Railgrid Auth (SSO)</strong>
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

          <div v-if="hasEdgeCapability" class="agents-project-kv__row">
            <div>
              <strong>Custom domain &amp; Edge ingress</strong>
              <p class="muted agents-kv-sub">Serving custom edge hostname with TLS.</p>
            </div>
            <code>{{ promotion?.customDomain || 'Configured' }}</code>
          </div>
        </div>

        <InlineNotification
          v-if="!hasEdgeCapability"
          tone="info"
          title="Custom domains require Edges"
          message="Internal production deploys work without Edges. Enable the Edges capability to bind custom hostnames and public TLS."
        />
      </AgentsWorkbenchSection>
  </AIWorkbenchPane>
</template>
