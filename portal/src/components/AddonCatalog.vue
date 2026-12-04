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
  The add-ons a team workspace may use: the published add-ons of its
  organization, each with whether this workspace has bound it. A workspace
  admin binds and unbinds; anyone who may create workspaces here may start an
  add-on of their own.
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Blocks, ExternalLink, Loader2, Plus } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import CreateAddonDialog from '@/components/CreateAddonDialog.vue'
import { addonBindingsURL, addonRow, bindAddonRequest, catalogURL, type AddonObject, type AddonRow } from '@/lib/extensionsApi'
import { statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { toast } from '@/portalkit/toast'
import { useTenantStore } from '@/stores/tenant'

const props = defineProps<{ orgUUID: string; workspaceUUID: string }>()
const tenant = useTenantStore()

const addons = ref<AddonRow[]>([])
const loading = ref(false)
const error = ref('')
// busy is the add-on being bound or unbound.
const busy = ref('')
const creating = ref(false)
let generation = 0

const canBind = computed(() => tenant.activeWorkspace?.role === 'admin')
// Starting an add-on follows who may create workspaces in the organization.
const canCreate = computed(() => tenant.activeOrg?.role === 'admin' ||
  (tenant.activeOrg?.workspaceCreation === 'members' && tenant.activeWorkspace?.role === 'admin'))

async function load() {
  const revision = ++generation
  loading.value = true
  error.value = ''
  try {
    const response = await authFetch(catalogURL(props.orgUUID, props.workspaceUUID))
    if (revision !== generation) return
    if (!response.ok) {
      throw new Error((await statusMessage(response)) || `Could not load add-ons (HTTP ${response.status}).`)
    }
    const list = (await response.json()) as { items?: AddonObject[] }
    if (revision !== generation) return
    addons.value = (list.items ?? []).map(addonRow).sort((a, b) => a.displayName.localeCompare(b.displayName))
  } catch (e) {
    if (revision !== generation) return
    error.value = e instanceof Error ? e.message : 'Could not load add-ons.'
  } finally {
    if (revision === generation) loading.value = false
  }
}

async function bind(addon: AddonRow) {
  if (busy.value) return
  busy.value = addon.name
  try {
    const response = await authFetch(addonBindingsURL(props.orgUUID, props.workspaceUUID), bindAddonRequest(addon.name))
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not bind ${addon.displayName} (HTTP ${response.status}).`)
      return
    }
    toast('ok', `${addon.displayName} is bound to this workspace.`)
    await load()
  } finally {
    busy.value = ''
  }
}

async function unbind(addon: AddonRow) {
  if (busy.value) return
  const confirmed = await confirmDialog({
    title: `Unbind ${addon.displayName}?`,
    message: `Its API leaves this workspace, and everything this workspace created with it is deleted.`,
    confirmLabel: 'Unbind',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || busy.value) return
  busy.value = addon.name
  try {
    const response = await authFetch(addonBindingsURL(props.orgUUID, props.workspaceUUID, addon.name), { method: 'DELETE' })
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not unbind ${addon.displayName} (HTTP ${response.status}).`)
      return
    }
    toast('ok', `${addon.displayName} is no longer bound to this workspace.`)
    await load()
  } finally {
    busy.value = ''
  }
}

watch(() => [props.orgUUID, props.workspaceUUID], () => {
  addons.value = []
  void load()
}, { immediate: true })
</script>

<template>
  <section aria-labelledby="addon-catalog-title">
    <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
      <h2 id="addon-catalog-title" class="text-[13px] font-semibold text-text-primary">Add-ons</h2>
      <button v-if="canCreate" type="button" class="k-btn k-btn--ghost text-[12px]" @click="creating = true">
        <Plus class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        Create add-on
      </button>
    </div>

    <InlineNotification
      v-if="error"
      tone="error"
      title="Could not load add-ons"
      :message="error"
      announce="auto"
      action-label="Retry"
      :action-busy="loading"
      @action="load"
    />
    <div
      v-else-if="loading && addons.length === 0"
      class="rounded-lg border border-border-subtle px-4 py-8 text-center text-[12px] text-text-muted"
      role="status"
    >
      Loading add-ons…
    </div>
    <div v-else-if="addons.length === 0" class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center">
      <Blocks class="mx-auto h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
      <h3 class="mt-3 text-[13px] font-semibold text-text-primary">No add-ons yet</h3>
      <p class="mx-auto mt-1 max-w-sm text-[12px] text-text-secondary">
        Add-ons published in this organization appear here for its workspaces to bind.
      </p>
    </div>
    <ul v-else class="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
      <li v-for="addon in addons" :key="addon.name" class="k-card k-card--flat flex min-w-0 flex-col gap-3 p-4">
        <div class="flex min-w-0 items-start gap-3">
          <span class="flex h-10 w-10 shrink-0 items-center justify-center overflow-hidden rounded-md border border-border-subtle bg-surface">
            <img v-if="addon.logo" :src="addon.logo" alt="" class="h-full w-full object-contain" />
            <Blocks v-else class="h-5 w-5 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
          </span>
          <div class="min-w-0 flex-1">
            <h3 class="break-words text-[13px] font-semibold text-text-primary">{{ addon.displayName }}</h3>
            <p class="mt-0.5 truncate font-mono text-[10px] text-text-muted" :title="addon.exportName">{{ addon.exportName }}</p>
          </div>
          <span v-if="addon.bound" class="k-badge k-badge--success k-badge--label shrink-0">bound</span>
        </div>
        <p v-if="addon.description" class="break-words text-[12px] text-text-secondary">{{ addon.description }}</p>
        <div class="mt-auto flex flex-wrap items-center justify-between gap-2">
          <a
            v-if="addon.docsURL"
            :href="addon.docsURL"
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex items-center gap-1 text-[12px] text-accent hover:underline"
          >
            Documentation
            <ExternalLink class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
          </a>
          <span v-else />
          <template v-if="canBind">
            <button
              v-if="addon.bound"
              type="button"
              class="k-btn k-btn--ghost text-[12px]"
              :disabled="!!busy"
              @click="unbind(addon)"
            >
              <Loader2 v-if="busy === addon.name" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
              Unbind
            </button>
            <button v-else type="button" class="k-btn k-btn--primary text-[12px]" :disabled="!!busy" @click="bind(addon)">
              <Loader2 v-if="busy === addon.name" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
              Bind
            </button>
          </template>
        </div>
      </li>
    </ul>

    <CreateAddonDialog v-if="creating" @close="creating = false" />
  </section>
</template>
