<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Check, Layers, Loader2, Sparkles, Trash2, Unlink } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import {
  deleteProject,
  getProjectObject,
  getProjectView,
  listDevelopmentTemplates,
  projectStatusTag,
  setProjectTemplate,
  updateProjectDetails,
  updateProjectMonorepoConfig,
  type DevelopmentTemplate,
  type ProjectView,
} from '../../projectsApi'
import { safeExternalHref } from '../../chat/delegatedWorkbench'
import type { AppStore } from '../../store'
import AgentsWorkbenchSection from '../AgentsWorkbenchSection.vue'

const props = defineProps<{ store: AppStore; api: ApiClient; projectName: string; refreshTick?: number }>()
const emit = defineEmits<{ unlink: []; deleted: []; 'template-changed': [templateName: string] }>()

const displayName = ref('')
const description = ref('')
const initialDisplayName = ref('')
const initialDescription = ref('')
const uid = ref('')
const projectView = ref<ProjectView | null>(null)
const fallbackTemplate = ref('')
const templates = ref<DevelopmentTemplate[]>([])
const templatesError = ref('')
const selectedTemplate = ref('')
const loading = ref(false)
const loadError = ref('')
const monorepoLoaded = ref(false)
const projectConditions = ref<Array<{ type: string; status: string; reason?: string; message?: string }>>([])
const saving = ref(false)
const savingMonorepo = ref(false)
const savingTemplate = ref(false)
const detectingTemplate = ref(false)
const deleting = ref(false)

const repoBranch = ref('')
const repoPath = ref('.')
const repoIncludePaths = ref('')
const repoPublishMode = ref<'direct' | 'pullRequest'>('direct')
const repoBaseBranch = ref('')
const repoWorkflowFile = ref('')
const repoPackagePrefix = ref('')
const hasRepository = ref(false)
const devInstallCommand = ref('')
const devStartCommand = ref('')
const devWatchPaths = ref('')

const initialMonorepoSnapshot = ref('')

const publishModeOptions = [
  { value: 'direct', label: 'Direct push (default)' },
  { value: 'pullRequest', label: 'Pull request' },
]

function parsePathList(raw: string): string[] {
  return Array.from(new Set(
    raw
      .split(/[\n,]+/)
      .map(s => s.trim())
      .filter(Boolean),
  ))
}

function monorepoSnapshot(): string {
  return JSON.stringify({
    ...(hasRepository.value
      ? {
          branch: repoBranch.value.trim(),
          path: repoPath.value.trim() || '.',
          includePaths: parsePathList(repoIncludePaths.value),
          publishMode: repoPublishMode.value,
          baseBranch: repoBaseBranch.value.trim(),
          workflowFile: repoWorkflowFile.value.trim(),
          packagePrefix: repoPackagePrefix.value.trim(),
        }
      : {}),
    installCommand: devInstallCommand.value.trim(),
    startCommand: devStartCommand.value.trim(),
    watchPaths: parsePathList(devWatchPaths.value),
  })
}

const isMonorepoDirty = computed(() =>
  monorepoLoaded.value && Boolean(initialMonorepoSnapshot.value) && monorepoSnapshot() !== initialMonorepoSnapshot.value,
)

const syncConflict = computed(() => Boolean(projectView.value?.sourceWorkspace?.syncConflict))
const conflictPaths = computed(() => projectView.value?.sourceWorkspace?.conflictPaths ?? [])
const sourceWorkspaceRef = computed(() =>
  projectView.value?.sourceWorkspaceRef?.trim() || projectView.value?.sourceWorkspace?.name?.trim() || '',
)
const attachedProjectCount = computed(() => {
  const attached = projectView.value?.sourceWorkspace?.attachedProjects
  return Array.isArray(attached) ? attached.length : 0
})
const safePullRequestURL = computed(() =>
  safeExternalHref(projectView.value?.sourceWorkspace?.pullRequestURL),
)
const syncConflictMessage = computed(() => {
  const paths = conflictPaths.value
  return paths.length
    ? `Auto-publish is paused due to upstream conflicts in: ${paths.join(', ')}.`
    : 'Auto-publish is paused because the shared SourceWorkspace diverged from upstream.'
})
const sourceWorkspaceConditionError = computed(() => {
  if (syncConflict.value) return ''
  const cond = projectConditions.value.find(c => c.type === 'SourceWorkspaceReady' && c.status === 'False')
  return cond?.message?.trim() || cond?.reason?.trim() || ''
})

