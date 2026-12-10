<script setup lang="ts">
// The workbench's Project Settings tab: v1's settings pane (project details,
// Git, the development runtime template and preview access, deleting the
// project), with what the v2 Project carries besides: its memory (goals,
// requirements, constraints), its environments, its model (spec.model, or
// Automatic), and its identity (the ServiceAccount the add-on gives it and
// grants the use of that model), and Railgrid Auth (ProjectAuthentication).
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Check, ChevronRight, Cpu, Globe, KeyRound, LayoutTemplate, Loader2, Lock, Trash2 } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import AIWorkbenchSection from '@portal/agentkit/AIWorkbenchSection.vue'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { api, type ModelCR, type ProjectCR } from '../api'
import { addonPageHref, followAddonLink } from '../api/client'
import GitConnectionSettings from '../GitConnectionSettings.vue'
import ProjectAuthentication from '../ProjectAuthentication.vue'
import { errorText } from '../format'
import { memoryFromDrafts, memoryToDrafts, type MemoryDrafts } from '../memory'
import { modelLabel, modelReady } from '../models'
import type { DevelopmentTemplate, Project, ProjectPreviewAccess, RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext; project: Project; projectObject: ProjectCR | null; assistantBusy?: boolean }>()
// object-updated: this pane wrote the Project object (spec.model).
const emit = defineEmits<{ refreshed: [project: Project]; deleted: []; 'reload-object': []; 'object-updated': [object: ProjectCR] }>()

let unmounted = false

// ---- project details -----------------------------------------------------------

const name = ref(props.project.displayName)
const description = ref(props.project.description ?? '')
const saving = ref(false)
const settingsError = ref<string | null>(null)
const settingsStatus = ref<string | null>(null)

async function saveProjectSettings() {
  if (!props.project.uid || !name.value.trim()) return
  const targetName = props.project.name
  const targetUID = props.project.uid
  saving.value = true
  settingsError.value = null
  settingsStatus.value = null
  try {
    const project = await api.updateProjectDetails(props.ctx, targetName, { displayName: name.value.trim(), description: description.value.trim() }, targetUID)
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    emit('refreshed', project)
    settingsStatus.value = 'Project details saved.'
    toast('ok', 'Project details saved.')
  } catch (e) {
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    settingsError.value = errorText(e, 'Could not save the project.')
  } finally {
    if (!unmounted && targetName === props.project.name && targetUID === props.project.uid) saving.value = false
  }
}

// ---- model ------------------------------------------------------------------------
//
// spec.model is a person's choice of the Model the assistant runs on;
// Automatic clears it and the controller assigns one (status.model: the
// Studio's default, else the workspace's default, else the first Ready).
// Changing it re-runs the project's setup: the assistant waits until the
// project may use the new model (projectReadiness.ts).

const modelChoices = ref<ModelCR[]>([])
const modelChoicesLoading = ref(false)
const modelChoicesError = ref<string | null>(null)
const modelBusy = ref(false)
const modelError = ref<string | null>(null)
const modelStatus = ref<string | null>(null)
const chosenModel = computed(() => props.projectObject?.spec?.model?.trim() ?? '')
const assignedModel = computed(() => props.projectObject?.status?.model?.trim() ?? '')
const modelAssignedCondition = computed(() => props.projectObject?.status?.conditions?.find((condition) => condition.type === 'ModelAssigned') ?? null)
const modelSummary = computed(() => chosenModel.value || (assignedModel.value ? `Automatic · ${assignedModel.value}` : 'Automatic'))

async function loadModelChoices() {
  modelChoicesLoading.value = true
  modelChoicesError.value = null
  try {
    const list = await api.listModels(props.ctx)
    if (unmounted) return
    modelChoices.value = [...list].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))
  } catch (e) {
    modelChoicesError.value = errorText(e, 'Could not list models.')
  } finally {
    modelChoicesLoading.value = false
  }
}

