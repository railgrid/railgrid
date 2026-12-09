<script setup lang="ts">
// The workbench's Publishing tab: v1's production pane (the release
// pipeline, the release ready to deploy and its review, the deployment
// configuration form, technical details) on promotion, releases and
// promote. Who can open production is the Share dialog's (ProjectShare),
// which the pane opens.
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { AppWindow, Check, ExternalLink, Link2, Loader2, Lock, RefreshCw, Settings2, Users } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import AIWorkbenchSection from '@portal/agentkit/AIWorkbenchSection.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import AddonProductionPanel from '../AddonProductionPanel.vue'
import { api } from '../api'
import ProductionForm from '../ProductionForm.vue'
import ProductionSettingsLoadingShell from '../ProductionSettingsLoadingShell.vue'
import ReleasePipeline from '../ReleasePipeline.vue'
import CheckpointsStrip from '../components/CheckpointsStrip.vue'
import { errorText } from '../format'
import { productionFormValuesFromSchema, type ProductionFormValues } from '../productionForm'
import { productionConfigurationSummary, shortReleaseSHA } from '../productionPane'
import { productionOverviewFor, releasePipelineForV2 } from '../production'
import {
  PROMOTION_POLL_MAX_DELAY_MS,
  RELEASE_ARTIFACT_BACKGROUND_POLL_MS,
  advancePromotionPoll,
  beginPromotionPoll,
  promotionAcceptedFeedback,
  promotionPollDelay,
  promotionPollExhaustedFeedback,
  promotionReadyFeedback,
  releaseArtifactPollDelay,
  releaseArtifactWaitPhase,
  type PromotionFeedback,
  type PromotionPollState,
} from '../promotionState'
import { newestDeployableRelease, releaseHasPromotionEvidence } from '../releaseSelection'
import type { Project, ProjectPromotionReadiness, ProjectRelease, RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext; project: Project }>()
const emit = defineEmits<{ 'open-settings': []; 'open-tab': [tab: string]; 'open-share': [] }>()
const checkpointsKey = ref(0)

function remediate(checkpoint: { key: string; remediation?: { tool?: string } }) {
  const key = `${checkpoint.key} ${checkpoint.remediation?.tool ?? ''}`.toLowerCase()
  if (key.includes('repo') || key.includes('git') || key.includes('template')) emit('open-settings')
  else if (key.includes('preview') || key.includes('develop')) emit('open-tab', 'preview')
  else if (key.includes('commit') || key.includes('history')) emit('open-tab', 'history')
  else void refreshProduction()
}

const promotion = ref<ProjectPromotionReadiness | null>(null)
const promotionLoading = ref(false)
const promotionError = ref<string | null>(null)
const promotionBusy = ref(false)
const promotionFeedback = ref<PromotionFeedback | null>(null)
const promotionValues = ref<ProductionFormValues>({})
const promotionValuesDirty = ref(false)
const productionFormValid = ref(true)
const productionSettingsOpen = ref(false)
const productionTechnicalOpen = ref(false)
const releases = ref<ProjectRelease[]>([])
const releaseLoadState = ref<'idle' | 'loading' | 'ready' | 'error'>('idle')
const releaseLoadError = ref<string | null>(null)
const refreshBusy = ref(false)
const releaseTakingLonger = ref(false)
const releaseArtifactNeedsAttention = ref(false)
const productionDeployReviewRelease = ref<ProjectRelease | null>(null)
const productionDeployButtonRef = ref<HTMLButtonElement | null>(null)
const productionDeployConfirmRef = ref<HTMLButtonElement | null>(null)
let promotionSerial = 0
let releaseSerial = 0
let pollTimer: number | undefined
let pollState: PromotionPollState | null = null
let lastTarget: PromotionPollState | null = null
let transitionStartedAt = 0
let artifactWaitStartedAt = 0
let unmounted = false

