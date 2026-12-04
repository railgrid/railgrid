<!--
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

<!--
  An add-on's contract, edited in the add-on's own workspace: how it is
  presented in the catalog, and which APIExport of this workspace binding it
  brings. The Addon is read and written in kcp itself with the caller's own
  access to the workspace; the hub is not in between.
-->
<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Blocks, Loader2, Trash2, Upload } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import {
  addonRow, addonURL, apiExportsURL, LOGO_MAX_LENGTH, LOGO_TYPES, logoSource, names, patchAddonRequest, requestsURL,
  type AddonObject,
} from '@/lib/extensionsApi'
import { statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import FormSelect from '@/portalkit/FormSelect.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { toast } from '@/portalkit/toast'
import { useTenantStore, type WorkspaceRow } from '@/stores/tenant'

const props = defineProps<{ orgUUID: string; workspace: WorkspaceRow }>()
const tenant = useTenantStore()
const router = useRouter()
const id = useId()

const form = ref({ displayName: '', description: '', logo: '', docsURL: '', exportName: '' })
// saved is the contract as stored, to tell whether the form differs from it.
const saved = ref('')
const exports = ref<string[]>([])
const loading = ref(false)
const loadError = ref('')
const saving = ref(false)
const deleting = ref(false)
const logoError = ref('')
let generation = 0

const cluster = computed(() => props.workspace.clusterName ?? '')
const dirty = computed(() => JSON.stringify(form.value) !== saved.value)
const published = computed(() => {
  const stored = saved.value ? (JSON.parse(saved.value) as typeof form.value) : null
  return !!stored?.exportName && exports.value.includes(stored.exportName)
})
const docsInvalid = computed(() => !!form.value.docsURL && !form.value.docsURL.startsWith('https://'))
const canSave = computed(() => dirty.value && !saving.value && !!form.value.displayName.trim() && !docsInvalid.value)
const exportOptions = computed(() => [
  { value: '', label: 'None (keep as a draft)' },
  ...exports.value.map(name => ({ value: name, label: name })),
  // An APIExport that was deleted after it was chosen stays selectable, so
  // opening the form does not silently change the contract.
  ...(form.value.exportName && !exports.value.includes(form.value.exportName)
    ? [{ value: form.value.exportName, label: `${form.value.exportName} (not found)` }]
    : []),
])

function adopt(object: AddonObject) {
  const row = addonRow(object)
  form.value = {
    displayName: row.displayName,
    description: row.description,
    logo: logoSource(object.spec?.logo),
    docsURL: object.spec?.docsURL ?? '',
    exportName: row.exportName,
  }
  saved.value = JSON.stringify(form.value)
}

async function load() {
  if (!cluster.value) return
  const revision = ++generation
  loading.value = true
  loadError.value = ''
  try {
    const [addon, apiExports] = await Promise.all([
      authFetch(addonURL(cluster.value, props.workspace.uuid)),
      authFetch(apiExportsURL(cluster.value)),
    ])
    if (revision !== generation) return
    if (!addon.ok) throw new Error((await statusMessage(addon)) || `Could not load the add-on (HTTP ${addon.status}).`)
    if (!apiExports.ok) throw new Error((await statusMessage(apiExports)) || `Could not list APIExports (HTTP ${apiExports.status}).`)
    const [object, exportNames] = [(await addon.json()) as AddonObject, await names(apiExports)]
    if (revision !== generation) return
    exports.value = exportNames
    adopt(object)
  } catch (e) {
    if (revision !== generation) return
    loadError.value = e instanceof Error ? e.message : 'Could not load the add-on.'
  } finally {
    if (revision === generation) loading.value = false
  }
}

async function save() {
  if (!canSave.value) return
  saving.value = true
  try {
    const response = await authFetch(addonURL(cluster.value, props.workspace.uuid), patchAddonRequest({
      ...form.value,
      displayName: form.value.displayName.trim(),
      description: form.value.description.trim(),
      docsURL: form.value.docsURL.trim(),
    }))
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not save the add-on (HTTP ${response.status}).`)
      return
    }
    adopt((await response.json()) as AddonObject)
    toast('ok', published.value ? 'Saved. The add-on is offered to the organization\'s workspaces.' : 'Saved as a draft.')
  } finally {
    saving.value = false
  }
}

function chooseLogo(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  logoError.value = ''
  if (!file) return
  if (!LOGO_TYPES.includes(file.type)) {
    logoError.value = 'The logo must be a PNG, JPEG, WebP or SVG image.'
    return
  }
  const reader = new FileReader()
  reader.onload = () => {
    const uri = typeof reader.result === 'string' ? reader.result : ''
    if (!logoSource(uri)) {
      logoError.value = uri.length > LOGO_MAX_LENGTH
        ? 'The logo is too large. Use an image of about 90 KB or less.'
        : 'The logo could not be read as an image.'
      return
    }
    form.value.logo = uri
  }
  reader.onerror = () => { logoError.value = 'The logo could not be read.' }
  reader.readAsDataURL(file)
}

async function remove() {
  if (deleting.value) return
  const name = props.workspace.displayName || props.workspace.uuid
  const confirmed = await confirmDialog({
    title: `Delete ${name}?`,
    message: 'The add-on, its workspace and everything in it are deleted.',
    confirmLabel: 'Delete add-on',
    danger: true,
    verificationText: name,
    verificationLabel: 'Type the add-on name to confirm',
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = true
  try {
    const response = await authFetch(requestsURL(props.orgUUID, props.workspace.uuid), { method: 'DELETE' })
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not delete the add-on (HTTP ${response.status}).`)
      return
    }
    toast('ok', `${name} was deleted.`)
    await router.push(`/${encodeURIComponent(props.orgUUID)}/workspaces`)
    await tenant.fetchWorkspaces(props.orgUUID, { selectDefault: false })
  } finally {
    deleting.value = false
  }
}

