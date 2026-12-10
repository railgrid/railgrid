<script setup lang="ts">
import { ref, watch } from 'vue'
import { Settings2, Trash2, Unlink } from 'lucide-vue-next'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import { deleteProject, getProjectObject, updateProjectDetails } from '../../projectsApi'
import type { AppStore } from '../../store'

const props = defineProps<{ store: AppStore; api: ApiClient; projectName: string }>()
const emit = defineEmits<{ unlink: []; deleted: [] }>()

const displayName = ref('')
const description = ref('')
const uid = ref('')
const saving = ref(false)
const deleting = ref(false)

async function load(): Promise<void> {
  if (!props.projectName) return
  try {
    const obj = await getProjectObject(props.api.ctx, props.projectName)
    uid.value = obj.metadata.uid ?? ''
    displayName.value = obj.spec?.displayName ?? props.projectName
    description.value = obj.spec?.description ?? ''
  } catch {
    const summary = props.store.project(props.projectName)
    if (summary) {
      uid.value = summary.uid ?? ''
      displayName.value = summary.displayName
      description.value = summary.description ?? ''
    }
  }
}

watch(() => props.projectName, () => { void load() }, { immediate: true })

async function save(): Promise<void> {
  if (saving.value || !displayName.value.trim()) return
  saving.value = true
  try {
    await updateProjectDetails(props.api.ctx, props.projectName, {
      displayName: displayName.value.trim(),
      description: description.value.trim(),
    }, uid.value || undefined)
    await props.store.refresh('projects')
    toast('ok', 'Project details updated.')
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not save project.')
  } finally {
    saving.value = false
  }
}

async function remove(): Promise<void> {
  if (deleting.value) return
  const ok = await confirmDialog({
    title: `Delete project “${displayName.value || props.projectName}”?`,
    message: 'This deletes the Project CR and its preview/production runtime.',
    danger: true,
    confirmLabel: 'Delete project',
  })
  if (!ok) return
  deleting.value = true
  try {
    await deleteProject(props.api.ctx, props.projectName, uid.value || undefined)
    await props.store.refresh('projects')
    emit('deleted')
    toast('ok', `Deleted project ${props.projectName}.`)
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not delete project.')
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <div class="agents-project-pane">
    <div class="agents-project-toolbar">
      <div class="agents-project-toolbar__url">
        <Settings2 :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>Project Settings · <code>{{ projectName }}</code></span>
      </div>
    </div>

    <div class="agents-project-pane__scroll agents-project-cards">
      <form class="k-card agents-publish-card" @submit.prevent="save">
        <h3>Project Identity</h3>
        <label class="agents-field">
          <span>Display name</span>
          <input v-model="displayName" type="text" required />
        </label>
        <label class="agents-field">
          <span>Description</span>
          <textarea v-model="description" rows="2" />
        </label>
        <div class="agents-form-actions">
          <button type="submit" class="k-btn k-btn--primary" :disabled="saving">{{ saving ? 'Saving…' : 'Save details' }}</button>
        </div>
      </form>

      <section class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Thread Affinity</h3>
            <p class="muted">Unlinking returns this thread to plain conversation without deleting the Project.</p>
          </div>
          <button type="button" class="k-btn k-btn--secondary" @click="emit('unlink')">
            <Unlink :size="14" :stroke-width="1.75" aria-hidden="true" />
            Unlink thread
          </button>
        </div>
      </section>

      <section class="k-card agents-publish-card">
        <div class="agents-publish-card__head">
          <div>
            <h3>Delete Project</h3>
            <p class="muted">Permanently removes the Project resource and its environments.</p>
          </div>
          <button type="button" class="k-btn k-btn--danger-solid" :disabled="deleting" @click="remove">
            <Trash2 :size="14" :stroke-width="1.75" aria-hidden="true" />
            {{ deleting ? 'Deleting…' : 'Delete project' }}
          </button>
        </div>
      </section>
    </div>
  </div>
</template>