let loadSerial = 0
let templateActionSeq = 0
let monorepoSaveSeq = 0
let unmounted = false

onBeforeUnmount(() => {
  unmounted = true
})

const currentTemplate = computed(() => projectView.value?.template?.trim() || fallbackTemplate.value || '')
const currentTemplateMeta = computed(() =>
  currentTemplate.value ? templates.value.find(t => t.name === currentTemplate.value) ?? null : null,
)
const templateOptions = computed(() =>
  templates.value.map(t => ({
    value: t.name,
    label: t.displayName ? `${t.displayName} (${t.name})` : t.name,
  })),
)
const selectedTemplateMeta = computed(() =>
  selectedTemplate.value ? templates.value.find(t => t.name === selectedTemplate.value) ?? null : null,
)
const canApplyTemplate = computed(() =>
  Boolean(selectedTemplate.value) && selectedTemplate.value !== currentTemplate.value && !savingTemplate.value && !detectingTemplate.value,
)

const isDirty = computed(
  () => displayName.value.trim() !== initialDisplayName.value || description.value.trim() !== initialDescription.value,
)

const statusBadge = computed(() => {
  const summary = props.store.project(props.projectName)
  const tag = projectStatusTag({
    phase: projectView.value?.phase ?? summary?.phase,
    productionURL: projectView.value?.productionURL ?? summary?.productionURL,
    deleting: summary?.deleting,
  })
  return {
    label: tag.label,
    tone: (tag.tone === 'neutral' ? 'muted' : tag.tone) as 'success' | 'warning' | 'muted',
  }
})

function pickSuggestedTemplate(list: readonly DevelopmentTemplate[]): string {
  return list.find(t => t.name === 'simple-webapp')?.name
    ?? list.find(t => !t.name.startsWith('addon') && t.browserPreview)?.name
    ?? list[0]?.name
    ?? ''
}

