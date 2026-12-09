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
  The add-ons a team workspace may use: the platform's and the published
  add-ons of its organization, each with whether this workspace has bound it. A workspace
  admin binds and unbinds; anyone who may create workspaces here may start an
  add-on of their own.
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { ArrowUpRight, Blocks, ExternalLink, Loader2, Plus } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import AddonLogo from '@/components/AddonLogo.vue'
import CreateAddonDialog from '@/components/CreateAddonDialog.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { addonBindingsURL, bindAddonRequest, type AddonRow } from '@/lib/extensionsApi'
import { statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import ResourcePage from '@/portalkit/ResourcePage.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { toast } from '@/portalkit/toast'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

const props = defineProps<{ orgUUID: string; workspaceUUID: string }>()
const tenant = useTenantStore()
const { scopePath } = useScopedNavigation()

// The list is the store's: the navigation shows a bound add-on's pages.
const store = useAddonsStore()
const { addons, loading, loaded, error } = storeToRefs(store)
// busy is the add-on being bound or unbound.
const busy = ref('')
const creating = ref(false)

const canBind = computed(() => tenant.activeWorkspace?.role === 'admin')
// Starting an add-on follows who may create workspaces in the organization.
const canCreate = computed(() => tenant.activeOrg?.role === 'admin' ||
  (tenant.activeOrg?.workspaceCreation === 'members' && tenant.activeWorkspace?.role === 'admin'))

// requiredNames is how the catalog names the add-ons addon requires.
function requiredNames(addon: AddonRow): string {
  return addon.requires.map(name => addons.value.find(a => a.name === name)?.displayName || name).join(', ')
}

const missingRequiresByName = computed<Record<string, string[]>>(() => {
  const byName = new Map(addons.value.map(addon => [addon.name, addon]))
  const result: Record<string, string[]> = {}
  for (const addon of addons.value) {
    result[addon.name] = addon.requires
      .filter(name => !byName.get(name)?.bound)
      .map(name => byName.get(name)?.displayName || name)
  }
  return result
})

const boundDependentsByName = computed<Record<string, string[]>>(() => {
  const result: Record<string, string[]> = {}
  for (const addon of addons.value) {
    if (!addon.bound) continue
    for (const req of addon.requires) {
      ;(result[req] ??= []).push(addon.displayName)
    }
  }
  return result
})

function bindBlockedReason(addon: AddonRow): string | undefined {
  const missing = missingRequiresByName.value[addon.name]
  return missing?.length ? `Bind ${missing.join(', ')} first` : undefined
}

function unbindBlockedReason(addon: AddonRow): string | undefined {
  const deps = boundDependentsByName.value[addon.name]
  return deps?.length ? `Unbind ${deps.join(', ')} first` : undefined
}

function load() {
  return store.load(props.orgUUID, props.workspaceUUID)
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

watch(() => [props.orgUUID, props.workspaceUUID], () => void load(), { immediate: true })
</script>

<template>
  <ResourcePage
    variant="collection"
    title="Add-ons"
    subtitle="Bind platform and organization add-ons to add their APIs, pages, and agent tools to this workspace."
    :loaded="loaded"
    :loading="loading"
    :error="error || null"
    :stale="loaded && !!error"
    retryable
    @retry="load"
  >
    <template v-if="canCreate" #actions>
      <button type="button" class="k-btn k-btn--primary text-[12px]" @click="creating = true">
        <Plus class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        Create add-on
      </button>
    </template>

    <div v-if="addons.length === 0" class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center">
      <Blocks class="mx-auto h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
      <h2 class="mt-3 text-[13px] font-semibold text-text-primary">No add-ons yet</h2>
      <p class="mx-auto mt-1 max-w-sm text-[12px] text-text-secondary">
        Add-ons published in this organization appear here for its workspaces to bind.
      </p>
    </div>
    <ul v-else class="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
      <li v-for="addon in addons" :key="addon.name" class="k-card k-card--flat flex min-w-0 flex-col gap-3 p-4">
        <div class="flex min-w-0 items-start gap-3">
          <AddonLogo :logo="addon.logo" :active="addon.bound" />
          <div class="min-w-0 flex-1">
            <h2 class="break-words text-[13px] font-semibold text-text-primary">{{ addon.displayName }}</h2>
            <p v-if="addon.exportName" class="mt-0.5 truncate font-mono text-[11px] text-text-muted" :title="addon.exportName">{{ addon.exportName }}</p>
          </div>
          <StatusBadge v-if="addon.bound" status="Bound" tone="success" class="shrink-0" />
        </div>
        <p v-if="addon.description" class="break-words text-[12px] text-text-secondary">{{ addon.description }}</p>
        <p v-if="addon.requires.length" class="break-words text-[11px] text-text-muted">
          Requires {{ requiredNames(addon) }}<span v-if="!addon.bound && missingRequiresByName[addon.name]?.length"> · {{ bindBlockedReason(addon) }}</span>
        </p>
        <p v-if="addon.bound && boundDependentsByName[addon.name]?.length" class="break-words text-[11px] text-text-muted">
          Required by {{ boundDependentsByName[addon.name].join(', ') }}
        </p>
        <div
          v-if="(addon.bound && addon.hasUI) || addon.docsURL || canBind"
          class="mt-auto flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle/70 pt-3"
        >
          <div class="flex flex-wrap items-center gap-3">
            <router-link
              v-if="addon.bound && addon.hasUI"
              :to="scopePath(`/addons/${encodeURIComponent(addon.name)}`)"
              class="addon-card-link inline-flex items-center gap-1 rounded-sm text-[12px] font-medium text-accent hover:underline"
            >
              Open
              <ArrowUpRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            </router-link>
            <a
              v-if="addon.docsURL"
              :href="addon.docsURL"
              target="_blank"
              rel="noopener noreferrer"
              class="addon-card-link inline-flex items-center gap-1 rounded-sm text-[12px] text-text-secondary hover:text-text-primary hover:underline"
            >
              Documentation
              <ExternalLink class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
            </a>
          </div>
          <template v-if="canBind">
            <button
              v-if="addon.bound"
              type="button"
              class="k-btn k-btn--ghost text-[12px]"
              :disabled="!!busy || (boundDependentsByName[addon.name]?.length ?? 0) > 0"
              :title="unbindBlockedReason(addon)"
              :aria-busy="busy === addon.name || undefined"
              @click="unbind(addon)"
            >
              <Loader2 v-if="busy === addon.name" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
              {{ busy === addon.name ? 'Unbinding…' : 'Unbind' }}
            </button>
            <button
              v-else
              type="button"
              class="k-btn k-btn--ghost text-[12px]"
              :disabled="!!busy || (missingRequiresByName[addon.name]?.length ?? 0) > 0"
              :title="bindBlockedReason(addon)"
              :aria-busy="busy === addon.name || undefined"
              @click="bind(addon)"
            >
              <Loader2 v-if="busy === addon.name" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
              {{ busy === addon.name ? 'Binding…' : 'Bind' }}
            </button>
          </template>
        </div>
      </li>
    </ul>

    <CreateAddonDialog v-if="creating" @close="creating = false" />
  </ResourcePage>
</template>

<style scoped>
.addon-card-link:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}

@media (pointer: coarse), (any-pointer: coarse) {
  .addon-card-link {
    min-height: 44px;
    padding-inline: 4px;
  }
}
</style>