async function changeProjectModel(event: Event) {
  const select = event.target as HTMLSelectElement
  const next = select.value
  select.value = chosenModel.value
  if (next === chosenModel.value || modelBusy.value || !props.project.uid) return
  const targetName = props.project.name
  const targetUID = props.project.uid
  modelBusy.value = true
  modelError.value = null
  modelStatus.value = null
  try {
    const object = await api.setProjectModel(props.ctx, targetName, next, targetUID)
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    emit('object-updated', object)
    modelStatus.value = next
      ? `The project now runs on ${next}. The assistant waits until the project may use it.`
      : 'The project’s model is assigned automatically again.'
    toast('ok', next ? `Project model set to ${next}.` : 'Project model set to Automatic.')
  } catch (e) {
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    modelError.value = errorText(e, 'Could not change the project’s model.')
  } finally {
    if (!unmounted && targetName === props.project.name && targetUID === props.project.uid) modelBusy.value = false
  }
}

// ---- Git ------------------------------------------------------------------------

const gitOpen = ref(!props.project.repository?.ref)

function onGitConnected(project: Project) {
  emit('refreshed', project)
}

// ---- development ------------------------------------------------------------------

const templates = ref<DevelopmentTemplate[]>([])
const templatesLoading = ref(false)
const templatesError = ref<string | null>(null)
const templateBusy = ref(false)
const templateError = ref<string | null>(null)
const templateStatus = ref<string | null>(null)
const selectedTemplate = computed(() => templates.value.find((template) => template.name === props.project.template) ?? null)

let templatesSerial = 0
let templateSaveSerial = 0