const releasePipeline = computed(() => releasePipelineForV2(promotion.value, {
  artifactNeedsAttention: releaseArtifactNeedsAttention.value,
  statusError: promotion.value ? promotionError.value : null,
}))
const productionBinding = computed(() => promotion.value?.production ?? null)
const productionURL = computed(() => {
  const binding = productionBinding.value
  return binding?.url || binding?.outputs?.url || ''
})
const productionOverview = computed(() => productionOverviewFor(promotion.value, releasePipeline.value, { loading: promotionLoading.value, error: promotionError.value }))
const latestDeployableRelease = computed(() => newestDeployableRelease(releases.value))
const currentProductionRelease = computed(() => releases.value.find((release) => release.live && releaseHasPromotionEvidence(release)) ?? null)
const productionReleaseReadyForDeploy = computed(() => {
  const release = latestDeployableRelease.value
  return Boolean(release && (!productionBinding.value || !release.live))
})
const productionReleaseSHA = computed(() => shortReleaseSHA(latestDeployableRelease.value?.commitSHA || releasePipeline.value.commitSHA))
const productionDeployReviewSHA = computed(() => shortReleaseSHA(productionDeployReviewRelease.value?.commitSHA))
const savedProductionSettingsSummary = computed(() => {
  const readiness = promotion.value
  if (!readiness) return 'Configuration unavailable'
  const values = readiness.productionSchema ? valuesFromReadiness(readiness) : readiness.productionValues
  return values ? productionConfigurationSummary(values) : 'Configuration unavailable'
})
const productionSettingsSummary = computed(() => productionBinding.value || !promotion.value?.productionSchema
  ? savedProductionSettingsSummary.value
  : productionConfigurationSummary(promotionValues.value))
const productionConfigurationDisclosureSummary = computed(() => promotionValuesDirty.value
  ? `${savedProductionSettingsSummary.value} · unsaved changes`
  : savedProductionSettingsSummary.value)
const productionRolloutFailed = computed(() => releasePipeline.value.steps.some((step) => step.key === 'deploy' && step.state === 'error'))
const productionRolloutSummary = computed(() => {
  if (promotionError.value) return 'Rollout status unavailable'
  const { requestedRevision, observedRevision } = releasePipeline.value
  if (productionRolloutFailed.value) return 'Production rollout failed'
  if (requestedRevision && requestedRevision !== observedRevision) return 'Rollout requested · awaiting observation'
  return observedRevision ? `Observed rollout ${observedRevision}` : 'No rollout observed'
})

function canPromoteRelease(release: ProjectRelease | null): boolean {
  return Boolean(
    releaseHasPromotionEvidence(release) &&
    promotion.value &&
    !promotionError.value &&
    !promotionBusy.value &&
    // An add-on project is promoted by a workspace admin only.
    (promotion.value.addon?.mayPromote ?? true) &&
    (productionBinding.value || productionFormValid.value),
  )
}
const canPromoteLatestRelease = computed(() => canPromoteRelease(latestDeployableRelease.value))
const currentBuildActionDisabledReason = computed(() => {
  if (promotionBusy.value) return 'A production deployment is already in progress.'
  if (promotionError.value) return 'Production status is unavailable. Check again before deploying.'
  if (!latestDeployableRelease.value) {
    if (releaseLoadState.value === 'loading' && releases.value.length === 0) return 'Loading releases before enabling deployment.'
    if (releaseLoadError.value) return 'Build evidence is unavailable. Refresh publishing status to retry.'
    return 'No complete image is available for every component yet.'
  }
  if (!promotion.value) return promotionLoading.value ? 'Loading production status before enabling deployment.' : 'Production status is unavailable. Refresh to retry.'
  if (promotion.value.addon && !promotion.value.addon.mayPromote) return promotion.value.addon.refusal || 'Only an admin of this workspace may promote an add-on project.'
  if (!productionBinding.value && !productionFormValid.value) return 'Fix the highlighted production settings before deploying.'
  return ''
})
const canRedeployCurrentProduction = computed(() => Boolean(
  productionBinding.value && currentProductionRelease.value && promotion.value && !promotionError.value && !promotionBusy.value && (promotion.value.addon?.mayPromote ?? true) && productionFormValid.value,
))
const productionSettingsActionDisabledReason = computed(() => {
  if (!productionBinding.value) return 'Deploy to production before saving deployment configuration.'
  if (promotionError.value) return 'Production status is unavailable. Check again before redeploying.'
  if (promotion.value?.addon && !promotion.value.addon.mayPromote) return promotion.value.addon.refusal || 'Only an admin of this workspace may promote an add-on project.'
  if (!currentProductionRelease.value) return 'The current production release is unavailable. Refresh Publishing to retry.'
  if (!productionFormValid.value) return 'Fix the highlighted deployment configuration before redeploying.'
  return ''
})

