<script setup lang="ts">
// Creating a project: v1's landing ("What are we building in Railgrid
// today?" with the starting points and Import repository), its review
// (NewProjectWizard: name, Git, the development template) and the streamed
// creation (create-project-stream), which then opens the project.
//
// The review is v1's: the `plan` verb's model proposes the name and the
// template, which the person can change. Creation without a template (the
// plan allowed none, or a caller sent only the request) is planned again by
// create-project-stream, which reports it as its first step.
//
// Differences from v1, from the v2 API: a request starts from text only (no
// attachments); the model a project's assistant uses is the Studio's default
// (Settings), so there is no model picker here.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch, type Component } from 'vue'
import { ArrowLeft, ArrowRight, BarChart3, Braces, Check, ClipboardList, GitBranch, Loader2 } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import { api, type ModelCR } from '../api'
import { addonPageHref, followAddonLink } from '../api/client'
import NewProjectWizard from '../NewProjectWizard.vue'
import ProjectPromptComposer from '../ProjectPromptComposer.vue'
import { createSetupItems, gitConnectionReady, type ProjectCreateReadiness } from '../createReadiness'
import { CREATION_PENDING_MESSAGE } from '../createProject'
import { contextFingerprint, errorText, isMissingCodeConnectionError } from '../format'
import { modelReady } from '../models'
import type { ImportRepository, Project, RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext; hasProjects?: boolean }>()
const emit = defineEmits<{ back: []; created: [project: Project, prompt: string] }>()

interface LandingStarterPrompt {
  id: string
  label: string
  prompt: string
  description: string
  icon: Component
}

const landingStarterPrompts: LandingStarterPrompt[] = [
  { id: 'feedback-tracker', label: 'Feedback tracker', prompt: 'Create a feedback tracker that collects requests, tags themes, and surfaces top priorities', description: 'Collect requests, tag themes, and surface what matters most.', icon: ClipboardList },
  { id: 'saas-kpi-dashboard', label: 'SaaS KPI dashboard', prompt: 'Create a SaaS KPI dashboard with revenue trends, churn risk, and filters', description: 'Track revenue trends, churn risk, and the metrics behind growth.', icon: BarChart3 },
  { id: 'purchase-approval-workflow', label: 'Purchase approval workflow', prompt: 'Build a purchase approval workflow with roles and audit history', description: 'Guide purchase requests through roles, approvals, and audit history.', icon: GitBranch },
  { id: 'partner-api-console', label: 'Partner API console', prompt: 'Create a partner API console with keys, usage charts, and request logs', description: 'Give partners keys, usage visibility, and request-level logs.', icon: Braces },
]

const prompt = ref('')
const promptRef = ref<InstanceType<typeof ProjectPromptComposer> | null>(null)
const wizardOpen = ref(false)
const readiness = ref<ProjectCreateReadiness | null>(null)
const readinessLoading = ref(false)
const readinessError = ref('')
const models = ref<ModelCR[]>([])
const modelsLoaded = ref(false)
const modelsLoading = ref(false)
const modelsError = ref('')
const createWithGit = ref(false)
const gitChoiceTouched = ref(false)
const reviewedGitConnection = ref('')
const createGitError = ref('')
const creating = ref(false)
let unmounted = false
const creationSteps = ref<string[]>([])
const creationError = ref('')
const CODE_CONNECTIONS_URL = computed(() => addonPageHref(props.ctx, 'code', 'connections'))
const MODELS_URL = computed(() => addonPageHref(props.ctx, 'ai', 'models'))
const llmConfigured = computed(() => modelsLoaded.value && models.value.some(modelReady))
const setupItems = computed(() => (modelsLoaded.value && !modelsError.value
  ? createSetupItems({ readiness: readiness.value, llmConfigured: llmConfigured.value, checkingGit: readinessLoading.value })
  : []))
const setupBlocked = computed(() => (modelsLoaded.value && !llmConfigured.value) || Boolean(modelsError.value))
let creationAbort: AbortController | null = null

