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
  The add-ons this workspace can bind. An add-on's link to one that is not
  bound lands here with ?addon=<name> (addons/addonNavigation.ts).
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AddonCatalog from '@/components/AddonCatalog.vue'
import AppLayout from '@/components/AppLayout.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { missingAddonNotice, PROJECTS_PATH } from '@/addons/missingAddon'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

const tenant = useTenantStore()
const addons = useAddonsStore()
const route = useRoute()
const router = useRouter()
const { scopePath } = useScopedNavigation()
const workspace = computed(() => tenant.activeWorkspace)
const isAddon = computed(() => workspace.value?.type === 'Addon')
const currentScope = computed(() => (tenant.orgUUID && workspace.value?.uuid ? `${tenant.orgUUID}:${workspace.value.uuid}` : ''))
const missingAddon = computed(() => {
  const value = route.query.addon
  return typeof value === 'string' && /^[a-z0-9-]{1,63}$/.test(value) ? value : ''
})
const missingAddonBound = computed(() =>
  Boolean(
    missingAddon.value
    && addons.loaded
    && currentScope.value
    && addons.scope === currentScope.value
    && addons.withPages.some(row => row.name === missingAddon.value),
  ),
)
const missingRefreshDone = ref(false)
let refreshSeq = 0

watch(
  [missingAddon, isAddon, missingAddonBound, () => tenant.orgUUID, () => workspace.value?.uuid],
  ([missing, addonWs, bound, orgUUID, workspaceUUID]) => {
    if (!missing || addonWs || !orgUUID || !workspaceUUID) return
    if (bound) {
      missingRefreshDone.value = true
      void router.replace(scopePath(`/addons/${missing}`))
    }
  },
  { immediate: true },
)

watch(
  [missingAddon, isAddon, () => tenant.orgUUID, () => workspace.value?.uuid],
  ([missing, addonWs, orgUUID, workspaceUUID]) => {
    refreshSeq++
    const seq = refreshSeq
    if (!missing || addonWs || !orgUUID || !workspaceUUID) {
      missingRefreshDone.value = true
      return
    }
    if (missingAddonBound.value) {
      missingRefreshDone.value = true
      return
    }
    const wantedScope = `${orgUUID}:${workspaceUUID}`
    missingRefreshDone.value = false
    const settled = () => {
      if (seq === refreshSeq) missingRefreshDone.value = true
    }
    if (!addons.loading || addons.scope !== wantedScope) {
      void addons.load(orgUUID, workspaceUUID).finally(settled)
    } else {
      missingRefreshDone.value = true
    }
  },
  { immediate: true },
)

const showMissingNotice = computed(() =>
  Boolean(
    missingAddon.value
    && !isAddon.value
    && !missingAddonBound.value
    && missingRefreshDone.value
    && !addons.loading
    && addons.loaded
    && currentScope.value
    && addons.scope === currentScope.value,
  ),
)

const missingNotice = computed(() => (missingAddon.value ? missingAddonNotice(missingAddon.value, addons.addons) : null))

function dismissMissingAddon() {
  const query = { ...route.query }
  delete query.addon
  void router.replace({ query })
}
</script>

<template>
  <AppLayout>
    <!--
      Constrain Add-ons to a centered reading/discovery column inside the fluid
      shell so ultrawide/4K displays stay balanced and scannable while keeping
      Catalog, Enabled, Detail, and missing-addon notices locked to one width.
    -->
    <div class="mx-auto w-full max-w-[900px] space-y-5">
      <InlineNotification
        v-if="showMissingNotice && missingNotice"
        :tone="missingNotice.state === 'unpublished' ? 'warning' : 'info'"
        :title="missingNotice.title"
        :message="missingNotice.message"
        :action-label="missingNotice.projectsLink ? 'Open projects' : undefined"
        dismissible
        @action="router.push(scopePath(PROJECTS_PATH))"
        @dismiss="dismissMissingAddon"
      />
      <div
        v-if="isAddon"
        class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center text-[12px] text-text-secondary"
      >
        An add-on's own workspace binds no add-ons.
      </div>
      <AddonCatalog
        v-else-if="workspace?.clusterName && tenant.orgUUID"
        :orgUUID="tenant.orgUUID"
        :workspaceUUID="workspace.uuid"
      />
    </div>
  </AppLayout>
</template>