watch(productionFormValid, (valid) => { if (!valid) productionSettingsOpen.value = true })

function valuesFromReadiness(readiness: ProjectPromotionReadiness): ProductionFormValues {
  const imageInputs = (readiness.build.components ?? []).map((component) => component.imageInput).filter(Boolean)
  return productionFormValuesFromSchema(readiness.productionSchema, readiness.productionValues, imageInputs)
}

function updateProductionForm(values: ProductionFormValues) {
  promotionValues.value = values
  promotionValuesDirty.value = true
}

function observation(readiness: ProjectPromotionReadiness) {
  return { instance: readiness.instance, phase: readiness.production?.phase, rolloutRevision: readiness.observedRolloutRevision }
}

async function loadPromotionStatus(scheduleNext: boolean) {
  const name = props.project.name
  const serial = ++promotionSerial
  const pollAtStart = pollState
  if (promotion.value === null) {
    promotionLoading.value = true
    promotionError.value = null
  }
  try {
    const readiness = await api.getPromotion(props.ctx, name)
    if (serial !== promotionSerial || unmounted || name !== props.project.name) return
    promotion.value = readiness
    if (!promotionValuesDirty.value) promotionValues.value = valuesFromReadiness(readiness)
    const observed = observation(readiness)
    if (productionRolloutFailed.value) {
      promotionFeedback.value = null
      pollState = null
    } else if (pollAtStart && pollState === pollAtStart) {
      const progress = advancePromotionPoll(pollAtStart, observed)
      lastTarget = progress.state
      if (progress.matched) promotionFeedback.value = promotionReadyFeedback(progress.state, observed)
      else if (progress.done) promotionFeedback.value = promotionPollExhaustedFeedback(progress.state, observed)
      pollState = progress.done ? null : progress.state
    }
    promotionError.value = null
  } catch (e) {
    if (serial !== promotionSerial || unmounted) return
    promotionFeedback.value = null
    promotionError.value = errorText(e, 'Production status is unavailable. Refresh to retry.')
    if (pollAtStart && pollState === pollAtStart) {
      const progress = advancePromotionPoll(pollAtStart, null)
      lastTarget = progress.state
      pollState = progress.done ? null : progress.state
    }
  }
  if (serial !== promotionSerial) return
  promotionLoading.value = false
  if (scheduleNext) schedulePoll()
}

async function loadReleases() {
  const name = props.project.name
  const serial = ++releaseSerial
  const hasContent = releaseLoadState.value === 'ready' || releases.value.length > 0
  if (!hasContent) releaseLoadState.value = 'loading'
  releaseLoadError.value = null
  try {
    const next = await api.listReleases(props.ctx, name)
    if (serial !== releaseSerial || unmounted) return
    releases.value = next
    releaseLoadState.value = 'ready'
  } catch (e) {
    if (serial !== releaseSerial || unmounted) return
    releaseLoadError.value = errorText(e, 'Release history is unavailable. Refresh to retry.')
    releaseLoadState.value = hasContent ? 'ready' : 'error'
  }
}

function clearPoll() {
  window.clearTimeout(pollTimer)
  pollTimer = undefined
}

async function pollPromotionAndReleases() {
  await Promise.allSettled([loadPromotionStatus(false), loadReleases()])
  if (!unmounted) schedulePoll()
}