async function loadTemplates() {
  const serial = ++templatesSerial
  const targetName = props.project.name
  const targetUID = props.project.uid
  templatesLoading.value = true
  templatesError.value = null
  try {
    const list = await api.listDevelopmentTemplates(props.ctx)
    if (serial !== templatesSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    templates.value = list
  } catch (e) {
    if (serial !== templatesSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    templatesError.value = errorText(e, 'Could not load templates.')
  } finally {
    if (serial === templatesSerial && !unmounted) templatesLoading.value = false
  }
}

async function changeDevelopmentTemplate(event: Event) {
  const select = event.target as HTMLSelectElement
  const template = select.value
  select.value = props.project.template ?? ''
  if (!template || template === props.project.template || templateBusy.value) return
  const targetName = props.project.name
  const targetUID = props.project.uid
  const confirmed = await confirmDialog({
    title: `Switch to the "${template}" template?`,
    message: 'The current development instance will be replaced (your code stays in the workspace and git).',
    confirmLabel: 'Switch',
  })
  if (!confirmed || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
  const serial = ++templateSaveSerial
  templateBusy.value = true
  templateError.value = null
  templateStatus.value = null
  try {
    const result = await api.setProjectTemplate(props.ctx, targetName, template)
    if (serial !== templateSaveSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    try {
      const updated = await api.getProject(props.ctx, targetName)
      if (serial !== templateSaveSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
      emit('refreshed', updated)
    } catch {
      if (serial !== templateSaveSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
      emit('refreshed', { ...props.project, template: result.template })
    }
    templateStatus.value = `Development environment is switching to the ${result.template} template.`
    toast('ok', `Switched template to ${result.template}.`)
  } catch (e) {
    if (serial !== templateSaveSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    templateError.value = errorText(e)
  } finally {
    if (serial === templateSaveSerial && !unmounted) templateBusy.value = false
  }
}

const previewAccess = ref<ProjectPreviewAccess | null>(null)
const previewAccessBusy = ref(false)
const previewAccessError = ref<string | null>(null)
const previewModes = computed(() => selectedTemplate.value?.previewAccessModes ?? [])
const previewAccessConfigurable = computed(() => Boolean(previewAccess.value?.supported) || (previewModes.value.includes('private') && previewModes.value.includes('public')))
const previewDesired = computed<'private' | 'public'>(() => (previewAccess.value?.mode === 'public' ? 'public' : 'private'))
const previewConverged = computed(() => previewAccess.value?.converged !== false)
const previewSummary = computed(() => {
  if (!previewAccess.value) return previewAccessError.value ? 'Could not confirm access' : 'Checking access…'
  if (previewAccessBusy.value || !previewConverged.value) return 'Updating access…'
  return previewDesired.value === 'public' ? 'Anyone with link' : 'Restricted'
})
let previewTimer: number | undefined
let previewAccessSerial = 0

async function loadPreviewAccess() {
  const serial = ++previewAccessSerial
  const targetName = props.project.name
  const targetUID = props.project.uid
  try {
    const access = await api.getPreviewAccess(props.ctx, targetName)
    if (serial !== previewAccessSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    previewAccess.value = access
    previewAccessError.value = null
    window.clearTimeout(previewTimer)
    if (!unmounted && access && access.converged === false) {
      previewTimer = window.setTimeout(() => { void loadPreviewAccess() }, 4000)
    }
  } catch (e) {
    if (serial !== previewAccessSerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    previewAccessError.value = errorText(e, 'Could not read preview access.')
  }
}

async function changePreviewAccess(event: Event) {
  const select = event.target as HTMLSelectElement
  const requested = select.value === 'public' ? 'public' : 'private'
  select.value = previewDesired.value
  if (requested === previewDesired.value || previewAccessBusy.value) return
  const targetName = props.project.name
  const targetUID = props.project.uid
  if (requested === 'public' && !(await confirmDialog({
    title: 'Make development preview public?',
    message: 'Anyone with the URL will be able to access this mutable app and any data it exposes. This does not grant access to the project or workspace.',
    confirmLabel: 'Make public',
  }))) return
  if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
  previewAccessBusy.value = true
  previewAccessError.value = null
  try {
    const updated = await api.setPreviewAccess(props.ctx, targetName, requested)
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    previewAccess.value = updated
    toast('ok', requested === 'public' ? 'Preview access set to Anyone with link.' : 'Preview access restricted to workspace members.')
    void loadPreviewAccess()
  } catch (e) {
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    previewAccessError.value = errorText(e)
  } finally {
    if (!unmounted && targetName === props.project.name && targetUID === props.project.uid) previewAccessBusy.value = false
  }
}

// ---- memory ------------------------------------------------------------------------

const memoryDrafts = ref<MemoryDrafts>(memoryToDrafts(props.project.memory))
const memorySaving = ref(false)
const memoryError = ref<string | null>(null)
const memoryStatus = ref<string | null>(null)
const memoryDirty = computed(() => JSON.stringify(memoryFromDrafts(memoryDrafts.value)) !== JSON.stringify(memoryFromDrafts(memoryToDrafts(props.project.memory))))
const memorySummary = computed(() => {
  const memory = memoryFromDrafts(memoryToDrafts(props.project.memory))
  const count = memory.goals.length + memory.requirements.length + memory.constraints.length
  return count ? `${count} item${count === 1 ? '' : 's'}` : 'Empty'
})

let memorySerial = 0

async function saveMemory() {
  const targetName = props.project.name
  const targetUID = props.project.uid
  if (!targetUID) return
  const serial = ++memorySerial
  memorySaving.value = true
  memoryError.value = null
  memoryStatus.value = null
  try {
    const project = await api.updateProjectMemory(props.ctx, targetName, memoryFromDrafts(memoryDrafts.value), targetUID)
    if (serial !== memorySerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    emit('refreshed', project)
    memoryStatus.value = 'Memory saved. The assistant reads it on its next turn.'
    toast('ok', 'Project memory saved.')
  } catch (e) {
    if (serial !== memorySerial || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    memoryError.value = errorText(e)
  } finally {
    if (serial === memorySerial && !unmounted) memorySaving.value = false
  }
}

// ---- identity -------------------------------------------------------------------------

const serviceAccount = computed(() => props.projectObject?.status?.serviceAccount ?? null)
const identityCondition = computed(() => props.projectObject?.status?.conditions?.find((condition) => condition.type === 'IdentityReady') ?? null)
// The add-on grants the ServiceAccount the use of the project's model itself
// (PermissionsReady); nothing here grants anything.
const permissionsCondition = computed(() => props.projectObject?.status?.conditions?.find((condition) => condition.type === 'PermissionsReady') ?? null)
const identitySummary = computed(() => {
  if (!serviceAccount.value) return 'Identity not ready'
  if (permissionsCondition.value?.status === 'True') return assignedModel.value ? `use of ${assignedModel.value}` : 'Permissions ready'
  return 'Setting up permissions'
})

// ---- deleting ---------------------------------------------------------------------------

const deleting = ref(false)
const deleteError = ref<string | null>(null)
const deleteButton = ref<HTMLButtonElement | null>(null)

async function requestDelete() {
  const targetName = props.project.name
  const targetDisplayName = props.project.displayName || targetName
  const targetUID = props.project.uid
  if (deleting.value || !targetUID) return
  const confirmed = await confirmDialog({
    title: 'Delete project?',
    message: `Delete ${targetDisplayName}? This removes the App Studio project, its development and production instances, and its conversation history.${props.project.repository?.ref ? ' The connected Git repository is released, not deleted.' : ' No Git repository contains an external copy of its source.'}`,
    confirmLabel: 'Delete project',
    danger: true,
  })
  if (!confirmed || unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
  deleting.value = true
  deleteError.value = null
  try {
    await api.deleteProject(props.ctx, targetName, targetUID)
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    toast('ok', `Deleted ${targetDisplayName}.`)
    emit('deleted')
  } catch (e) {
    if (unmounted || targetName !== props.project.name || targetUID !== props.project.uid) return
    deleteError.value = `Could not delete ${targetDisplayName}: ${errorText(e)}`
  } finally {
    if (!unmounted && targetName === props.project.name && targetUID === props.project.uid) deleting.value = false
  }
}

watch([() => props.project.name, () => props.project.uid] as const, () => {
  window.clearTimeout(previewTimer)
  previewTimer = undefined
  templatesSerial += 1
  templateSaveSerial += 1
  previewAccessSerial += 1
  memorySerial += 1
  templateBusy.value = false
  previewAccessBusy.value = false
  memorySaving.value = false
  deleting.value = false
  name.value = props.project.displayName
  description.value = props.project.description ?? ''
  memoryDrafts.value = memoryToDrafts(props.project.memory)
  void loadTemplates()
  void loadPreviewAccess()
  void loadModelChoices()
}, { immediate: true })

watch(() => props.project.memory, (memory) => { if (!memoryDirty.value) memoryDrafts.value = memoryToDrafts(memory) })

onBeforeUnmount(() => {
  unmounted = true
  window.clearTimeout(previewTimer)
})
</script>

<template>
  <AIWorkbenchPane id="project-settings-pane-project" title="Project Settings" description="Manage project details, identity and preview access." aria-label="Project settings" tabindex="-1">
    <AIWorkbenchSection title="Project" description="Update the project name and description shown in App Studio.">
      <form class="grid gap-3" @submit.prevent="saveProjectSettings">
        <label class="grid gap-1.5">
          <span class="text-[12px] font-medium text-text-secondary">Name</span>
          <input v-model="name" class="k-input min-w-0" placeholder="Project name" :disabled="saving" />
        </label>
        <label class="grid gap-1.5">
          <span class="text-[12px] font-medium text-text-secondary">Description</span>
          <textarea v-model="description" class="k-input min-h-[88px] min-w-0 resize-y leading-5" placeholder="Describe this project" :disabled="saving" />
        </label>
        <InlineNotification v-if="settingsError || settingsStatus" :tone="settingsError ? 'error' : 'success'" :message="settingsError || settingsStatus || ''" />
        <div class="flex justify-end">
          <button class="k-btn k-btn--primary" :disabled="saving || !project.uid || !name.trim()" title="Save project details">
            <Loader2 v-if="saving" class="h-4 w-4 animate-spin" :stroke-width="1.75" />
            <Check v-else class="h-4 w-4" :stroke-width="1.75" />
            Save project
          </button>
        </div>
      </form>
    </AIWorkbenchSection>

    <AIWorkbenchSection title="Model" heading-id="project-model-heading" disclosure :summary="modelSummary" description="The model the project’s assistant runs on. A thread can still pick another one in the composer.">
      <label class="grid max-w-sm gap-1.5">
        <span class="text-[12px] font-medium text-text-secondary">Project model</span>
        <span class="relative block">
          <Loader2 v-if="modelChoicesLoading || modelBusy" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 animate-spin text-text-muted" :stroke-width="1.75" />
          <Cpu v-else class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
          <select
            :value="chosenModel"
            class="k-input appearance-none pl-9 pr-9 disabled:cursor-not-allowed disabled:opacity-60"
            aria-describedby="project-model-hint"
            data-project-model
            :disabled="modelChoicesLoading || modelBusy || !project.uid"
            @change="changeProjectModel"
          >
            <option value="">{{ assignedModel && !chosenModel ? `Automatic (${assignedModel})` : 'Automatic' }}</option>
            <option v-if="chosenModel && !modelChoices.some((model) => model.metadata.name === chosenModel)" :value="chosenModel">{{ chosenModel }} (not found)</option>
            <option v-for="model in modelChoices" :key="model.metadata.name" :value="model.metadata.name">{{ modelLabel(model) }}{{ modelReady(model) ? '' : ' (not ready)' }}</option>
          </select>
          <ChevronRight class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 rotate-90 text-text-muted" :stroke-width="1.75" />
        </span>
      </label>
      <p id="project-model-hint" class="text-[12px] leading-5 text-text-muted">Automatic uses the Studio’s default model, else the workspace’s default, else the first ready model.</p>
      <p v-if="!modelChoicesLoading && !modelChoices.length && !modelChoicesError" class="text-[12px] text-text-muted">No models in this workspace. <a :href="addonPageHref(ctx, 'ai', 'models')" class="text-accent underline underline-offset-2" @click="followAddonLink(ctx, 'ai', 'models', $event)">Add one with the AI add-on</a>.</p>
      <p v-if="modelAssignedCondition && modelAssignedCondition.status === 'False'" class="rounded-lg border border-warning/30 bg-warning-subtle px-3 py-2 text-[12px] text-text-primary" role="status">
        {{ modelAssignedCondition.message || 'No model can be assigned to the project.' }}
        <a :href="addonPageHref(ctx, 'ai', 'models')" class="ml-1 text-accent underline underline-offset-2" @click="followAddonLink(ctx, 'ai', 'models', $event)">Open models</a>
      </p>
      <p v-if="modelChoicesError" class="rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert">{{ modelChoicesError }}</p>
      <InlineNotification v-if="modelError || modelStatus" :tone="modelError ? 'error' : 'success'" :message="modelError || modelStatus || ''" />
    </AIWorkbenchSection>

    <GitConnectionSettings :key="project.name" v-model:open="gitOpen" :ctx="ctx" :project="project" @connected="onGitConnected" />

    <ProjectAuthentication :key="project.uid || project.name" :ctx="ctx" :project="project" />

    <AIWorkbenchSection title="Development" description="Configure the development runtime and who can access its preview." aria-label="Development settings">
      <AIWorkbenchSection title="Runtime template" heading-id="development-template-heading" disclosure :summary="selectedTemplate?.displayName || project.template || 'Not selected'">
        <label class="grid max-w-sm gap-1.5">
          <span class="text-[12px] font-medium text-text-secondary">Runtime template</span>
          <span class="relative block">
            <Loader2 v-if="templatesLoading || templateBusy" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 animate-spin text-text-muted" :stroke-width="1.75" />
            <LayoutTemplate v-else class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
            <select
              :value="project.template || ''"
              class="k-input appearance-none pl-9 pr-9 disabled:cursor-not-allowed disabled:opacity-60"
              aria-describedby="development-template-hint"
              :disabled="templatesLoading || templateBusy || assistantBusy || templates.length === 0"
              @change="changeDevelopmentTemplate"
            >
              <option v-if="!project.template" value="" disabled>Select a template</option>
              <option v-if="project.template && !templates.some((template) => template.name === project.template)" :value="project.template">{{ project.template }}</option>
              <option v-for="template in templates" :key="template.name" :value="template.name">{{ template.displayName || template.name }}</option>
            </select>
            <ChevronRight class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 rotate-90 text-text-muted" :stroke-width="1.75" />
          </span>
        </label>
        <p id="development-template-hint" class="text-[12px] leading-5 text-text-muted">Choose the runtime used for development. Changing it replaces the running development instance while preserving workspace and Git files.</p>
        <p v-if="assistantBusy" class="text-[12px] leading-5 text-text-muted">Wait for or stop the active assistant run before changing templates.</p>
        <div v-if="templatesError" class="flex flex-wrap items-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert">
          <span>{{ templatesError }}</span>
          <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadTemplates">Retry</button>
        </div>
        <div
          v-if="templateError || templateStatus"
          class="rounded-lg border px-3 py-2 text-[12px]"
          :class="templateError ? 'border-danger/30 bg-danger-subtle text-danger' : 'border-success/30 bg-success-subtle text-success'"
          :role="templateError ? 'alert' : 'status'"
          aria-live="polite"
        >{{ templateError || templateStatus }}</div>
      </AIWorkbenchSection>
      <AIWorkbenchSection v-if="previewAccessConfigurable" title="Preview access" heading-id="development-preview-access-heading" disclosure :summary="previewSummary">
        <label class="grid max-w-sm gap-1.5">
          <span class="text-[12px] font-medium text-text-secondary">Visibility</span>
          <span class="relative block">
            <Loader2 v-if="previewAccessBusy || !previewConverged" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 animate-spin text-text-muted" :stroke-width="1.75" />
            <Globe v-else-if="previewDesired === 'public'" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
            <Lock v-else class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
            <select
              :value="previewDesired"
              class="k-input appearance-none pl-9 pr-9 disabled:cursor-not-allowed disabled:opacity-60"
              aria-describedby="development-preview-access-hint"
              :disabled="previewAccessBusy || !previewConverged || assistantBusy"
              @change="changePreviewAccess($event)"
            >
              <option value="private">Restricted</option>
              <option value="public">Anyone with link</option>
            </select>
            <ChevronRight class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 rotate-90 text-text-muted" :stroke-width="1.75" />
          </span>
        </label>
        <p id="development-preview-access-hint" class="text-[12px] leading-5 text-text-muted">Workspace members can open a restricted preview. A public preview exposes the running app to anyone with its URL without granting project access.</p>
        <p v-if="previewAccess?.url" class="flex min-w-0 items-center gap-2 text-[12px] text-text-secondary"><span class="shrink-0">Preview URL</span><CopyValue :value="previewAccess.url" label="Copy preview URL" /></p>
        <p v-if="previewAccessBusy || !previewConverged" class="text-[11px] text-text-muted" role="status" aria-live="polite">Updating access…</p>
        <p v-if="previewAccessError" class="rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert">{{ previewAccessError }}</p>
      </AIWorkbenchSection>
    </AIWorkbenchSection>

    <AIWorkbenchSection title="Memory" disclosure :summary="memorySummary" description="What the assistant keeps in mind for this project: one item per line.">
      <form class="grid gap-3" @submit.prevent="saveMemory">
        <label v-for="field in (['goals', 'requirements', 'constraints'] as const)" :key="field" class="grid gap-1.5">
          <span class="text-[12px] font-medium capitalize text-text-secondary">{{ field }}</span>
          <textarea v-model="memoryDrafts[field]" class="k-input min-h-[72px] min-w-0 resize-y font-mono text-[12px] leading-5" :disabled="memorySaving" :placeholder="field === 'goals' ? 'What the app is for' : field === 'requirements' ? 'What it must do' : 'What it must not do or depend on'" />
        </label>
        <InlineNotification v-if="memoryError || memoryStatus" :tone="memoryError ? 'error' : 'success'" :message="memoryError || memoryStatus || ''" />
        <div class="flex justify-end">
          <button class="k-btn k-btn--primary" :disabled="memorySaving || !memoryDirty || !project.uid">
            <Loader2 v-if="memorySaving" class="h-4 w-4 animate-spin" :stroke-width="1.75" />
            <Check v-else class="h-4 w-4" :stroke-width="1.75" />
            Save memory
          </button>
        </div>
      </form>
    </AIWorkbenchSection>

    <AIWorkbenchSection title="Environments" disclosure :summary="project.environments?.length ? `${project.environments.length} environment${project.environments.length === 1 ? '' : 's'}` : 'None yet'" description="Where this project runs: each environment's bindings to other add-ons' objects.">
      <p v-if="!project.environments?.length" class="text-[12px] text-text-muted">No environments yet. Choosing a runtime template creates the development environment; deploying creates production.</p>
      <ul v-else class="grid gap-2">
        <li v-for="environment in project.environments" :key="environment.name" class="grid gap-1.5 rounded-md border border-border-subtle bg-surface px-3 py-2">
          <div class="flex flex-wrap items-center gap-2">
            <span class="text-[13px] font-semibold text-text-primary">{{ environment.name }}</span>
            <span v-if="environment.mode" class="k-badge k-badge--muted k-badge--label">{{ environment.mode }}</span>
            <StatusBadge class="ml-auto" :status="environment.phase || 'Pending'" />
          </div>
          <ul v-if="environment.bindings?.length" class="grid gap-1 text-[12px]">
            <li v-for="binding in environment.bindings" :key="binding.name" class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-text-secondary">
              <span class="font-medium text-text-primary">{{ binding.name }}</span>
              <span v-if="binding.resourceRef" class="font-mono text-[11px]">{{ binding.resourceRef.kind }}/{{ binding.resourceRef.name }}</span>
              <span v-else-if="binding.provider" class="font-mono text-[11px]">{{ binding.provider }}</span>
              <span v-if="binding.phase" class="text-[11px]">· {{ binding.phase }}</span>
              <a v-if="binding.url" :href="binding.url" target="_blank" rel="noopener noreferrer" class="min-w-0 truncate font-mono text-[11px] text-accent hover:underline">{{ binding.url }}</a>
            </li>
          </ul>
        </li>
      </ul>
    </AIWorkbenchSection>

    <AIWorkbenchSection title="Identity" disclosure :summary="identitySummary" description="The project's own ServiceAccount: what its assistant and workloads act as. The add-on grants it the use of the project's model itself.">
      <div v-if="!serviceAccount" class="grid gap-1 text-[12px] text-text-secondary" role="status">
        <span>The project's identity is being created.</span>
        <span v-if="identityCondition?.message" class="text-text-muted">{{ identityCondition.reason }}: {{ identityCondition.message }}</span>
      </div>
      <dl v-else class="grid gap-2 text-[12px]">
        <div class="grid gap-1"><dt class="text-text-muted">ServiceAccount</dt><dd class="min-w-0"><CopyValue :value="`${serviceAccount.namespace || 'default'}/${serviceAccount.name}`" label="Copy ServiceAccount" /></dd></div>
        <div v-if="identityCondition" class="grid gap-1"><dt class="text-text-muted">Status</dt><dd><StatusBadge :status="identityCondition.status === 'True' ? 'Ready' : identityCondition.reason || 'Pending'" :tone="identityCondition.status === 'True' ? 'success' : 'warning'" /></dd></div>
        <div class="grid gap-1">
          <dt class="flex items-center gap-1.5 text-text-muted"><KeyRound class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Permissions</dt>
          <dd class="grid gap-1">
            <StatusBadge :status="permissionsCondition?.status === 'True' ? 'Ready' : permissionsCondition?.reason || 'Pending'" :tone="permissionsCondition?.status === 'True' ? 'success' : 'warning'" />
            <span v-if="permissionsCondition?.message" class="text-text-muted">{{ permissionsCondition.message }}</span>
          </dd>
        </div>
      </dl>
    </AIWorkbenchSection>

    <AIWorkbenchSection
      title="Delete project"
      :description="project.repository?.ref
        ? 'Remove this App Studio project without deleting its associated repository resource.'
        : 'Remove this App Studio project. No Git repository contains an external copy of its source.'"
    >
      <template #actions>
        <button ref="deleteButton" type="button" class="k-btn k-btn--danger-solid" :aria-busy="deleting || undefined" :disabled="deleting || !project.uid" @click="requestDelete">
          <Loader2 v-if="deleting" class="h-4 w-4 animate-spin" :stroke-width="1.75" aria-hidden="true" />
          <Trash2 v-else class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
          {{ deleting ? 'Deleting…' : 'Delete project' }}
        </button>
      </template>
      <ResourceDeleteFailure
        v-if="deleteError"
        :title="deleteError"
        message="Confirm the deletion to try again."
        :return-focus="deleteButton"
        retry-label="Retry deletion"
        @retry="requestDelete"
        @dismiss="deleteError = null"
      />
    </AIWorkbenchSection>
  </AIWorkbenchPane>
</template>
