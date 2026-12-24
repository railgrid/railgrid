<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ExternalLink, Layers, Loader2, Monitor, RefreshCw, Smartphone, Sparkles } from 'lucide-vue-next'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import type { ApiClient } from '../../api'
import {
  authorizeDevelopmentPreview,
  getDevelopmentProcesses,
  getProjectView,
  listDevelopmentTemplates,
  requestDevelopmentAddon,
  setProjectTemplate,
  type DevelopmentProcess,
  type DevelopmentTemplate,
  type ProjectView,
} from '../../projectsApi'
import { developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon } from './addonPreview'
import ProjectAddonCard from './ProjectAddonCard.vue'

const props = defineProps<{
  api: ApiClient
  projectName: string
  active?: boolean
  refreshTick?: number
  hideToolbar?: boolean
}>()
const emit = defineEmits<{
  'open-tab': [tab: string]
  'template-changed': [templateName: string]
  status: [info: { previewURL: string; loading: boolean; ready: boolean; latestSHA: string }]
}>()

const AUTH_RETRY_MS = 2_000
const AUTH_RETRY_MAX_MS = 15_000
const MAX_AUTH_RETRY_ATTEMPTS = 6

const loading = ref(false)
const authorizing = ref(false)
const requesting = ref(false)
const error = ref('')
const requestError = ref('')
const previewURL = ref('')
const readinessMessage = ref('')
const projectView = ref<ProjectView | null>(null)
const viewport = ref<'desktop' | 'mobile'>('desktop')
const frameKey = ref(0)
const templates = ref<DevelopmentTemplate[]>([])
const templatesLoading = ref(false)
const templatesLoadError = ref('')
const templateActionError = ref('')
const selectedTemplate = ref('')
const applyingTemplate = ref(false)
const detectingTemplate = ref(false)
const templateMissingFromError = ref(false)

let authSerial = 0
let requestSeq = 0
let templateSeq = 0
let templateActionSeq = 0
let authRetryDelay = AUTH_RETRY_MS
let authRetryAttempts = 0
let authRetryTimer: ReturnType<typeof setTimeout> | undefined
let unmounted = false

const latestSHA = computed(() => projectView.value?.repository?.commits?.[0]?.commitSHA?.slice(0, 7) || '')
const developmentAddon = computed(() => projectView.value?.developmentAddon ?? null)
const isAddonProject = computed(() => Boolean(developmentAddon.value))
const addonBound = computed(() => isAddonBound(developmentAddon.value))
const addonTarget = computed(() => developmentAddonTarget(developmentAddon.value))
const addonHref = computed(() => addonTargetHref(props.api.ctx, addonTarget.value))
const needsTemplate = computed(() =>
  !isAddonProject.value && (
    templateMissingFromError.value
    || Boolean(projectView.value && !projectView.value.template?.trim())
  ),
)
function templateSortRank(tmpl: DevelopmentTemplate): number {
  if (tmpl.name === 'simple-webapp') return 0
  if (!tmpl.name.startsWith('addon') && tmpl.browserPreview) return 1
  if (!tmpl.name.startsWith('addon')) return 2
  return 3
}
const orderedTemplates = computed(() =>
  [...templates.value].sort((a, b) => {
    const rankDiff = templateSortRank(a) - templateSortRank(b)
    return rankDiff !== 0 ? rankDiff : a.name.localeCompare(b.name)
  }),
)
const setupBlocker = computed(() => {
  const line = projectView.value?.setup?.line?.trim() || ''
  if (!line) return ''
  return /(?:without a runtime cluster|\b50[23]\b|failed|forbidden|error|unavailable)/i.test(line) ? line : ''
})

function isNoTemplateMessage(msg: string): boolean {
  return /no development template/i.test(msg)
}