async function load(): Promise<void> {
  if (!props.projectName) return
  const targetProject = props.projectName
  const targetCluster = props.api.cluster
  const serial = ++loadSerial
  const startedSaveSeq = monorepoSaveSeq
  loading.value = true
  try {
    const [objRes, viewRes, tmplRes] = await Promise.allSettled([
      getProjectObject(props.api.ctx, targetProject),
      getProjectView(props.api.ctx, targetProject),
      listDevelopmentTemplates(props.api.ctx),
    ])
    if (serial !== loadSerial || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return

    if (objRes.status === 'fulfilled') {
      const obj = objRes.value
      const wasDirty = isDirty.value
      uid.value = obj.metadata.uid ?? ''
      fallbackTemplate.value = (obj.spec?.template?.name ?? '').trim()
      const nextName = (obj.spec?.displayName ?? targetProject).trim()
      const nextDesc = (obj.spec?.description ?? '').trim()
      if (!wasDirty) {
        displayName.value = nextName
        description.value = nextDesc
      }
      initialDisplayName.value = nextName
      initialDescription.value = nextDesc
    } else {
      const summary = props.store.project(targetProject)
      if (summary) {
        const wasDirty = isDirty.value
        uid.value = summary.uid ?? ''
        fallbackTemplate.value = (summary.template ?? '').trim()
        const nextName = summary.displayName.trim()
        const nextDesc = (summary.description ?? '').trim()
        if (!wasDirty) {
          displayName.value = nextName
          description.value = nextDesc
        }
        initialDisplayName.value = nextName
        initialDescription.value = nextDesc
      }
    }

    const prevActiveTemplate = currentTemplate.value
    const wasMonorepoDirty = isMonorepoDirty.value
    if (viewRes.status === 'fulfilled') {
      projectView.value = viewRes.value
    } else {
      projectView.value = null
    }

    const objRepo = objRes.status === 'fulfilled' ? objRes.value.spec?.repository : undefined
    const viewRepo = viewRes.status === 'fulfilled' ? viewRes.value.repository : undefined
    const objDev = objRes.status === 'fulfilled' ? objRes.value.spec?.development : undefined
    const viewDev = viewRes.status === 'fulfilled' ? viewRes.value.development : undefined
    projectConditions.value = objRes.status === 'fulfilled' ? (objRes.value.status?.conditions ?? []) : []

    if (objRes.status === 'rejected' && viewRes.status === 'rejected') {
      const reason = viewRes.reason ?? objRes.reason
      loadError.value = reason instanceof Error ? reason.message : 'Could not load project settings.'
    } else {
      loadError.value = ''
      monorepoLoaded.value = true
      if (startedSaveSeq === monorepoSaveSeq && !savingMonorepo.value && !wasMonorepoDirty) {
        hasRepository.value = Boolean(viewRepo?.ref?.trim() || objRepo?.repositoryRef?.trim())
        repoBranch.value = (viewRepo?.branch ?? objRepo?.branch ?? '').trim()
        repoPath.value = (viewRepo?.path ?? objRepo?.path ?? '.').trim() || '.'
        repoIncludePaths.value = (viewRepo?.includePaths ?? objRepo?.includePaths ?? []).join('\n')
        repoPublishMode.value = (viewRepo?.publishMode ?? objRepo?.publishMode) === 'pullRequest' ? 'pullRequest' : 'direct'
        repoBaseBranch.value = (viewRepo?.baseBranch ?? objRepo?.baseBranch ?? '').trim()
        repoWorkflowFile.value = (viewRepo?.workflowFile ?? objRepo?.workflowFile ?? '').trim()
        repoPackagePrefix.value = (viewRepo?.packagePrefix ?? objRepo?.packagePrefix ?? '').trim()
        devInstallCommand.value = (viewDev?.installCommand ?? objDev?.installCommand ?? '').trim()
        devStartCommand.value = (viewDev?.startCommand ?? objDev?.startCommand ?? '').trim()
        devWatchPaths.value = (viewDev?.watchPaths ?? objDev?.watchPaths ?? []).join('\n')
        initialMonorepoSnapshot.value = monorepoSnapshot()
      }
    }

    if (tmplRes.status === 'fulfilled') {
      templates.value = tmplRes.value
      templatesError.value = ''
    } else {
      templates.value = []
      templatesError.value = tmplRes.reason instanceof Error
        ? tmplRes.reason.message
        : 'Could not load development templates.'
    }

    const activeTemplate = viewRes.status === 'fulfilled'
      ? (viewRes.value.template?.trim() || fallbackTemplate.value || '')
      : fallbackTemplate.value
    if (activeTemplate && (activeTemplate !== prevActiveTemplate || !selectedTemplate.value)) {
      selectedTemplate.value = activeTemplate
    } else if (!activeTemplate && !selectedTemplate.value && templates.value.length) {
      selectedTemplate.value = pickSuggestedTemplate(templates.value)
    }
  } finally {
    if (serial === loadSerial && !unmounted && props.projectName === targetProject && props.api.cluster === targetCluster) {
      loading.value = false
    }
  }
}

watch([() => props.projectName, () => props.api.cluster], () => {
  loadSerial++
  templateActionSeq++
  monorepoSaveSeq++
  loading.value = false
  loadError.value = ''
  monorepoLoaded.value = false
  projectConditions.value = []
  savingMonorepo.value = false
  savingTemplate.value = false
  detectingTemplate.value = false
  uid.value = ''
  displayName.value = ''
  description.value = ''
  initialDisplayName.value = ''
  initialDescription.value = ''
  projectView.value = null
  fallbackTemplate.value = ''
  templates.value = []
  templatesError.value = ''
  selectedTemplate.value = ''
  repoBranch.value = ''
  repoPath.value = '.'
  repoIncludePaths.value = ''
  repoPublishMode.value = 'direct'
  repoBaseBranch.value = ''
  repoWorkflowFile.value = ''
  repoPackagePrefix.value = ''
  hasRepository.value = false
  devInstallCommand.value = ''
  devStartCommand.value = ''
  devWatchPaths.value = ''
  initialMonorepoSnapshot.value = ''
  void load()
}, { immediate: true })

watch(() => props.refreshTick, () => {
  if (props.projectName) void load()
})

async function applyTemplate(): Promise<void> {
  const targetProject = props.projectName
  const targetCluster = props.api.cluster
  const nextTemplate = selectedTemplate.value.trim()
  const hadTemplate = Boolean(currentTemplate.value)
  if (!targetProject || !nextTemplate || savingTemplate.value || detectingTemplate.value) return
  if (nextTemplate === currentTemplate.value) return
  if (hadTemplate) {
    const ok = await confirmDialog({
      title: `Switch template to “${nextTemplate}”?`,
      message: `Switching from ${currentTemplate.value} replaces the development sandbox instance. Your project source files stay intact.`,
      confirmLabel: 'Switch template',
    })
    if (!ok || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster || savingTemplate.value || detectingTemplate.value) return
  }
  const seq = ++templateActionSeq
  savingTemplate.value = true
  try {
    const res = await setProjectTemplate(props.api.ctx, targetProject, { template: nextTemplate })
    if (seq !== templateActionSeq || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return
    const applied = res.template || nextTemplate
    selectedTemplate.value = applied
    fallbackTemplate.value = applied
    projectView.value = projectView.value
      ? { ...projectView.value, template: applied }
      : { name: targetProject, displayName: displayName.value || targetProject, createdAt: '', template: applied }
    await props.store.refresh('projects')
    if (seq !== templateActionSeq || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return
    emit('template-changed', applied)
    toast('ok', hadTemplate ? `Switched template to ${applied}.` : `Template set to ${applied}.`)
  } catch (err) {
    if (seq === templateActionSeq && !unmounted && props.projectName === targetProject && props.api.cluster === targetCluster) {
      toast('error', err instanceof Error ? err.message : 'Could not update project template.')
    }
  } finally {
    if (seq === templateActionSeq) savingTemplate.value = false
  }
}

async function autoDetectTemplate(): Promise<void> {
  const targetProject = props.projectName
  const targetCluster = props.api.cluster
  const hadTemplate = currentTemplate.value
  if (!targetProject || savingTemplate.value || detectingTemplate.value) return
  if (hadTemplate) {
    const ok = await confirmDialog({
      title: 'Auto-detect development template?',
      message: `Re-detecting from project files may replace ${hadTemplate} and restart the development sandbox instance. Your project source files stay intact.`,
      confirmLabel: 'Auto-detect',
    })
    if (!ok || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster || savingTemplate.value || detectingTemplate.value) return
  }
  const seq = ++templateActionSeq
  detectingTemplate.value = true
  try {
    const res = await setProjectTemplate(props.api.ctx, targetProject, { auto: true })
    if (seq !== templateActionSeq || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return
    const applied = res.template
    if (applied) {
      selectedTemplate.value = applied
      fallbackTemplate.value = applied
      projectView.value = projectView.value
        ? { ...projectView.value, template: applied }
        : { name: targetProject, displayName: displayName.value || targetProject, createdAt: '', template: applied }
      await props.store.refresh('projects')
      if (seq !== templateActionSeq || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return
      emit('template-changed', applied)
      toast(
        'ok',
        res.source === 'fallback'
          ? `Defaulted to ${applied}.`
          : `Auto-detected template ${applied}.`,
      )
    }
  } catch (err) {
    if (seq === templateActionSeq && !unmounted && props.projectName === targetProject && props.api.cluster === targetCluster) {
      toast('error', err instanceof Error ? err.message : 'Could not auto-detect project template.')
    }
  } finally {
    if (seq === templateActionSeq) detectingTemplate.value = false
  }
}

async function saveMonorepo(): Promise<void> {
  const targetProject = props.projectName
  const targetCluster = props.api.cluster
  if (!targetProject || !monorepoLoaded.value || savingMonorepo.value || !isMonorepoDirty.value) return
  const seq = ++monorepoSaveSeq
  savingMonorepo.value = true
  const targetUID = uid.value || undefined
  const savingHasRepository = hasRepository.value
  const savedSnapshot = monorepoSnapshot()
  const includePaths = parsePathList(repoIncludePaths.value)
  const watchPaths = parsePathList(devWatchPaths.value)
  const hasDevOverrides = Boolean(devInstallCommand.value.trim() || devStartCommand.value.trim() || watchPaths.length)
  try {
    const patch = {
      ...(savingHasRepository
        ? {
            branch: repoBranch.value.trim() || null,
            path: repoPath.value.trim() || '.',
            includePaths: includePaths.length ? includePaths : null,
            publishMode: repoPublishMode.value,
            baseBranch: repoPublishMode.value === 'pullRequest' ? (repoBaseBranch.value.trim() || null) : null,
            workflowFile: repoWorkflowFile.value.trim() || null,
            packagePrefix: repoPackagePrefix.value.trim() || null,
          }
        : {}),
      development: hasDevOverrides
        ? {
            installCommand: devInstallCommand.value.trim() || null,
            startCommand: devStartCommand.value.trim() || null,
            watchPaths: watchPaths.length ? watchPaths : null,
          }
        : null,
    }
    await updateProjectMonorepoConfig(props.api.ctx, targetProject, patch, targetUID)
    if (seq !== monorepoSaveSeq || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return
    initialMonorepoSnapshot.value = savedSnapshot
    await props.store.refresh('projects')
    if (seq !== monorepoSaveSeq || unmounted || props.projectName !== targetProject || props.api.cluster !== targetCluster) return
    toast('ok', 'Repository and development settings updated.')
    void load()
  } catch (err) {
    if (seq === monorepoSaveSeq && !unmounted && props.projectName === targetProject && props.api.cluster === targetCluster) {
      toast('error', err instanceof Error ? err.message : 'Could not save repository settings.')
    }
  } finally {
    if (seq === monorepoSaveSeq && !unmounted && props.projectName === targetProject && props.api.cluster === targetCluster) {
      savingMonorepo.value = false
    }
  }
}

async function save(): Promise<void> {
  const targetProject = props.projectName
  if (!targetProject || saving.value || !displayName.value.trim() || !isDirty.value) return
  saving.value = true
  const nextName = displayName.value.trim()
  const nextDesc = description.value.trim()
  const targetUID = uid.value || undefined
  try {
    await updateProjectDetails(props.api.ctx, targetProject, {
      displayName: nextName,
      description: nextDesc,
    }, targetUID)
    if (unmounted) return
    if (props.projectName === targetProject) {
      initialDisplayName.value = nextName
      initialDescription.value = nextDesc
    }
    await props.store.refresh('projects')
    if (unmounted) return
    toast('ok', 'Project details updated.')
  } catch (err) {
    if (!unmounted) toast('error', err instanceof Error ? err.message : 'Could not save project.')
  } finally {
    if (!unmounted) saving.value = false
  }
}

async function remove(): Promise<void> {
  const targetProject = props.projectName
  if (!targetProject || deleting.value) return
  const label = displayName.value || targetProject
  const targetUID = uid.value || undefined
  const ok = await confirmDialog({
    title: `Delete project “${label}”?`,
    message: 'This deletes the Project CR and its preview/production runtime.',
    danger: true,
    confirmLabel: 'Delete project',
  })
  if (!ok || unmounted || props.projectName !== targetProject) return
  deleting.value = true
  try {
    await deleteProject(props.api.ctx, targetProject, targetUID)
    if (unmounted) return
    await props.store.refresh('projects')
    if (unmounted) return
    if (props.projectName === targetProject) {
      emit('deleted')
    }
    toast('ok', `Deleted project ${targetProject}.`)
  } catch (err) {
    if (!unmounted) toast('error', err instanceof Error ? err.message : 'Could not delete project.')
  } finally {
    if (!unmounted) deleting.value = false
  }
}
</script>

<template>
  <AIWorkbenchPane
    title="Project Settings"
    :description="`Manage identity, source runtime, and lifecycle for ${projectName}.`"
  >
    <InlineNotification
      v-if="loadError"
      tone="error"
      title="Could not load project settings"
      :message="loadError"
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
    <p v-if="syncConflict && safePullRequestURL" class="muted agents-kv-sub">
      Review conflict PR:
      <a :href="safePullRequestURL" target="_blank" rel="noopener noreferrer">
        <code>{{ projectView?.sourceWorkspace?.pullRequestRef || safePullRequestURL }}</code>
      </a>
    </p>
    <InlineNotification
      v-if="sourceWorkspaceConditionError"
      tone="warning"
      title="SourceWorkspace attention needed"
      :message="sourceWorkspaceConditionError"
      action-label="Refresh"
      @action="load"
    />

    <AgentsWorkbenchSection title="Project identity" description="Human-readable name and summary shown in Projects and Threads.">
      <form class="agents-project-form" @submit.prevent="save">
        <div class="agents-project-kv">
          <div class="agents-project-kv__row">
            <span class="agents-project-kv__label">Resource slug</span>
            <code>{{ projectName }}</code>
          </div>
        </div>

        <label class="agents-project-field">
          <span class="agents-project-field__label">Display name</span>
          <input v-model="displayName" type="text" class="k-input" required placeholder="Project name" />
        </label>

        <label class="agents-project-field">
          <span class="agents-project-field__label">Description</span>
          <textarea
            v-model="description"
            rows="3"
            class="k-input agents-project-textarea"
            placeholder="Describe what this project builds or serves"
          />
        </label>

        <div class="agents-form-actions">
          <button
            type="submit"
            class="k-btn k-btn--primary"
            :disabled="saving || loading || !displayName.trim() || !isDirty"
          >
            <Loader2 v-if="saving" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Check v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ saving ? 'Saving…' : 'Save details' }}</span>
          </button>
        </div>
      </form>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection title="Source &amp; runtime" description="Current template, connected Git repository, and deployment state.">
      <template #actions>
        <StatusBadge :status="statusBadge.label" :tone="statusBadge.tone" />
      </template>
      <div class="agents-project-kv">
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Template</span>
          <span v-if="currentTemplate" class="agents-project-kv__value">
            <code>{{ currentTemplate }}</code>
            <span v-if="currentTemplateMeta?.displayName && currentTemplateMeta.displayName !== currentTemplate" class="muted agents-kv-sub">
              {{ currentTemplateMeta.displayName }}
            </span>
          </span>
          <StatusBadge v-else status="None selected" tone="warning" />
        </div>
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Repository</span>
          <span v-if="projectView?.repository?.ref" class="agents-project-kv__value">
            <code>{{ projectView.repository.ref }}</code>
            <span v-if="repoBranch || repoPath !== '.'" class="muted agents-kv-sub">
              {{ [repoBranch ? `branch: ${repoBranch}` : '', repoPath ? `path: ${repoPath}` : ''].filter(Boolean).join(' · ') }}
            </span>
          </span>
          <span v-else class="muted">Not connected</span>
        </div>
        <div v-if="sourceWorkspaceRef" class="agents-project-kv__row">
          <span class="agents-project-kv__label">SourceWorkspace</span>
          <span class="agents-project-kv__value">
            <code>{{ sourceWorkspaceRef }}</code>
            <span v-if="projectView?.sourceWorkspace?.headCommitSHA" class="muted agents-kv-sub">
              {{ projectView.sourceWorkspace.headCommitSHA.slice(0, 7) }}
            </span>
            <span v-if="attachedProjectCount > 1" class="muted agents-kv-sub">
              · {{ attachedProjectCount }} attached projects
            </span>
          </span>
        </div>
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Source revision</span>
          <span class="agents-project-kv__mono">{{ projectView?.sourceRevision ?? '—' }}</span>
        </div>
      </div>

      <form class="agents-project-form agents-project-template-form" @submit.prevent="applyTemplate">
        <InlineNotification
          v-if="templatesError"
          tone="error"
          :message="templatesError"
          action-label="Retry"
          @action="load"
        />
        <div class="agents-project-field">
          <span class="agents-project-field__label">Development template</span>
          <FormSelect
            v-model="selectedTemplate"
            :options="templateOptions"
            :disabled="loading || savingTemplate || detectingTemplate || !templates.length"
            :placeholder="loading ? 'Loading templates…' : 'Select a development template'"
            aria-label="Development template"
          />
          <p v-if="selectedTemplateMeta?.description" class="muted agents-kv-sub">
            {{ selectedTemplateMeta.description }}
          </p>
          <p v-else-if="!currentTemplate" class="muted agents-kv-sub">
            Select a template to start this project's development sandbox and live preview. Existing files stay untouched.
          </p>
        </div>

        <div class="agents-form-actions">
          <button
            type="submit"
            class="k-btn"
            :class="currentTemplate ? 'k-btn--ghost' : 'k-btn--primary'"
            :disabled="!canApplyTemplate"
          >
            <Loader2 v-if="savingTemplate" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Layers v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ savingTemplate ? 'Applying…' : currentTemplate ? 'Switch template' : 'Apply template' }}</span>
          </button>
          <button
            type="button"
            class="k-btn k-btn--ghost"
            :disabled="loading || savingTemplate || detectingTemplate"
            @click="autoDetectTemplate"
          >
            <Loader2 v-if="detectingTemplate" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Sparkles v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ detectingTemplate ? 'Detecting…' : 'Auto-detect' }}</span>
          </button>
        </div>
      </form>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection
      title="Monorepo &amp; development overrides"
      description="Configure repository subpath scoping, publish mode, CI workflow disambiguation, and sandbox command overrides."
    >
      <form class="agents-project-form" data-monorepo-settings-form @submit.prevent="saveMonorepo">
        <div class="agents-monorepo-grid">
          <template v-if="hasRepository">
            <label class="agents-project-field">
              <span class="agents-project-field__label">Branch</span>
              <input v-model="repoBranch" type="text" class="k-input mono" placeholder="Default branch" />
            </label>
            <label class="agents-project-field">
              <span class="agents-project-field__label">Project path</span>
              <input v-model="repoPath" type="text" class="k-input mono" placeholder=". or apps/web" />
            </label>
            <label class="agents-project-field agents-monorepo-grid__full">
              <span class="agents-project-field__label">Shared includePaths (one per line or comma-separated)</span>
              <textarea
                v-model="repoIncludePaths"
                rows="2"
                class="k-input agents-project-textarea mono"
                placeholder="pnpm-workspace.yaml&#10;packages/ui/**"
              />
            </label>
            <div class="agents-project-field">
              <span class="agents-project-field__label">Publish mode</span>
              <FormSelect
                v-model="repoPublishMode"
                :options="publishModeOptions"
                :disabled="loading || savingMonorepo"
                aria-label="Publish mode"
              />
            </div>
            <label v-if="repoPublishMode === 'pullRequest'" class="agents-project-field">
              <span class="agents-project-field__label">Pull request base branch</span>
              <input v-model="repoBaseBranch" type="text" class="k-input mono" placeholder="main" />
            </label>
            <label class="agents-project-field">
              <span class="agents-project-field__label">CI workflow file</span>
              <input v-model="repoWorkflowFile" type="text" class="k-input mono" placeholder=".github/workflows/build.yaml" />
            </label>
            <label class="agents-project-field">
              <span class="agents-project-field__label">GHCR package prefix</span>
              <input v-model="repoPackagePrefix" type="text" class="k-input mono" placeholder="repo/project" />
            </label>
          </template>
          <p v-else class="muted agents-kv-sub agents-monorepo-grid__full">
            Connect a Git repository to configure branch, subpath, includePaths, publish mode, and CI workflow settings.
          </p>
          <label class="agents-project-field">
            <span class="agents-project-field__label">Install command override</span>
            <input v-model="devInstallCommand" type="text" class="k-input mono" placeholder="Template default" />
          </label>
          <label class="agents-project-field">
            <span class="agents-project-field__label">Start command override</span>
            <input v-model="devStartCommand" type="text" class="k-input mono" placeholder="Template default" />
          </label>
          <label class="agents-project-field agents-monorepo-grid__full">
            <span class="agents-project-field__label">Extra watchPaths (one per line or comma-separated)</span>
            <textarea
              v-model="devWatchPaths"
              rows="2"
              class="k-input agents-project-textarea mono"
              placeholder="packages/ui/**"
            />
          </label>
        </div>

        <div class="agents-form-actions">
          <button
            type="submit"
            class="k-btn k-btn--primary"
            :disabled="savingMonorepo || loading || !monorepoLoaded || !isMonorepoDirty"
            data-monorepo-settings-save
          >
            <Loader2 v-if="savingMonorepo" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Check v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ savingMonorepo ? 'Saving…' : (hasRepository ? 'Save repository settings' : 'Save development overrides') }}</span>
          </button>
        </div>
      </form>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection
      title="Thread affinity"
      description="Unlinking returns this thread to a plain conversation without deleting the Project."
    >
      <template #actions>
        <button type="button" class="k-btn k-btn--ghost" @click="emit('unlink')">
          <Unlink :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span>Unlink thread</span>
        </button>
      </template>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection
      title="Delete project"
      description="Permanently removes the Project resource and its preview and production environments."
    >
      <div class="agents-form-actions">
        <button type="button" class="k-btn k-btn--danger-solid" :disabled="deleting" @click="remove">
          <Loader2 v-if="deleting" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
          <Trash2 v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ deleting ? 'Deleting…' : 'Delete project' }}</span>
        </button>
      </div>
    </AgentsWorkbenchSection>
  </AIWorkbenchPane>
</template>
