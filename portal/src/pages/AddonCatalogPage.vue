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
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AddonCatalog from '@/components/AddonCatalog.vue'
import AppLayout from '@/components/AppLayout.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useTenantStore } from '@/stores/tenant'

const tenant = useTenantStore()
const route = useRoute()
const router = useRouter()
const workspace = computed(() => tenant.activeWorkspace)
const isAddon = computed(() => workspace.value?.type === 'Addon')
const missingAddon = computed(() => {
  const value = route.query.addon
  return typeof value === 'string' && /^[a-z0-9-]{1,63}$/.test(value) ? value : ''
})
function dismissMissingAddon() {
  const query = { ...route.query }
  delete query.addon
  void router.replace({ query })
}
</script>

<template>
  <AppLayout>
    <div class="mx-auto w-full max-w-5xl space-y-5">
      <InlineNotification
        v-if="missingAddon && !isAddon"
        tone="info"
        :title="`The ${missingAddon} add-on is not bound in this workspace`"
        message="The page you followed belongs to it. Bind it below to open its pages, or ask a workspace admin to."
        dismissible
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