function isTerminalAuthError(err: unknown): boolean {
  const status = (err as { status?: number } | null)?.status
  if (status === 400 || status === 403 || status === 404) return true
  const msg = err instanceof Error ? err.message : ''
  return /\b(?:400|403|404)\b/.test(msg)
}

function pickSuggestedTemplate(list: readonly DevelopmentTemplate[]): string {
  return list.find(t => t.name === 'simple-webapp')?.name
    ?? list.find(t => !t.name.startsWith('addon') && t.browserPreview)?.name
    ?? list[0]?.name
    ?? ''
}

function templateCapabilitySummary(tmpl: DevelopmentTemplate): string[] {
  const chips: string[] = []
  const compute = new Set(tmpl.provides?.compute ?? [])
  const persistence = new Set(tmpl.provides?.persistence ?? [])
  if (tmpl.browserPreview) chips.push('Preview')
  if (compute.has('BackendTier')) chips.push('API')
  if (persistence.has('RelationalDatabase')) chips.push('Postgres')
  if (compute.has('AddonServer')) chips.push('Add-on')
  return chips
}

async function ensureTemplatesLoaded(force = false): Promise<void> {
  if (!force && (templates.value.length > 0 || templatesLoading.value)) return
  const seq = ++templateSeq
  const name = props.projectName
  const cluster = props.api.cluster
  templatesLoading.value = true
  templatesLoadError.value = ''
  try {
    const list = await listDevelopmentTemplates(props.api.ctx)
    if (seq !== templateSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templates.value = list
    if (!selectedTemplate.value || !list.some(t => t.name === selectedTemplate.value)) {
      selectedTemplate.value = pickSuggestedTemplate(list)
    }
  } catch (err) {
    if (seq !== templateSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templatesLoadError.value = err instanceof Error ? err.message : 'Could not load development templates.'
  } finally {
    if (seq === templateSeq) templatesLoading.value = false
  }
}

async function applyTemplate(): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  const chosen = selectedTemplate.value.trim()
  if (!name || !chosen || applyingTemplate.value || detectingTemplate.value) return
  const seq = ++templateActionSeq
  applyingTemplate.value = true
  templateActionError.value = ''
  try {
    const res = await setProjectTemplate(props.api.ctx, name, { template: chosen })
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    const applied = res.template || chosen
    templateMissingFromError.value = false
    projectView.value = projectView.value
      ? { ...projectView.value, template: applied }
      : { name, displayName: name, createdAt: '', template: applied }
    const prevTick = props.refreshTick
    emit('template-changed', applied)
    await nextTick()
    if (seq === templateActionSeq && !unmounted && props.projectName === name && props.api.cluster === cluster && props.refreshTick === prevTick) {
      await refresh({ resetBackoff: true })
    }
  } catch (err) {
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templateActionError.value = err instanceof Error ? err.message : 'Could not apply template.'
  } finally {
    if (seq === templateActionSeq) applyingTemplate.value = false
  }
}

async function autoDetectTemplate(): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  if (!name || applyingTemplate.value || detectingTemplate.value) return
  const seq = ++templateActionSeq
  detectingTemplate.value = true
  templateActionError.value = ''
  try {
    const res = await setProjectTemplate(props.api.ctx, name, { auto: true })
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    const applied = res.template
    if (applied) {
      templateMissingFromError.value = false
      selectedTemplate.value = applied
      projectView.value = projectView.value
        ? { ...projectView.value, template: applied }
        : { name, displayName: name, createdAt: '', template: applied }
      const prevTick = props.refreshTick
      emit('template-changed', applied)
      await nextTick()
      if (seq === templateActionSeq && !unmounted && props.projectName === name && props.api.cluster === cluster && props.refreshTick === prevTick) {
        await refresh({ resetBackoff: true })
      }
    }
  } catch (err) {
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templateActionError.value = err instanceof Error ? err.message : 'Could not auto-detect template.'
  } finally {
    if (seq === templateActionSeq) detectingTemplate.value = false
  }
}

