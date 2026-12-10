<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ExternalLink, Loader2, Lock, RefreshCw, Rocket, Users } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import {
  getPromotion,
  listReleases,
  promoteProject,
  type ProjectPromotion,
  type ProjectRelease,
} from '../../projectsApi'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean }>()
const emit = defineEmits<{ 'open-share': []; promoted: [] }>()

const loading = ref(false)
const promoting = ref(false)
const error = ref('')
const promotion = ref<ProjectPromotion | null>(null)
const releases = ref<ProjectRelease[]>([])

const productionURL = computed(() => promotion.value?.production?.url || promotion.value?.production?.outputs?.url || '')
const latestRelease = computed(() => releases.value.find(r => r.live) || releases.value[0] || null)
const hasEdgeCapability = computed(() => promotion.value?.edgeAvailable === true || Boolean(promotion.value?.customDomain))

async function load(): Promise<void> {
  if (!props.projectName) return
  loading.value = true
  error.value = ''
  try {
    const [promoRes, relRes] = await Promise.allSettled([
      getPromotion(props.api.ctx, props.projectName),
      listReleases(props.api.ctx, props.projectName),
    ])
    if (promoRes.status === 'fulfilled') promotion.value = promoRes.value
    else error.value = promoRes.reason instanceof Error ? promoRes.reason.message : 'Publishing status unavailable.'
    if (relRes.status === 'fulfilled') releases.value = relRes.value
  } finally {
    loading.value = false
  }
}

async function deployProduction(): Promise<void> {
  if (promoting.value) return
  promoting.value = true
  try {
    const res = await promoteProject(props.api.ctx, props.projectName, latestRelease.value?.commitSHA || promotion.value?.commitSHA)
    toast('ok', res.url ? `Deployed to ${res.url}` : 'Production deployment started.')
    emit('promoted')
    await load()
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Production deployment failed.')
  } finally {
    promoting.value = false
  }
}

watch([() => props.projectName, () => props.active], ([name, active]) => {
  if (name && active) void load()
}, { immediate: true })
</script>

<template>
  <div class="agents-project-pane">
    <div class="agents-project-toolbar">
      <div class="agents-project-toolbar__url">
        <Rocket :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>Publishing &amp; Production</span>
      </div>
      <button type="button" class="k-icon-action" :disabled="loading" title="Refresh publishing status" aria-label="Refresh publishing status" @click="load">
        <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>

    <div class="agents-project-pane__scroll agents-project-cards">
      <InlineNotification
        v-if="error"
        tone="warning"
        title="Production promotion requires Infrastructure"
        :message="error"
        action-label="Retry"
        @action="load"
      />

      <section v-else class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Production Deployment</h3>
            <p class="muted">{{ productionURL ? 'Serving live production traffic from latest release.' : 'Running in workspace dev preview until promoted.' }}</p>
          </div>
          <StatusBadge :status="productionURL ? 'LIVE' : 'DEV'" :tone="productionURL ? 'success' : 'warning'" />
        </div>

        <a v-if="productionURL" :href="productionURL" target="_blank" rel="noopener noreferrer" class="agents-publish-url">
          <code>{{ productionURL }}</code>
          <ExternalLink :size="13" :stroke-width="1.75" aria-hidden="true" />
        </a>

        <div class="agents-publish-card__actions">
          <button type="button" class="k-btn k-btn--primary" :disabled="promoting" @click="deployProduction">
            <Loader2 v-if="promoting" class="k-spin" :size="14" aria-hidden="true" />
            <Rocket v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ promoting ? 'Deploying…' : productionURL ? 'Redeploy Production' : 'Deploy to Production' }}</span>
          </button>
          <button type="button" class="k-btn k-btn--secondary" @click="emit('open-share')">
            <Users :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>Share &amp; Access</span>
          </button>
        </div>
      </section>

      <section class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Railgrid Auth (SSO)</h3>
            <p class="muted">Require workspace sign-in before serving routes.</p>
          </div>
          <StatusBadge :status="promotion?.railgridAuth === false ? 'OFF' : 'ENABLED'" :tone="promotion?.railgridAuth === false ? 'muted' : 'success'" />
        </div>
      </section>

      <section v-if="hasEdgeCapability" class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Custom Domain &amp; Edge Ingress</h3>
            <p class="muted">Serving custom edge hostname with TLS.</p>
          </div>
          <StatusBadge status="READY" tone="success" />
        </div>
        <code class="agents-publish-url">{{ promotion?.customDomain }}</code>
      </section>

      <section v-else class="k-card agents-publish-card agents-publish-card--gate">
        <div class="agents-publish-card__gate-row">
          <Lock :size="15" :stroke-width="1.75" aria-hidden="true" />
          <div>
            <h3>Custom domains require Edges</h3>
            <p class="muted">Internal production deploys work without Edges. Enable the Edges capability to bind custom hostnames and public TLS.</p>
          </div>
        </div>
      </section>
    </div>
  </div>
</template>