// schedulePoll is v1's: a deploy just requested is polled until observed, a
// failed read retried quietly, an image still being verified and any other
// transition polled on a growing delay.
function schedulePoll() {
  clearPoll()
  if (unmounted) return
  if (pollState && pollState.attempts < pollState.maxAttempts) {
    pollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, promotionPollDelay(pollState.attempts))
    return
  }
  if (promotionError.value && promotion.value) {
    transitionStartedAt = 0
    releaseTakingLonger.value = false
    releaseArtifactNeedsAttention.value = false
    pollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, RELEASE_ARTIFACT_BACKGROUND_POLL_MS)
    return
  }
  if (releasePipeline.value.artifactLag) {
    transitionStartedAt = 0
    if (!artifactWaitStartedAt) artifactWaitStartedAt = Date.now()
    const phase = releaseArtifactWaitPhase(Date.now() - artifactWaitStartedAt)
    releaseTakingLonger.value = phase !== 'waiting'
    releaseArtifactNeedsAttention.value = phase === 'attention'
    pollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, releaseArtifactPollDelay(phase))
    return
  }
  artifactWaitStartedAt = 0
  releaseArtifactNeedsAttention.value = false
  if (releasePipeline.value.transitional) {
    if (!transitionStartedAt) transitionStartedAt = Date.now()
    releaseTakingLonger.value = Date.now() - transitionStartedAt >= 2 * 60 * 1000
    pollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, releaseTakingLonger.value ? PROMOTION_POLL_MAX_DELAY_MS : promotionPollDelay(0))
  } else {
    transitionStartedAt = 0
    releaseTakingLonger.value = false
  }
}

async function refreshProduction() {
  if (refreshBusy.value || promotionBusy.value) return
  refreshBusy.value = true
  try {
    checkpointsKey.value += 1
    await Promise.allSettled([loadPromotionStatus(true), loadReleases()])
  } finally {
    refreshBusy.value = false
  }
}

async function promoteToProd(applyProductionValues = false, requestedRelease: ProjectRelease | null = null) {
  const name = props.project.name
  const release = requestedRelease ?? latestDeployableRelease.value
  if (!releaseHasPromotionEvidence(release) || !canPromoteRelease(release)) return
  const commitSHA = release.commitSHA.trim()
  const releaseID = release.releaseID?.trim() ?? ''
  if (!commitSHA || !releaseID) return
  promotionFeedback.value = null
  promotionError.value = null
  pollState = null
  lastTarget = null
  clearPoll()
  promotionSerial += 1
  const includeValues = applyProductionValues || !productionBinding.value
  const values = includeValues && Object.keys(promotionValues.value).length > 0 ? promotionValues.value : undefined
  promotionBusy.value = true
  try {
    const result = await api.promoteProject(props.ctx, name, values, commitSHA, releaseID)
    if (unmounted || name !== props.project.name) return
    if (promotion.value && result.rolloutRevision) promotion.value = { ...promotion.value, requestedRolloutRevision: result.rolloutRevision }
    if (includeValues) promotionValuesDirty.value = false
    lastTarget = beginPromotionPoll(result)
    pollState = lastTarget
    promotionFeedback.value = promotionAcceptedFeedback(result)
    await Promise.allSettled([loadPromotionStatus(true), loadReleases()])
  } catch (e) {
    if (unmounted || name !== props.project.name) return
    promotionFeedback.value = null
    promotionError.value = errorText(e)
  } finally {
    promotionBusy.value = false
  }
}

function openProductionDeployReview(release: ProjectRelease | null) {
  if (!release || !canPromoteRelease(release)) return
  productionDeployReviewRelease.value = release
  void nextTick(() => productionDeployConfirmRef.value?.focus())
}

function closeProductionDeployReview() {
  productionDeployReviewRelease.value = null
  void nextTick(() => productionDeployButtonRef.value?.focus())
}

async function confirmProductionDeploy() {
  const release = productionDeployReviewRelease.value
  if (!release || !canPromoteRelease(release)) return
  productionDeployReviewRelease.value = null
  await promoteToProd(false, release)
}

function redeployCurrentProduction() {
  if (!promotionValuesDirty.value || !canRedeployCurrentProduction.value) return
  void promoteToProd(true, currentProductionRelease.value)
}