function clearAuthRetry(): void {
  if (authRetryTimer !== undefined) {
    clearTimeout(authRetryTimer)
    authRetryTimer = undefined
  }
}

// An add-on project waits for its server for minutes, not the minute the
// preview's capped retries cover: keep checking while the pane is active,
// at most every ADDON_POLL_MAX_MS, for up to ADDON_POLL_GIVE_UP_MS.
const ADDON_POLL_MAX_MS = 5_000
const ADDON_POLL_GIVE_UP_MS = 15 * 60_000
let addonPollStarted = 0
const server = ref<DevelopmentProcess | null>(null)
let serverSerial = 0

function scheduleAddonPoll(name: string): void {
  if (unmounted || !props.active) return
  if (!addonPollStarted) addonPollStarted = Date.now()
  void refreshServer(name)
  if (Date.now() - addonPollStarted >= ADDON_POLL_GIVE_UP_MS) return
  clearAuthRetry()
  authRetryTimer = setTimeout(() => { void refresh() }, authRetryDelay)
  authRetryDelay = Math.min(authRetryDelay * 2, ADDON_POLL_MAX_MS)
}

function addonSettled(): void {
  authRetryDelay = AUTH_RETRY_MS
  authRetryAttempts = 0
  addonPollStarted = 0
  server.value = null
}

async function refreshServer(name: string): Promise<void> {
  const seq = ++serverSerial
  const cluster = props.api.cluster
  try {
    const processes = await getDevelopmentProcesses(props.api.ctx, name)
    if (seq !== serverSerial || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    server.value = pickServerProcess(processes)
  } catch {
    // Keep the last answer: it is a hint.
  }
}

function scheduleAuthRetry(): void {
  if (unmounted || !props.active) return
  if (authRetryAttempts >= MAX_AUTH_RETRY_ATTEMPTS) return
  authRetryAttempts += 1
  clearAuthRetry()
  authRetryTimer = setTimeout(() => { void refresh() }, authRetryDelay)
  authRetryDelay = Math.min(authRetryDelay * 2, AUTH_RETRY_MAX_MS)
}

async function refresh(options: { resetBackoff?: boolean } = {}): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  if (!name || !props.active) return
  clearAuthRetry()
  if (options.resetBackoff) {
    authRetryDelay = AUTH_RETRY_MS
    authRetryAttempts = 0
    error.value = ''
  }
  const serial = ++authSerial
  loading.value = true
  if (!previewURL.value && !readinessMessage.value && !error.value) {
    authorizing.value = true
  }
  try {
    const knownAddon = projectView.value?.name === name && Boolean(projectView.value?.developmentAddon)
    const knownTemplateMissing = projectView.value?.name === name && !projectView.value.developmentAddon && !projectView.value.template?.trim()
    if (knownAddon || knownTemplateMissing) {
      const view = await getProjectView(props.api.ctx, name)
      if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
      projectView.value = view
      if (view?.developmentAddon) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        if (shouldPollDevelopmentAddon(view.developmentAddon)) {
          scheduleAddonPoll(name)
        } else {
          addonSettled()
        }
        return
      }
      if (!view?.template?.trim()) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        void ensureTemplatesLoaded()
        return
      }
      templateMissingFromError.value = false
      const auth = await authorizeDevelopmentPreview(props.api.ctx, name)
      if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
      error.value = ''
      if (auth.ready && auth.previewURL) {
        previewURL.value = auth.previewURL
        readinessMessage.value = ''
        authRetryDelay = AUTH_RETRY_MS
        authRetryAttempts = 0
        frameKey.value++
      } else {
        previewURL.value = ''
        readinessMessage.value = auth.message || 'Development preview is starting…'
        if (auth.reason !== 'addon_no_browser_preview') {
          scheduleAuthRetry()
        }
      }
      return
    }

    const [viewRes, authRes] = await Promise.allSettled([
      getProjectView(props.api.ctx, name),
      authorizeDevelopmentPreview(props.api.ctx, name),
    ])
    if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
    if (viewRes.status === 'fulfilled') {
      projectView.value = viewRes.value
      if (viewRes.value?.developmentAddon) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        if (shouldPollDevelopmentAddon(viewRes.value.developmentAddon)) {
          scheduleAddonPoll(name)
        } else {
          addonSettled()
        }
        return
      }
      if (!viewRes.value?.template?.trim()) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        void ensureTemplatesLoaded()
        return
      }
      templateMissingFromError.value = false
    }
    if (authRes.status === 'fulfilled') {
      error.value = ''
      if (authRes.value.ready && authRes.value.previewURL) {
        previewURL.value = authRes.value.previewURL
        readinessMessage.value = ''
        authRetryDelay = AUTH_RETRY_MS
        authRetryAttempts = 0
        frameKey.value++
      } else {
        previewURL.value = ''
        readinessMessage.value = authRes.value.message || 'Development preview is starting…'
        if (authRes.value.reason !== 'addon_no_browser_preview') {
          scheduleAuthRetry()
        }
      }
    } else {
      const msg = authRes.reason instanceof Error ? authRes.reason.message : 'Preview runtime unavailable.'
      if (isNoTemplateMessage(msg)) {
        templateMissingFromError.value = true
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        void ensureTemplatesLoaded()
        return
      }
      error.value = msg
      if (!isTerminalAuthError(authRes.reason)) {
        scheduleAuthRetry()
      }
    }
  } catch (err) {
    if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
    error.value = err instanceof Error ? err.message : 'Preview runtime unavailable.'
    if (!isTerminalAuthError(err)) {
      scheduleAuthRetry()
    }
  } finally {
    if (serial === authSerial) {
      loading.value = false
      authorizing.value = false
    }
  }
}

