<script setup lang="ts">
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import { computed, ref, watch } from 'vue'
import CatalogPage from './views/CatalogPage.vue'
import ProvisionPage from './views/ProvisionPage.vue'
import InstanceListPage from './views/InstanceListPage.vue'
import InstanceDetailPage from './views/InstanceDetailPage.vue'
import MissingCredentialsPage from './views/MissingCredentialsPage.vue'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import Tabs from '@portal/portalkit/Tabs.vue'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import { Boxes, LayoutTemplate } from 'lucide-vue-next'
import { resolveConfirm } from '@portal/portalkit/confirm'
import { setBasePath, setHostFetch, setTenant, setTrack } from './api'
import { setLinkBase } from './links'
import { createResourceTombstones } from './refresh'
import { legacyInfrastructurePath, parseInfrastructureSubPath } from './routes'
import type { RailgridContext } from './types'

// Two top-level pages: 'templates' and 'instances'. Sub-routes:
//
//   ''                          → templates (default landing)
//   'templates'                 → templates
//   'templates/<name>'          → provision form for that template
//   'instances'                 → my instances
//   'instances/<name>'          → instance detail
//   'missing-credentials'       → onboarding error (provision side-effect)
//
// The console hands down what follows its page for this add-on as
// railgridContext.subPath; internal navigation goes back through
// railgridContext.navigate, so the browser URL stays in sync and refresh,
// back and forward land on the same page.

const props = defineProps<{ ctx: RailgridContext | null }>()
provideAgentThreadReturn(() => props.ctx?.agentThreadReturn)

const route = computed(() => parseInfrastructureSubPath(props.ctx?.subPath))
const tenantPath = computed(() => props.ctx?.cluster ?? null)
const catalogUserID = computed(() => props.ctx?.user?.id)
const contextInitialized = computed(() => props.ctx !== null)
const contextVersion = ref(0)
// Route-local pages remount during detail/list navigation, but acknowledged
// deletions must remain marked Deleting until a successful list proves the old
// UID is gone. Keep that state at the active authority boundary instead.
const instanceTombstones = createResourceTombstones()
let instanceTombstoneTenant: string | null | undefined

// React to ctx changes — basePath drives URL prefixes on fetches, and
// ctx.fetch is the host-owned transport that carries the caller's identity.
// The raw bearer is never read here: the host injects Authorization itself,
// so a token rotation is invisible to this bundle unless the host also hands
// it a new transport.
watch(
  [
    () => props.ctx?.basePath,
    () => props.ctx?.fetch,
    () => props.ctx?.cluster,
    () => props.ctx?.user?.id ?? props.ctx?.user?.email,
  ],
  ([basePath, hostFetch, tenant]) => {
    // Keep the existing API setters as the public context boundary. Each
    // setter invalidates in-flight reads, while this owner remounts pages so
    // no route-local state crosses an authority change.
    setBasePath(basePath)
    setLinkBase(basePath)
    setHostFetch(hostFetch)
    setTenant(tenant)
    setTrack(props.ctx?.track)
    resolveConfirm(false)
    // A new transport for the same workspace is still the same KRM authority.
    // Preserve deletion markers across it, but never across tenants.
    if (instanceTombstoneTenant !== tenant) instanceTombstones.clear()
    instanceTombstoneTenant = tenant
    contextVersion.value += 1
  },
  { immediate: true },
)

// navigate moves the console's address bar to the add-on's page plus path,
// through its router, so refresh, back and forward land on the same page.
// Children call it through their 'navigate' event. path is relative to the
// add-on's page ('templates', 'instances/foo', ...).
const rootRef = ref<HTMLElement | null>(null)
function navigate(path: string) {
  props.ctx?.navigate(path)
}

// Bridge legacy navigate('catalog' | 'provision' | 'instances' | 'detail' | 'missing-credentials')
// emits from the existing view components — they were written before URL
// routing existed. Maps each legacy verb to the new path scheme so we
// don't have to edit every child to know about the new contract.
function legacyNavigate(view: string) {
  navigate(legacyInfrastructurePath(view))
}

// The console has no sub-navigation of its own for an add-on: the two
// sections are tabs over the list pages.
const tabs = [
  { id: 'templates', label: 'Templates', icon: LayoutTemplate },
  { id: 'instances', label: 'Instances', icon: Boxes },
] as const
const showTabs = computed(() => (route.value.page === 'templates' || route.value.page === 'instances') && !route.value.id)

function selectTemplate(name: string) {
  navigate('templates/' + encodeURIComponent(name))
}
function selectInstance(name: string) {
  navigate('instances/' + encodeURIComponent(name))
}
function provisioned(name: string) {
  selectInstance(name)
}
</script>

<template>
  <div ref="rootRef" class="app">
    <!--
      Every routed page calls into api.ts on mount, which reads through
      the /clusters/<tenant> kube REST proxy. Without a tenant the call
      throws "no workspace selected" — accurate, but ugly. Gate page
      render on a non-empty tenantPath so the page only mounts when
      api.ts is ready. The host pushes ctx.tenant immediately after
      append; the wait is usually a single frame. When the user has
      genuinely no workspace selected, the friendly message below
      stays put until they pick one in the shell's sidebar chip.
    -->
    <LoadingSkeleton v-if="!contextInitialized" class="page" label="Loading workspace context…" tabs />
    <template v-else-if="!tenantPath">
      <section class="page">
        <header class="page-head">
          <div>
            <h2 class="page-title">Templates</h2>
            <p class="page-meta">Pick a template to provision into your tenant scope.</p>
          </div>
        </header>
        <div class="muted" role="status">
          Select a workspace from the org/workspace chip in the
          sidebar to view the catalog.
        </div>
      </section>
    </template>
    <Tabs v-if="contextInitialized && tenantPath && showTabs" :tabs="tabs" :active="route.page" aria-label="Infrastructure sections" @select="navigate" />
    <template v-if="!contextInitialized || !tenantPath" />
    <template v-else-if="route.page === 'templates' && !route.id">
      <CatalogPage :key="`catalog:${contextVersion}`" :user-id="catalogUserID" @select="selectTemplate" @navigate="legacyNavigate" />
    </template>
    <template v-else-if="route.page === 'templates' && route.id">
      <ProvisionPage
        :key="`provision:${contextVersion}:${route.id}`"
        :template-name="route.id"
        @navigate="legacyNavigate"
        @provisioned="provisioned"
      />
    </template>
    <template v-else-if="route.page === 'instances' && !route.id">
      <InstanceListPage
        :key="`instances:${contextVersion}`"
        :tombstones="instanceTombstones"
        @navigate="legacyNavigate"
        @select="selectInstance"
      />
    </template>
    <template v-else-if="route.page === 'instances' && route.id">
      <InstanceDetailPage
        :key="`instance:${contextVersion}:${route.id}`"
        :instance-name="route.id"
        :tombstones="instanceTombstones"
        @navigate="legacyNavigate"
      />
    </template>
    <template v-else-if="route.page === 'missing-credentials'">
      <MissingCredentialsPage :key="`credentials:${contextVersion}`" :tenant-path="tenantPath" @navigate="legacyNavigate" />
    </template>
    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>