watch([() => props.project.name, () => props.project.uid] as const, () => {
  clearPoll()
  promotion.value = null
  releases.value = []
  releaseLoadState.value = 'idle'
  promotionValuesDirty.value = false
  pollState = null
  lastTarget = null
  void Promise.allSettled([loadPromotionStatus(true), loadReleases()])
}, { immediate: true })

onBeforeUnmount(() => {
  unmounted = true
  clearPoll()
})

void lastTarget
</script>

<template>
  <AIWorkbenchPane title="Publishing" description="Deploy your app to production." tabindex="-1" aria-label="Publishing" class="outline-none">
    <template #actions>
      <button type="button" aria-label="Refresh production status" class="k-btn k-btn--ghost" :disabled="promotionBusy || refreshBusy" @click="refreshProduction">
        <Loader2 v-if="promotionBusy || refreshBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
        <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        {{ refreshBusy ? 'Refreshing…' : 'Refresh' }}
      </button>
    </template>
    <CheckpointsStrip :ctx="ctx" :project="project" :refresh-key="checkpointsKey" @remediate="remediate" />
    <AIWorkbenchSection
      title="Production"
      :description="!project.repository?.ref
        ? 'Build and preview without Git. Production publishing requires a connected repository, a Git commit, and a successful build.'
        : !promotion || promotionError ? productionOverview.description : undefined"
      :aria-busy="promotionLoading && !promotion"
    >
      <template #actions>
        <StatusBadge :status="productionOverview.label" :tone="productionOverview.tone" />
      </template>
      <button v-if="!project.repository?.ref" type="button" class="k-btn k-btn--primary justify-self-start" @click="emit('open-settings')">Connect Git</button>

      <ProductionSettingsLoadingShell v-if="promotionLoading && !promotion" />
      <template v-else-if="promotion">
        <ReleasePipeline
          :pipeline="releasePipeline"
          :hide-summary="releasePipeline.state === 'ready' && productionReleaseReadyForDeploy"
          :taking-longer="releaseTakingLonger"
          :needs-attention="releaseArtifactNeedsAttention"
          :refreshing="refreshBusy"
          @refresh="refreshProduction"
        />

        <AddonProductionPanel
          v-if="promotion.addon"
          :ctx="ctx"
          :addon="promotion.addon"
          :instance="promotion.instance"
          :production="productionBinding"
        />

        <section
          v-if="latestDeployableRelease && (!productionBinding || !latestDeployableRelease.live)"
          class="publishing-release grid gap-x-6 gap-y-4 border-y border-border-subtle py-5"
          :class="{ 'publishing-release--reviewing': productionDeployReviewRelease }"
          aria-label="Release ready for production"
        >
          <div class="min-w-0">
            <h4 class="text-[18px] font-semibold leading-6 text-text-primary" aria-live="polite">
              {{ productionBinding ? 'Ready to update production to' : 'Ready to deploy' }}
              <code class="font-mono text-[16px] font-medium text-text-primary">{{ productionReleaseSHA }}</code>
            </h4>
            <div class="mt-1 flex items-center gap-2 text-[12px] font-semibold text-success">
              <Check class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
              Verified release
            </div>
            <p class="mt-2 max-w-xl text-[13px] leading-5 text-text-secondary">
              {{ productionBinding
                ? 'Current production stays online until this exact release is observed.'
                : 'Every component image is available. Your development instance keeps running.' }}
            </p>
            <div class="mt-4 divide-y divide-border-subtle border-y border-border-subtle" aria-label="Verified component images">
              <div v-for="component in latestDeployableRelease.components ?? []" :key="component.name" class="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1 py-2.5 text-[12px]">
                <span class="min-w-0 wrap-anywhere font-medium text-text-primary">{{ component.name }}</span>
                <span class="inline-flex shrink-0 items-center gap-1.5 text-success"><Check class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />Image verified</span>
              </div>
              <div v-if="!(latestDeployableRelease.components?.length)" class="flex items-center justify-between gap-3 py-2.5 text-[12px]">
                <span class="text-text-secondary">Component images</span>
                <span class="font-mono text-success">{{ releasePipeline.builtCount }} of {{ releasePipeline.totalCount }} verified</span>
              </div>
            </div>
          </div>
          <aside class="publishing-release__consequences min-w-0 border-t border-border-subtle pt-4" aria-label="Deployment consequences">
            <h4 class="text-[11px] font-semibold uppercase tracking-wide text-text-secondary">What will happen</h4>
            <dl class="mt-3 divide-y divide-border-subtle">
              <div class="py-3 first:pt-0">
                <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><Settings2 class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Production runtime</dt>
                <dd class="mt-1 text-[12px] leading-4 text-text-secondary">{{ productionSettingsSummary }}</dd>
              </div>
              <div class="py-3">
                <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><Lock class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Access</dt>
                <dd class="mt-1 text-[12px] leading-4 text-text-secondary">A first deployment opens to workspace members only. <button type="button" class="k-btn k-btn--text p-0 text-[12px] font-medium" @click="emit('open-share')">Manage sharing</button> to choose who else can open it.</dd>
              </div>
              <div v-if="promotion.addon" class="py-3">
                <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><Users class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Production add-on</dt>
                <dd class="mt-1 text-[12px] leading-4 text-text-secondary">{{ promotion.addon.request
                  ? `${promotion.addon.displayName} rolls to this release. Workspaces that bind it keep it; members see changed pages once their admin approves them.`
                  : `Asks, as you, for the production add-on ${promotion.addon.displayName}, offered to the organization's workspaces once its server runs.` }}</dd>
              </div>
              <div class="py-3 pb-0">
                <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><AppWindow class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Development</dt>
                <dd class="mt-1 text-[12px] leading-4 text-text-secondary">Your preview and workspace keep running unchanged.</dd>
              </div>
            </dl>
          </aside>
          <div v-show="!productionDeployReviewRelease" class="min-w-0">
            <div class="flex flex-wrap items-center gap-3">
              <button ref="productionDeployButtonRef" type="button" class="k-btn k-btn--primary" :disabled="!canPromoteLatestRelease" @click="openProductionDeployReview(latestDeployableRelease)">
                <Loader2 v-if="promotionBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                {{ promotionBusy ? 'Deploying…' : `Deploy ${productionReleaseSHA}` }}
              </button>
              <span class="text-[12px] text-text-secondary">{{ productionBinding ? 'Production update' : 'First production deployment' }}</span>
            </div>
            <p v-if="currentBuildActionDisabledReason" class="mt-2 text-[12px] leading-5 text-text-secondary" role="status">{{ currentBuildActionDisabledReason }}</p>
          </div>
        </section>

        <section v-if="productionDeployReviewRelease" class="grid gap-4 rounded-lg border border-accent/35 bg-accent-subtle p-4" aria-labelledby="production-deploy-review-title">
          <div>
            <h4 id="production-deploy-review-title" class="text-[15px] font-semibold text-text-primary">Deploy this release to production?</h4>
            <p class="mt-1 text-[12px] leading-5 text-text-secondary">
              {{ productionBinding
                ? 'This updates production after the new rollout is observed. Current production remains online during convergence.'
                : 'This creates the production runtime. Development remains online.' }}
            </p>
          </div>
          <dl class="publishing-review-facts grid gap-x-5 gap-y-3 border-y border-border-subtle py-3">
            <div class="min-w-0"><dt class="text-[11px] font-semibold text-text-secondary">Release</dt><dd :title="productionDeployReviewRelease.commitSHA" class="mt-1 font-mono text-[12px] font-medium text-text-primary">{{ productionDeployReviewSHA }}</dd></div>
            <div class="min-w-0"><dt class="text-[11px] font-semibold text-text-secondary">Runtime</dt><dd class="mt-1 text-[12px] font-medium text-text-primary">{{ productionSettingsSummary }}</dd></div>
            <div class="min-w-0"><dt class="text-[11px] font-semibold text-text-secondary">Access</dt><dd class="mt-1 text-[12px] font-medium text-text-primary">{{ productionBinding ? 'Sharing unchanged' : 'Workspace members only' }}</dd></div>
          </dl>
          <p v-if="!canPromoteRelease(productionDeployReviewRelease) && currentBuildActionDisabledReason" class="text-[12px] leading-5 text-text-secondary" role="status">{{ currentBuildActionDisabledReason }}</p>
          <div class="flex flex-wrap justify-end gap-2">
            <button type="button" class="k-btn k-btn--ghost" @click="closeProductionDeployReview">Cancel</button>
            <button ref="productionDeployConfirmRef" type="button" class="k-btn k-btn--primary" :disabled="!canPromoteRelease(productionDeployReviewRelease)" @click="confirmProductionDeploy">Deploy release</button>
          </div>
        </section>

        <p v-if="!latestDeployableRelease && currentBuildActionDisabledReason" class="border-t border-border-subtle pt-3 text-[12px] leading-5 text-text-secondary" role="status">{{ currentBuildActionDisabledReason }}</p>

        <div v-if="productionURL && ((productionBinding?.phase ?? '').toLowerCase() === 'ready' || releasePipeline.state === 'production_ready')" class="grid gap-3 border-t border-border-subtle pt-4">
          <div class="flex min-w-0 items-center gap-2">
            <Link2 class="h-4 w-4 shrink-0 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
            <a :href="productionURL" target="_blank" rel="noopener noreferrer" class="app-studio-touch-target inline-flex min-w-0 items-center truncate font-mono text-[13px] font-medium text-accent hover:underline">{{ productionURL }}</a>
          </div>
          <div class="flex flex-wrap justify-end gap-2">
            <button type="button" class="k-btn k-btn--ghost" @click="emit('open-share')"><Users class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Manage sharing</button>
            <a :href="productionURL" target="_blank" rel="noopener noreferrer" class="k-btn k-btn--ghost no-underline"><ExternalLink class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Open app</a>
          </div>
        </div>
        <div v-if="promotionFeedback" role="status" aria-live="polite" class="wrap-anywhere text-[12px] leading-5" :class="promotionFeedback.tone === 'success' ? 'text-success' : 'text-warning'">{{ promotionFeedback.message }}</div>
      </template>
      <div v-else class="flex min-h-[190px] flex-col items-start justify-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-4 text-[12px] text-danger" role="alert">
        <div>{{ promotionError || 'Production status is unavailable. Refresh to retry.' }}</div>
        <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadPromotionStatus(true)">Retry</button>
      </div>
    </AIWorkbenchSection>

    <AIWorkbenchSection
      v-if="!promotionLoading || promotion"
      v-model:open="productionSettingsOpen"
      title="Deployment configuration"
      description="Choose how the production app runs."
      :summary="productionConfigurationDisclosureSummary"
      disclosure
    >
      <div v-if="currentProductionRelease" class="flex flex-wrap items-center gap-x-2 gap-y-1 border-y border-border-subtle py-2 text-[11px] text-text-secondary" aria-label="Current production release">
        <span class="font-semibold uppercase tracking-wide">Current production release</span>
        <code class="font-mono text-text-primary">{{ shortReleaseSHA(currentProductionRelease.commitSHA) }}</code>
      </div>
      <ProductionForm
        v-if="promotion"
        :schema="promotion?.productionSchema ?? null"
        :values="promotionValues"
        :image-inputs="(promotion?.build.components ?? []).map(component => component.imageInput).filter(Boolean)"
        :disabled="promotionBusy || !promotion?.productionSchema"
        :immutable-paths="promotion?.immutableProductionInputs ?? []"
        :existing-production="Boolean(productionBinding)"
        @update:values="updateProductionForm"
        @validity="productionFormValid = $event"
      />
      <div v-if="promotion" class="flex flex-wrap items-center justify-between gap-3 border-t border-border-subtle pt-3">
        <p class="text-[12px] leading-5 text-text-secondary">{{ productionBinding ? 'Saving configuration redeploys the current release.' : 'These values will be reviewed and applied with the first deployment.' }}</p>
        <button v-if="productionBinding" type="button" class="k-btn k-btn--ghost" :disabled="promotionBusy || !promotionValuesDirty || !canRedeployCurrentProduction" @click="redeployCurrentProduction">
          <Loader2 v-if="promotionBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
          {{ promotionBusy ? 'Redeploying…' : 'Save configuration and redeploy' }}
        </button>
      </div>
      <p v-if="promotion && promotionValuesDirty && productionBinding && !canRedeployCurrentProduction" class="text-[12px] leading-5 text-text-secondary" role="status">{{ productionSettingsActionDisabledReason }}</p>
      <div v-if="!promotion" class="flex min-h-[180px] flex-col items-start justify-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert">
        <div>Production configuration is unavailable. Refresh to retry.</div>
        <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadPromotionStatus(true)">Retry</button>
      </div>
    </AIWorkbenchSection>

    <AIWorkbenchSection v-model:open="productionTechnicalOpen" title="Technical details" :summary="productionRolloutSummary" disclosure>
      <dl class="grid gap-2 text-[12px]">
        <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Requested rollout</dt><dd class="wrap-anywhere font-mono">{{ releasePipeline.requestedRevision || 'Not requested' }}</dd></div>
        <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Observed rollout</dt><dd class="wrap-anywhere font-mono">{{ releasePipeline.observedRevision || 'Not observed' }}</dd></div>
        <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Production instance</dt><dd class="wrap-anywhere font-mono">{{ promotion?.instance || 'Not created' }}</dd></div>
        <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Template</dt><dd class="wrap-anywhere font-mono">{{ promotion?.template || project.template || 'Not selected' }}</dd></div>
      </dl>
      <div v-if="productionBinding" class="grid min-w-0 gap-2">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-text-muted">Production binding</div>
          <span class="min-w-0 wrap-anywhere font-mono text-[11px] text-text-muted">Revision {{ promotion?.observedRolloutRevision || 'not observed' }}</span>
        </div>
        <pre class="max-h-56 min-w-0 overflow-auto rounded-lg border border-border-subtle bg-surface-overlay p-2.5 font-mono text-[12px] leading-5 text-text-secondary">{{ JSON.stringify(productionBinding, null, 2) }}</pre>
      </div>
      <div v-if="releases.length" class="grid gap-2">
        <div class="text-[11px] font-semibold uppercase tracking-wide text-text-muted">Releases</div>
        <ul class="divide-y divide-border-subtle rounded-md border border-border-subtle text-[12px]" aria-label="Releases">
          <li v-for="release in releases" :key="release.releaseID || release.commitSHA || release.name" class="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
            <span class="min-w-0">
              <code class="font-mono text-text-primary">{{ shortReleaseSHA(release.commitSHA) || release.name }}</code>
              <span v-if="release.message" class="ml-2 text-text-secondary">{{ release.message }}</span>
            </span>
            <span class="flex shrink-0 items-center gap-2">
              <StatusBadge v-if="release.live" status="Live" tone="success" />
              <StatusBadge :status="release.deployable ? 'Deployable' : release.phase || 'Building'" :tone="release.deployable ? 'success' : 'muted'" />
            </span>
          </li>
        </ul>
      </div>
      <p v-if="releaseLoadError" class="text-[12px] text-danger" role="alert">{{ releaseLoadError }}</p>
    </AIWorkbenchSection>
    <p class="text-[12px] leading-5 text-text-muted">Your development instance keeps running while production is deployed.</p>
  </AIWorkbenchPane>
</template>

<style scoped>
@container ai-workbench-pane (min-width: 36rem) {
  .publishing-review-facts { grid-template-columns: minmax(0, 1fr) minmax(0, 2fr) minmax(0, 1fr); }
}

@container ai-workbench-pane (min-width: 28rem) {
  .publishing-technical-row { grid-template-columns: 9.375rem minmax(0, 1fr); }
}

@container ai-workbench-pane (min-width: 42rem) {
  .publishing-release { grid-template-columns: minmax(0, 1fr) minmax(0, 15rem); }
  .publishing-release__consequences {
    grid-area: 1 / 2 / span 2;
    border-block-start-width: 0;
    border-inline-start: 1px solid var(--color-border-subtle);
    padding-block-start: 0;
    padding-inline-start: 16px;
  }
  .publishing-release--reviewing .publishing-release__consequences { grid-row-end: auto; }
}
</style>