async function handleRequestAddon(): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  if (!name || requesting.value) return
  const seq = ++requestSeq
  clearAuthRetry()
  requesting.value = true
  requestError.value = ''
  try {
    const next = await requestDevelopmentAddon(props.api.ctx, name)
    if (seq !== requestSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    if (projectView.value) {
      projectView.value = { ...projectView.value, developmentAddon: next }
    }
    await refresh({ resetBackoff: true })
  } catch (err) {
    if (seq !== requestSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    requestError.value = err instanceof Error ? err.message : 'Could not request the development add-on.'
  } finally {
    if (seq === requestSeq) requesting.value = false
  }
}

watch([() => props.projectName, () => props.api.cluster], () => {
  requestSeq += 1
  requesting.value = false
  requestError.value = ''
  authSerial += 1
  clearAuthRetry()
  authRetryDelay = AUTH_RETRY_MS
  authRetryAttempts = 0
  loading.value = false
  authorizing.value = false
  error.value = ''
  previewURL.value = ''
  readinessMessage.value = ''
  projectView.value = null
  templateSeq += 1
  templateActionSeq += 1
  templates.value = []
  templatesLoading.value = false
  templatesLoadError.value = ''
  templateActionError.value = ''
  selectedTemplate.value = ''
  applyingTemplate.value = false
  detectingTemplate.value = false
  templateMissingFromError.value = false
})

watch([() => props.projectName, () => props.api.cluster, () => props.active, () => props.refreshTick], ([name, , active]) => {
  if (name && active) {
    void refresh({ resetBackoff: true })
  } else {
    authSerial += 1
    clearAuthRetry()
    loading.value = false
    authorizing.value = false
  }
}, { immediate: true })

watch(
  [previewURL, addonBound, loading, latestSHA],
  ([url, bound, isLoading, sha]) => {
    emit('status', { previewURL: url, loading: isLoading, ready: Boolean(url || bound), latestSHA: sha })
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  unmounted = true
  clearAuthRetry()
})
</script>

<template>
  <div class="agents-project-pane" :class="{ 'agents-project-pane--fullscreen': hideToolbar }">
    <div v-if="!hideToolbar" class="agents-project-toolbar agents-preview-toolbar">
      <div class="agents-preview-address">
        <code :title="isAddonProject ? developmentAddon?.displayName : (needsTemplate ? 'No runtime template' : (previewURL || `https://${projectName}-dev.railgrid.local`))">
          {{ isAddonProject ? developmentAddon?.displayName : (needsTemplate ? 'No runtime template' : (previewURL || `https://${projectName}-dev.railgrid.local`)) }}
        </code>
        <button
          v-if="latestSHA"
          type="button"
          class="agents-chip agents-chip--link"
          title="View commit checkpoints"
          @click="emit('open-tab', 'history')"
        >
          @{{ latestSHA }}
        </button>
      </div>
      <div class="agents-project-toolbar__controls">
        <div v-if="!isAddonProject" class="agents-preview-viewport" role="group" aria-label="Preview viewport">
          <button
            type="button"
            class="agents-preview-viewport__btn"
            :class="{ 'is-active': viewport === 'desktop' }"
            :aria-pressed="viewport === 'desktop'"
            title="Desktop preview"
            aria-label="Desktop preview"
            @click="viewport = 'desktop'"
          >
            <Monitor :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="agents-preview-viewport__btn"
            :class="{ 'is-active': viewport === 'mobile' }"
            :aria-pressed="viewport === 'mobile'"
            title="Mobile preview"
            aria-label="Mobile preview"
            @click="viewport = 'mobile'"
          >
            <Smartphone :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
        <button
          type="button"
          class="k-icon-action"
          :disabled="loading"
          title="Refresh preview"
          aria-label="Refresh preview"
          @click="refresh({ resetBackoff: true })"
        >
          <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <a
          v-if="isAddonProject && addonBound && addonHref"
          :href="addonHref"
          class="k-icon-action"
          :title="`Open ${developmentAddon?.displayName}`"
          :aria-label="`Open ${developmentAddon?.displayName}`"
          @click="followAddonTarget(api.ctx, addonTarget, $event)"
        >
          <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
        </a>
        <a
          v-else-if="previewURL"
          :href="previewURL"
          target="_blank"
          rel="noopener noreferrer"
          class="k-icon-action"
          title="Open preview in new tab"
          aria-label="Open preview in new tab"
        >
          <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
        </a>
      </div>
    </div>

    <div
      class="agents-project-preview-stage"
      :class="!isAddonProject && viewport === 'mobile' ? 'is-mobile' : 'is-desktop'"
    >
      <div v-if="isAddonProject && developmentAddon" class="agents-addon-preview">
        <InlineNotification
          v-if="error"
          tone="warning"
          title="Could not refresh add-on status"
          :message="error"
          action-label="Retry"
          @action="refresh({ resetBackoff: true })"
        />
        <ProjectAddonCard
          :ctx="api.ctx"
          :addon="developmentAddon"
          :server="server"
          :template-name="projectView?.template"
          :loading="loading"
          :requesting="requesting"
          :request-error="requestError"
          @refresh="refresh({ resetBackoff: true })"
          @request-addon="handleRequestAddon"
        />
      </div>
      <div v-else-if="needsTemplate" class="agents-project-template-setup-wrap">
        <section class="agents-project-template-setup" aria-labelledby="agents-project-template-heading">
          <div class="agents-project-template-setup__head">
            <span class="agents-project-template-setup__icon" aria-hidden="true">
              <Layers :size="18" :stroke-width="1.75" />
            </span>
            <div>
              <h3 id="agents-project-template-heading">Choose a development template</h3>
              <p>Select a runtime template to start this project's live preview and development sandbox. Your existing files stay untouched.</p>
            </div>
          </div>

          <InlineNotification
            v-if="templatesLoadError"
            tone="error"
            :message="templatesLoadError"
            action-label="Retry"
            @action="ensureTemplatesLoaded(true)"
          />
          <InlineNotification
            v-if="templateActionError"
            tone="error"
            :message="templateActionError"
          />

          <div v-if="templatesLoading && !templates.length" class="agents-project-state">
            <Loader2 class="k-spin" :size="18" aria-hidden="true" />
            <span>Loading development templates…</span>
          </div>

          <div v-else-if="templates.length" class="agents-project-template-list" role="radiogroup" aria-label="Development templates">
            <label
              v-for="tmpl in orderedTemplates"
              :key="tmpl.name"
              class="agents-project-template-option"
              :class="{ 'is-selected': selectedTemplate === tmpl.name }"
            >
              <input
                v-model="selectedTemplate"
                type="radio"
                :name="`template-${projectName}`"
                :value="tmpl.name"
                :disabled="applyingTemplate || detectingTemplate"
              />
              <span class="agents-project-template-option__body">
                <span class="agents-project-template-option__title-row">
                  <span class="agents-project-template-option__name">{{ tmpl.displayName || tmpl.name }}</span>
                  <code class="agents-project-template-option__slug">{{ tmpl.name }}</code>
                </span>
                <span v-if="tmpl.description" class="agents-project-template-option__desc">{{ tmpl.description }}</span>
                <span v-if="templateCapabilitySummary(tmpl).length" class="agents-project-template-option__chips">
                  <span v-for="chip in templateCapabilitySummary(tmpl)" :key="chip" class="agents-chip">{{ chip }}</span>
                </span>
              </span>
            </label>
          </div>

          <div v-else-if="!templatesLoadError" class="muted agents-empty-inline">
            No development templates are available in this workspace.
          </div>

          <div class="agents-project-template-setup__actions">
            <button
              type="button"
              class="k-btn k-btn--primary"
              :disabled="!selectedTemplate || applyingTemplate || detectingTemplate"
              @click="applyTemplate"
            >
              <Loader2 v-if="applyingTemplate" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <Layers v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ applyingTemplate ? 'Applying…' : 'Apply template' }}</span>
            </button>
            <button
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="applyingTemplate || detectingTemplate"
              @click="autoDetectTemplate"
            >
              <Loader2 v-if="detectingTemplate" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <Sparkles v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ detectingTemplate ? 'Detecting…' : 'Auto-detect from files' }}</span>
            </button>
            <button
              v-if="!hideToolbar"
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="applyingTemplate || detectingTemplate"
              @click="emit('open-tab', 'code')"
            >
              Inspect code
            </button>
          </div>
        </section>
      </div>
      <div v-else-if="authorizing && !previewURL && !readinessMessage && !error" class="agents-project-state">
        <Loader2 class="k-spin" :size="20" aria-hidden="true" />
        <span>Authorizing development preview…</span>
      </div>
      <InlineNotification
        v-else-if="error"
        tone="warning"
        title="Preview runtime requires Infrastructure"
        :message="error"
        action-label="Retry preview"
        @action="refresh({ resetBackoff: true })"
      />
      <InlineNotification
        v-else-if="setupBlocker && !previewURL"
        tone="warning"
        title="Development sandbox needs attention"
        :message="setupBlocker"
        action-label="Check again"
        @action="refresh({ resetBackoff: true })"
      />
      <InlineNotification
        v-else-if="readinessMessage && !previewURL"
        tone="info"
        title="Preview is getting ready"
        :message="readinessMessage"
        action-label="Check again"
        @action="refresh({ resetBackoff: true })"
      />
      <iframe
        v-else-if="previewURL"
        :key="`${projectName}:${frameKey}`"
        :src="previewURL"
        :title="`Preview for ${projectName}`"
        class="agents-project-iframe"
        :class="{ 'is-mobile': viewport === 'mobile' }"
      />
    </div>
  </div>
</template>