watch(() => [props.workspace.uuid, cluster.value], () => { void load() }, { immediate: true })
</script>

<template>
  <section class="rounded-lg border border-border-default bg-surface-raised p-4 sm:p-5" :aria-labelledby="`${id}-title`">
    <div class="flex flex-wrap items-start justify-between gap-2">
      <div class="min-w-0">
        <h2 :id="`${id}-title`" class="text-[13px] font-semibold text-text-primary">Add-on</h2>
        <p class="mt-1 max-w-xl text-[12px] text-text-secondary">
          How this add-on appears to the organization's workspaces, and the APIExport they bind.
        </p>
      </div>
      <StatusBadge v-if="saved" :status="published ? 'Published' : 'Draft'" :tone="published ? 'success' : 'muted'" />
    </div>

    <InlineNotification
      v-if="loadError"
      class="mt-4"
      tone="error"
      title="Could not load the add-on"
      :message="loadError"
      announce="auto"
      action-label="Retry"
      :action-busy="loading"
      @action="load"
    />
    <p v-else-if="!saved" class="mt-4 text-[12px] text-text-muted" role="status">
      {{ cluster ? 'Loading the add-on…' : 'The add-on\'s workspace is still being prepared.' }}
    </p>

    <form v-else class="mt-4 grid gap-4 sm:grid-cols-2" @submit.prevent="save">
      <div class="sm:col-span-2 flex items-center gap-3">
        <span class="flex h-14 w-14 shrink-0 items-center justify-center overflow-hidden rounded-md border border-border-subtle bg-surface">
          <img v-if="form.logo" :src="form.logo" alt="" class="h-full w-full object-contain" />
          <Blocks v-else class="h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
        </span>
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <label class="k-btn k-btn--ghost cursor-pointer text-[12px]">
              <Upload class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
              {{ form.logo ? 'Replace logo' : 'Upload logo' }}
              <input type="file" class="sr-only" :accept="LOGO_TYPES.join(',')" @change="chooseLogo" />
            </label>
            <button v-if="form.logo" type="button" class="k-btn k-btn--ghost text-[12px] text-text-muted" @click="form.logo = ''">
              Remove
            </button>
          </div>
          <p v-if="logoError" role="alert" class="mt-1 text-[11px] text-danger">{{ logoError }}</p>
          <p v-else class="mt-1 text-[11px] text-text-muted">PNG, JPEG, WebP or SVG, about 90 KB at most.</p>
        </div>
      </div>

      <div>
        <label :for="`${id}-name`" class="mb-1.5 block text-[12px] font-medium text-text-primary">Name</label>
        <input :id="`${id}-name`" v-model="form.displayName" type="text" class="k-input" maxlength="128" required autocomplete="off" />
      </div>
      <div>
        <label :id="`${id}-export-label`" class="mb-1.5 block text-[12px] font-medium text-text-primary">APIExport</label>
        <FormSelect
          v-model="form.exportName"
          :options="exportOptions"
          :labelledby="`${id}-export-label`"
          :describedby="`${id}-export-help`"
        />
        <p :id="`${id}-export-help`" class="mt-1 text-[11px] text-text-muted">
          {{ exports.length
            ? 'The add-on is offered once it names an APIExport of this workspace.'
            : 'This workspace has no APIExport yet. Create one with kubectl; the kubeconfig is in workspace settings.' }}
        </p>
      </div>
      <div class="sm:col-span-2">
        <label :for="`${id}-description`" class="mb-1.5 block text-[12px] font-medium text-text-primary">Description</label>
        <textarea :id="`${id}-description`" v-model="form.description" class="k-input" rows="3" maxlength="1024" />
      </div>
      <div class="sm:col-span-2">
        <label :for="`${id}-docs`" class="mb-1.5 block text-[12px] font-medium text-text-primary">Documentation link</label>
        <input
          :id="`${id}-docs`"
          v-model="form.docsURL"
          type="url"
          class="k-input"
          placeholder="https://"
          maxlength="2048"
          autocomplete="off"
          :aria-invalid="docsInvalid"
          :aria-describedby="docsInvalid ? `${id}-docs-error` : undefined"
        />
        <p v-if="docsInvalid" :id="`${id}-docs-error`" role="alert" class="mt-1 text-[11px] text-danger">The link must start with https://</p>
      </div>
      <div class="sm:col-span-2 flex justify-end">
        <button type="submit" class="k-btn k-btn--primary text-[12px]" :disabled="!canSave">
          <Loader2 v-if="saving" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
          {{ saving ? 'Saving…' : 'Save' }}
        </button>
      </div>
    </form>

    <div v-if="workspace.role === 'admin'" class="mt-5 border-t border-border-subtle pt-4">
      <h3 class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-danger/80">Danger zone</h3>
      <div class="flex flex-wrap items-center justify-between gap-4 rounded-lg border border-danger/20 p-3">
        <div class="min-w-0">
          <h4 class="text-[12px] font-semibold text-text-primary">Delete this add-on</h4>
          <p class="mt-1 text-[11px] text-text-muted">
            Deleting an add-on is permanent and removes its workspace. Workspaces that still bind it must unbind it first.
          </p>
        </div>
        <button
          type="button"
          class="k-btn k-btn--danger inline-flex shrink-0 items-center gap-1 px-2.5 py-1 text-[11px] disabled:opacity-50"
          :disabled="deleting"
          @click="remove"
        >
          <Trash2 class="h-3 w-3" :stroke-width="2" aria-hidden="true" /> Delete add-on
        </button>
      </div>
    </div>
  </section>
</template>