// The landing's import popover.
const landingImportOpen = ref(false)
const landingImportPopoverRef = ref<HTMLElement | null>(null)
const landingImportTriggerRef = ref<HTMLButtonElement | null>(null)
const landingImportDialogRef = ref<HTMLElement | null>(null)
const importRepositories = ref<ImportRepository[]>([])
const importRepositoriesHasSnapshot = ref(false)
const importRepositoriesLoading = ref(false)
const importRepositoriesError = ref<string | null>(null)
const importSelectedRepository = ref('')
const importBusy = ref(false)
const importError = ref<string | null>(null)
let importSerial = 0

const busy = computed(() => creating.value || importBusy.value)
const canStartProjectFromPrompt = computed(() => prompt.value.trim().length > 0)

async function loadReadiness() {
  readinessLoading.value = true
  readinessError.value = ''
  modelsLoading.value = true
  modelsError.value = ''
  const owner = contextFingerprint(props.ctx)
  try {
    const [gitResult, modelsResult] = await Promise.allSettled([
      api.getProjectCreateReadiness(props.ctx),
      api.listModels(props.ctx),
    ])
    if (owner !== contextFingerprint(props.ctx)) return
    if (gitResult.status === 'fulfilled') {
      readiness.value = gitResult.value
      if (gitConnectionReady(readiness.value) && !reviewedGitConnection.value) {
        reviewedGitConnection.value = readiness.value.gitConnection.connectionRef || ''
        if (!gitChoiceTouched.value) createWithGit.value = true
      }
    } else {
      readinessError.value = errorText(gitResult.reason, 'Could not check the Git connection.')
    }
    if (modelsResult.status === 'fulfilled') {
      models.value = modelsResult.value
      modelsLoaded.value = true
    } else {
      modelsError.value = errorText(modelsResult.reason, 'Could not check configured models.')
    }
  } finally {
    if (owner === contextFingerprint(props.ctx)) {
      readinessLoading.value = false
      modelsLoading.value = false
    }
  }
}

function createProjectFromPrompt() {
  if (!canStartProjectFromPrompt.value || busy.value) return
  gitChoiceTouched.value = false
  createWithGit.value = gitConnectionReady(readiness.value)
  reviewedGitConnection.value = readiness.value?.gitConnection.connectionRef || ''
  createGitError.value = ''
  creationSteps.value = []
  creationError.value = ''
  wizardOpen.value = true
}

function applyLandingStarterPrompt(starter: LandingStarterPrompt) {
  prompt.value = starter.prompt
  void nextTick(() => promptRef.value?.focus())
}

async function onWizardCancel() {
  creationAbort?.abort()
  creationSteps.value = []
  creationError.value = ''
  wizardOpen.value = false
  await nextTick()
  promptRef.value?.focus()
}

async function onWizardSetupRetry() {
  await loadReadiness()
  if (gitConnectionReady(readiness.value)) {
    reviewedGitConnection.value = readiness.value?.gitConnection.connectionRef || ''
    createWithGit.value = true
    createGitError.value = ''
  } else if (createWithGit.value) {
    createGitError.value = readiness.value?.gitConnection.message || 'The Git connection is not ready.'
  }
}

function onWizardSetupAction(action: 'setup-llm') {
  if (action !== 'setup-llm') return
  const navigated = props.ctx.navigateTo?.({ addon: 'ai', path: 'models' })
  if (!navigated && MODELS_URL.value) {
    window.open(MODELS_URL.value, '_blank', 'noopener,noreferrer')
  }
}

async function onWizardCreate(payload: { prompt: string; templateName?: string; displayName?: string }) {
  if (creating.value) return
  creating.value = true
  creationError.value = ''
  creationSteps.value = []
  creationAbort = new AbortController()
  const owner = contextFingerprint(props.ctx)
  try {
    const created = await api.createProjectStream(props.ctx, {
      prompt: payload.prompt,
      displayName: payload.displayName,
      templateName: payload.templateName,
      repositoryMode: createWithGit.value ? 'create' : 'none',
      connectionRef: createWithGit.value ? reviewedGitConnection.value || undefined : undefined,
    }, (message) => {
      if (owner === contextFingerprint(props.ctx)) creationSteps.value = [...creationSteps.value, message]
    }, creationAbort.signal)
    if (owner !== contextFingerprint(props.ctx)) return
    emit('created', created, payload.prompt)
  } catch (e) {
    if (creationAbort?.signal.aborted || owner !== contextFingerprint(props.ctx)) return
    creationError.value = errorText(e, 'Project creation failed.')
  } finally {
    creating.value = false
    creationAbort = null
  }
}

