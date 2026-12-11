<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Check, Loader2, Trash2, Unlink } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import {
  deleteProject,
  getProjectObject,
  getProjectView,
  projectStatusTag,
  updateProjectDetails,
  type ProjectView,
} from '../../projectsApi'
import type { AppStore } from '../../store'
import AgentsWorkbenchSection from '../AgentsWorkbenchSection.vue'

const props = defineProps<{ store: AppStore; api: ApiClient; projectName: string }>()
const emit = defineEmits<{ unlink: []; deleted: [] }>()

const displayName = ref('')
const description = ref('')
const initialDisplayName = ref('')
const initialDescription = ref('')
const uid = ref('')
const projectView = ref<ProjectView | null>(null)
const loading = ref(false)
const saving = ref(false)
const deleting = ref(false)

let loadSerial = 0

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

async function load(): Promise<void> {
  if (!props.projectName) return
  const targetProject = props.projectName
  const serial = ++loadSerial
  loading.value = true
  try {
    const [objRes, viewRes] = await Promise.allSettled([
      getProjectObject(props.api.ctx, targetProject),
      getProjectView(props.api.ctx, targetProject),
    ])
    if (serial !== loadSerial || props.projectName !== targetProject) return

    if (objRes.status === 'fulfilled') {
      const obj = objRes.value
      uid.value = obj.metadata.uid ?? ''
      const nextName = (obj.spec?.displayName ?? targetProject).trim()
      const nextDesc = (obj.spec?.description ?? '').trim()
      displayName.value = nextName
      description.value = nextDesc
      initialDisplayName.value = nextName
      initialDescription.value = nextDesc
    } else {
      const summary = props.store.project(targetProject)
      if (summary) {
        uid.value = summary.uid ?? ''
        const nextName = summary.displayName.trim()
        const nextDesc = (summary.description ?? '').trim()
        displayName.value = nextName
        description.value = nextDesc
        initialDisplayName.value = nextName
        initialDescription.value = nextDesc
      }
    }

    if (viewRes.status === 'fulfilled') {
      projectView.value = viewRes.value
    } else {
      projectView.value = null
    }
  } finally {
    if (serial === loadSerial && props.projectName === targetProject) {
      loading.value = false
    }
  }
}

watch(() => props.projectName, () => {
  loadSerial++
  loading.value = false
  uid.value = ''
  displayName.value = ''
  description.value = ''
  initialDisplayName.value = ''
  initialDescription.value = ''
  projectView.value = null
  void load()
}, { immediate: true })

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
    if (props.projectName === targetProject) {
      initialDisplayName.value = nextName
      initialDescription.value = nextDesc
    }
    await props.store.refresh('projects')
    toast('ok', 'Project details updated.')
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not save project.')
  } finally {
    saving.value = false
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
  if (!ok || props.projectName !== targetProject) return
  deleting.value = true
  try {
    await deleteProject(props.api.ctx, targetProject, targetUID)
    await props.store.refresh('projects')
    if (props.projectName === targetProject) {
      emit('deleted')
    }
    toast('ok', `Deleted project ${targetProject}.`)
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not delete project.')
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <AIWorkbenchPane
    title="Project Settings"
    :description="`Manage identity, source runtime, and lifecycle for ${projectName}.`"
  >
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
          <span>{{ projectView?.template || 'Default scaffold' }}</span>
        </div>
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Repository</span>
          <span v-if="projectView?.repository?.ref" class="agents-project-kv__value">
            <code>{{ projectView.repository.ref }}</code>
            <span v-if="projectView.repository.branch" class="muted"> ({{ projectView.repository.branch }})</span>
          </span>
          <span v-else class="muted">Not connected</span>
        </div>
        <div class="agents-project-kv__row">
          <span class="agents-project-kv__label">Source revision</span>
          <span class="agents-project-kv__mono">{{ projectView?.sourceRevision ?? '—' }}</span>
        </div>
      </div>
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
