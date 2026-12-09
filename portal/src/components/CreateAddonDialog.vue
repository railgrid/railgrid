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
  Asks for an add-on: an add-on workspace of the caller's own, in the
  organization they are in. The hub answers when the workspace is ready, so
  there is nothing to poll; on success the dialog opens the new workspace,
  where the add-on's contract is edited.
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, useId } from 'vue'
import { useRouter } from 'vue-router'
import { Loader2 } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import { createAddonRequest, requestsURL, type AddonObject } from '@/lib/extensionsApi'
import { statusMessage } from '@/lib/tenancyApi'
import { containModalTab } from '@/portalkit/modal-focus'
import { useTenantStore } from '@/stores/tenant'
import { requestIdV7 } from '@/lib/requestId'

const emit = defineEmits<{ close: [] }>()
const tenant = useTenantStore()
const router = useRouter()
const orgID = tenant.orgUUID
const orgName = tenant.activeOrg?.displayName || 'this organization'
const dialogRef = ref<HTMLDialogElement | null>(null)
const name = ref('')
const busy = ref(false)
const error = ref('')
const id = useId()
let disposed = false
let attempt: { name: string; requestId: string } | undefined

function close() {
  if (disposed) return
  disposed = true
  dialogRef.value?.close()
  emit('close')
}

async function submit() {
  if (busy.value || disposed || !orgID || !name.value.trim()) return
  busy.value = true
  error.value = ''
  try {
    // One attempt's retry key, kept while the same name is tried again.
    if (attempt?.name !== name.value.trim()) attempt = { name: name.value.trim(), requestId: requestIdV7() }
    const response = await authFetch(requestsURL(orgID), createAddonRequest(name.value.trim(), attempt.requestId))
    if (!response.ok) {
      throw new Error((await statusMessage(response)) || `Unable to create the add-on (HTTP ${response.status}). Try again.`)
    }
    const created = (await response.json()) as AddonObject
    const workspaceID = created.metadata?.name
    if (!workspaceID) throw new Error('The add-on response could not be verified. Try again.')
    // The add-on's workspace is new to the workspace list. It is added here
    // rather than by refreshing the list, which would suspend the workspace
    // this dialog was opened from, and the dialog with it.
    if (tenant.orgUUID === orgID) {
      const rows = tenant.workspacesByOrg[orgID] ?? []
      tenant.workspacesByOrg[orgID] = [...rows.filter(row => row.uuid !== workspaceID), {
        uuid: workspaceID,
        orgUUID: orgID,
        displayName: created.spec?.displayName,
        type: 'Addon',
        clusterName: created.status?.clusterName || undefined,
        role: 'admin',
      }]
    }
    if (disposed) return
    const transition = tenant.beginWorkspaceTransition()
    try {
      await router.push({ name: 'dashboard', params: { orgID, workspaceID } })
    } finally {
      tenant.endWorkspaceTransition(transition)
    }
    close()
  } catch (e) {
    if (disposed) return
    error.value = e instanceof Error ? e.message : 'Unable to create the add-on. Try again.'
    busy.value = false
  }
}

onMounted(() => dialogRef.value?.showModal())
onBeforeUnmount(() => {
  disposed = true
  dialogRef.value?.close()
})
</script>

<template>
  <Teleport to="body">
    <dialog
      ref="dialogRef"
      class="create-addon-dialog k-modal"
      :aria-labelledby="`${id}-title`"
      :aria-describedby="`${id}-description`"
      @keydown="containModalTab"
      @cancel.prevent="!busy && close()"
    >
      <form @submit.prevent="submit">
        <h2 :id="`${id}-title`" class="k-modal__title">Create add-on</h2>
        <p :id="`${id}-description`" class="break-words text-[12px] text-text-secondary">
          You get a workspace of your own in {{ orgName }} to publish an API from. Workspaces of the
          organization can bind it once it is published.
        </p>
        <label :for="`${id}-name`" class="mb-1.5 mt-4 block text-[12px] font-medium text-text-primary">Add-on name</label>
        <input
          :id="`${id}-name`"
          v-model="name"
          type="text"
          class="k-input"
          placeholder="e.g. Databases"
          autocomplete="off"
          maxlength="128"
          autofocus
          required
          :readonly="busy"
          :aria-describedby="error ? `${id}-error` : undefined"
        />
        <p v-if="error" :id="`${id}-error`" role="alert" class="mt-3 text-[12px] text-danger">{{ error }}</p>
        <p v-else-if="busy" role="status" aria-live="polite" class="mt-3 flex items-center gap-2 text-[12px] text-text-secondary">
          <Loader2 class="h-4 w-4 shrink-0 animate-spin" aria-hidden="true" />
          Preparing the add-on's workspace…
        </p>
        <div class="k-modal__actions">
          <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="close">Cancel</button>
          <button type="submit" class="k-btn k-btn--primary" :disabled="busy || !name.trim()">
            {{ busy ? 'Creating…' : 'Create add-on' }}
          </button>
        </div>
      </form>
    </dialog>
  </Teleport>
</template>

<style scoped>
.create-addon-dialog {
  margin: auto;
  max-width: calc(100vw - 32px);
  max-height: calc(100dvh - 32px);
  overflow-y: auto;
}
.create-addon-dialog::backdrop {
  background: color-mix(in srgb, var(--color-surface) 60%, transparent);
}
</style>