// ---- import -------------------------------------------------------------------

async function loadImportRepositories() {
  if (importRepositoriesLoading.value) return
  const serial = ++importSerial
  importRepositoriesLoading.value = true
  try {
    const repositories = await api.listImportRepositories(props.ctx)
    if (serial !== importSerial) return
    importRepositories.value = repositories
    importRepositoriesHasSnapshot.value = true
    importRepositoriesError.value = null
    if (!repositories.some((repository) => repository.ref === importSelectedRepository.value)) importSelectedRepository.value = ''
  } catch (e) {
    if (serial !== importSerial) return
    importRepositoriesError.value = errorText(e)
  } finally {
    if (serial === importSerial) importRepositoriesLoading.value = false
  }
}

function closeLandingImportPopover(restoreFocus = false) {
  landingImportOpen.value = false
  if (restoreFocus) void nextTick(() => landingImportTriggerRef.value?.focus())
}

function handleLandingImportOutside(event: PointerEvent) {
  const root = landingImportPopoverRef.value
  const target = event.target
  if (!root || !(target instanceof Node) || root.contains(target)) return
  closeLandingImportPopover()
}

function handleLandingImportEscape(event: KeyboardEvent) {
  if (!landingImportOpen.value || event.key !== 'Escape') return
  event.preventDefault()
  event.stopPropagation()
  closeLandingImportPopover(true)
}

function toggleLandingImport() {
  if (landingImportOpen.value) {
    closeLandingImportPopover(true)
    return
  }
  landingImportOpen.value = true
  if (!importRepositoriesLoading.value && importRepositories.value.length === 0 && !importRepositoriesError.value) void loadImportRepositories()
  void nextTick(() => {
    const dialog = landingImportDialogRef.value
    if (!dialog) return
    const firstControl = dialog.querySelector<HTMLElement>('button:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])')
    ;(firstControl || dialog).focus({ preventScroll: true })
  })
}

// importRepositoryProject creates a project on an existing Code repository:
// the add-on adopts it and fills the working copy from its default branch.
async function importRepositoryProject() {
  const repositoryRef = importSelectedRepository.value
  if (!repositoryRef || importBusy.value) return
  const owner = contextFingerprint(props.ctx)
  importBusy.value = true
  importError.value = null
  try {
    const project = await api.createProject(props.ctx, { existingRepositoryRef: repositoryRef })
    if (unmounted || owner !== contextFingerprint(props.ctx)) return
    importSelectedRepository.value = ''
    closeLandingImportPopover()
    emit('created', project, '')
  } catch (e) {
    if (unmounted || owner !== contextFingerprint(props.ctx)) return
    importError.value = errorText(e)
  } finally {
    if (!unmounted && owner === contextFingerprint(props.ctx)) importBusy.value = false
  }
}

watch(() => contextFingerprint(props.ctx), () => {
  creationAbort?.abort()
  wizardOpen.value = false
  creationSteps.value = []
  creationError.value = ''
  readiness.value = null
  models.value = []
  modelsLoaded.value = false
  modelsError.value = ''
  importSerial += 1
  importRepositories.value = []
  importRepositoriesHasSnapshot.value = false
  importRepositoriesError.value = null
  importError.value = null
  importSelectedRepository.value = ''
  landingImportOpen.value = false
  void loadReadiness()
}, { immediate: true })

onMounted(() => {
  document.addEventListener('pointerdown', handleLandingImportOutside, true)
  document.addEventListener('keydown', handleLandingImportEscape, true)
  void nextTick(() => promptRef.value?.focus())
})

onBeforeUnmount(() => {
  unmounted = true
  creationAbort?.abort()
  document.removeEventListener('pointerdown', handleLandingImportOutside, true)
  document.removeEventListener('keydown', handleLandingImportEscape, true)
})
</script>

<template>
  <div>
    <main class="flex min-h-0 flex-1 justify-center py-4">
      <section class="w-full" :class="!wizardOpen ? 'max-w-[860px]' : 'max-w-[760px]'">
        <button v-if="props.hasProjects !== false" type="button" class="k-btn k-btn--ghost k-back-action mb-4" :disabled="busy" @click="emit('back')">
          <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.75" /> Projects
        </button>

        <div v-if="wizardOpen">
          <NewProjectWizard
            :ctx="props.ctx"
            :initial-prompt="prompt"
            :creating="creating"
            :disabled="creating || !canStartProjectFromPrompt || setupBlocked"
            :disabled-reason="creating ? 'Creating project…' : !llmConfigured && modelsLoaded ? 'Configure a ready model in the AI add-on before creating a project.' : ''"
            :setup-items="setupItems"
            :setup-error="modelsError"
            :creation-error="creationError"
            :code-connections-url="CODE_CONNECTIONS_URL"
            :setup-loading="readinessLoading || modelsLoading"
            @create="onWizardCreate"
            @cancel="onWizardCancel"
            @setup-action="onWizardSetupAction"
            @retry-setup="onWizardSetupRetry"
          >
            <template #repository-options>
              <div class="grid min-w-0 gap-2 text-[12px]">
                <label class="k-checkbox-hit flex items-center gap-2 text-text-primary">
                  <input v-model="createWithGit" type="checkbox" class="k-checkbox" :disabled="creating || !reviewedGitConnection" @change="gitChoiceTouched = true" />
                  Create a private Git repository (recommended)
                </label>
                <p class="text-text-secondary">{{ createWithGit ? 'Project source will be saved to a new private repository.' : 'Start without Git. Connect a repository later in project settings.' }}</p>
                <p v-if="!reviewedGitConnection && readiness?.gitConnection.message" class="text-text-secondary" role="status">{{ readiness.gitConnection.message }}</p>
                <p v-if="createGitError || readinessError" role="alert" class="text-danger">{{ createGitError || readinessError }}</p>
                <div v-if="createGitError || !reviewedGitConnection" class="flex flex-wrap gap-2">
                  <a :href="CODE_CONNECTIONS_URL" target="_blank" rel="noopener noreferrer" class="app-studio-touch-target k-btn k-btn--ghost no-underline">Connect Git</a>
                  <button type="button" class="app-studio-touch-target k-btn k-btn--ghost" :disabled="creating || readinessLoading" @click="onWizardSetupRetry">Check again</button>
                  <button v-if="createWithGit" type="button" class="app-studio-touch-target k-btn k-btn--ghost" :disabled="creating" @click="gitChoiceTouched = true; createWithGit = false; createGitError = ''">Continue without Git</button>
                </div>
              </div>
            </template>
          </NewProjectWizard>

          <section
            v-if="creating || creationSteps.length"
            class="mt-4 grid gap-2 rounded-lg border border-border-subtle bg-surface-raised/70 p-4"
            aria-label="Project creation progress"
            aria-live="polite"
            :aria-busy="creating"
          >
            <h3 class="text-[13px] font-semibold text-text-primary">{{ creating ? 'Creating your project' : creationError ? 'Project creation stopped' : 'Project created' }}</h3>
            <ol class="grid gap-1.5 text-[12px]">
              <li v-for="(step, index) in creationSteps" :key="`${index}:${step}`" class="flex items-center gap-2 text-text-secondary">
                <Loader2 v-if="creating && index === creationSteps.length - 1" class="h-3.5 w-3.5 shrink-0 animate-spin text-accent motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                <Check v-else class="h-3.5 w-3.5 shrink-0 text-success" :stroke-width="2" aria-hidden="true" />
                <span :class="{ 'text-text-primary': creating && index === creationSteps.length - 1 }">{{ step }}</span>
              </li>
              <li v-if="creating && creationSteps.length === 0" class="flex items-center gap-2 text-text-primary">
                <Loader2 class="h-3.5 w-3.5 shrink-0 animate-spin text-accent motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                {{ CREATION_PENDING_MESSAGE }}
              </li>
            </ol>
          </section>
        </div>

        <form v-else class="grid gap-5" @submit.prevent="createProjectFromPrompt">
          <header class="flex flex-wrap items-start justify-between gap-3">
            <div class="min-w-0 flex-1 basis-72">
              <h2 class="text-[28px] font-semibold leading-8 text-text-primary sm:text-[32px] sm:leading-9">
                What are we building in Railgrid today?
              </h2>
              <p class="mt-2 max-w-[65ch] text-[14px] leading-6 text-text-secondary">
                Describe an app, dashboard, workflow, or API. You’ll review the plan before anything is created.
              </p>
            </div>
            <div ref="landingImportPopoverRef" class="relative grid gap-1">
              <button
                ref="landingImportTriggerRef"
                type="button"
                class="app-studio-touch-target k-btn k-btn--ghost"
                :disabled="busy"
                data-k-tip="Import an existing repository"
                aria-label="Import an existing repository"
                aria-haspopup="dialog"
                aria-controls="landing-import-popover"
                :aria-expanded="landingImportOpen"
                @click="toggleLandingImport"
              >
                <GitBranch class="h-3.5 w-3.5" :stroke-width="1.75" />
                Import repository
              </button>
              <div
                v-if="landingImportOpen"
                ref="landingImportDialogRef"
                id="landing-import-popover"
                role="dialog"
                aria-label="Import an existing repository"
                tabindex="-1"
                class="k-menu absolute left-0 top-full z-20 mt-2 grid w-[min(360px,calc(100vw-5rem))] gap-3 p-3 text-left sm:left-auto sm:right-0"
                aria-live="polite"
              >
                <div class="text-[13px] font-semibold">Import repository</div>
                <LoadingSkeleton v-if="importRepositoriesLoading && !importRepositoriesHasSnapshot && !importRepositoriesError" label="Loading repositories…" compact />
                <InlineNotification
                  v-if="importRepositoriesError"
                  :tone="importRepositoriesHasSnapshot ? 'warning' : 'error'"
                  :title="importRepositoriesHasSnapshot ? 'Repositories may be out of date' : 'Could not load repositories'"
                  :message="importRepositoriesError"
                  action-label="Retry"
                  action-busy-label="Retrying repositories…"
                  :action-busy="importRepositoriesLoading"
                  @action="loadImportRepositories"
                />
                <div v-if="importRepositoriesHasSnapshot && importRepositories.length === 0" class="grid gap-2 text-[12px] text-text-secondary">
                  <p role="status">{{ importRepositoriesError ? 'No repositories were listed in the last successful read.' : 'No repositories are available to import.' }}</p>
                  <p>Import a repository into Code, or create one there, then refresh this list. Repositories already linked to a project are excluded.</p>
                  <a :href="addonPageHref(props.ctx, 'code', 'repositories')" class="app-studio-touch-target w-fit font-medium text-accent underline underline-offset-2" target="_blank" rel="noopener">Open Code repositories (new tab)</a>
                  <button v-if="!importRepositoriesError" type="button" class="k-btn k-btn--ghost w-fit" data-import-refresh :aria-busy="importRepositoriesLoading ? 'true' : undefined" @click="loadImportRepositories">{{ importRepositoriesLoading ? 'Refreshing…' : 'Refresh' }}</button>
                </div>
                <div v-else-if="importRepositories.length" class="grid gap-2">
                  <div v-if="importRepositoriesLoading" class="flex items-center gap-2 text-[11px] text-text-secondary" role="status" aria-busy="true">
                    <Loader2 class="h-3.5 w-3.5 animate-spin text-accent motion-reduce:animate-none" :stroke-width="1.75" />
                    Updating repositories…
                  </div>
                  <label for="landing-import-repository" class="text-[11px] font-medium text-text-secondary">Choose a repository</label>
                  <select
                    id="landing-import-repository"
                    v-model="importSelectedRepository"
                    class="app-studio-touch-target k-input h-9 min-w-0 text-[16px] md:text-[12px]"
                    :disabled="importRepositoriesLoading || importBusy"
                  >
                    <option value="" disabled>Select a repository…</option>
                    <option v-for="repo in importRepositories" :key="repo.ref" :value="repo.ref">{{ repo.name || repo.ref }}</option>
                  </select>
                  <button
                    type="button"
                    class="app-studio-touch-target inline-flex h-8 w-fit items-center gap-1.5 rounded-md bg-accent px-3 text-[12px] font-medium text-on-accent shadow-[0_0_16px_var(--color-accent-glow)] transition hover:bg-accent-hover hover:shadow-[0_0_22px_var(--color-accent-glow)] disabled:cursor-not-allowed disabled:opacity-60"
                    :disabled="!importSelectedRepository || importBusy || importRepositoriesLoading"
                    @click="importRepositoryProject"
                  >
                    <Loader2 v-if="importBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" />
                    Import project
                  </button>
                </div>
                <InlineNotification v-if="importError" tone="error" title="Could not import repository" :message="importError" />
              </div>
            </div>
          </header>
          <InlineNotification
            v-if="modelsLoaded && !llmConfigured && !modelsError"
            tone="warning"
            title="No ready model configured"
            message="Configure a ready model in the AI add-on before creating a project."
          >
            <a :href="MODELS_URL" class="app-studio-touch-target inline-block font-medium underline underline-offset-2" @click="followAddonLink(props.ctx, 'ai', 'models', $event)">Open AI Models</a>
          </InlineNotification>
          <label for="landing-project-prompt" class="sr-only">Describe what you want to build</label>
          <ProjectPromptComposer ref="promptRef" v-model="prompt" input-id="landing-project-prompt" :disabled="busy" @submit="createProjectFromPrompt">
            <template #actions>
              <button
                type="submit"
                class="app-studio-touch-target k-btn k-btn--primary shrink-0 whitespace-nowrap"
                :disabled="busy || !canStartProjectFromPrompt"
                :title="canStartProjectFromPrompt ? 'Review the project before it is created' : 'Describe what you want to build'"
              >
                Review project <ArrowRight class="h-4 w-4" :stroke-width="1.75" />
              </button>
            </template>
          </ProjectPromptComposer>
          <section aria-labelledby="landing-starting-points-title">
            <h3 id="landing-starting-points-title" class="mb-2 text-[13px] font-semibold">Starting points</h3>
            <div class="grid gap-2 sm:grid-cols-2">
              <button
                v-for="starter in landingStarterPrompts"
                :key="starter.id"
                type="button"
                class="app-studio-touch-target group flex min-h-11 w-full min-w-0 items-center gap-3 rounded-md border px-3 py-2 text-left transition hover:border-accent/30 hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
                :class="prompt.trim() === starter.prompt ? 'border-accent/40 bg-accent/10' : 'border-border-subtle bg-surface'"
                :aria-label="`Use ${starter.label} starting point`"
                :aria-pressed="prompt.trim() === starter.prompt"
                @click="applyLandingStarterPrompt(starter)"
              >
                <span class="flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface-raised text-accent" aria-hidden="true">
                  <component :is="starter.icon" class="h-4 w-4" :stroke-width="1.75" />
                </span>
                <span class="min-w-0 flex-1">
                  <span class="block text-[13px] font-semibold text-text-primary">{{ starter.label }}</span>
                  <span class="block text-[12px] leading-4 text-text-secondary">{{ starter.description }}</span>
                </span>
                <ArrowRight class="h-3.5 w-3.5 shrink-0 text-text-muted transition-transform group-hover:translate-x-0.5 group-focus-visible:translate-x-0.5" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
          </section>
          <div v-if="creationError && isMissingCodeConnectionError(creationError)" class="rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert">
            You need to <a :href="CODE_CONNECTIONS_URL" class="font-medium underline underline-offset-2" @click="followAddonLink(props.ctx, 'code', 'connections', $event)">connect to a Git account</a> before you can continue.
          </div>
        </form>
      </section>
    </main>
  </div>
</template>
