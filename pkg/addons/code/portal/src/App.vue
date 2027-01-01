<script setup lang="ts">
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import { computed, provide, ref, watch } from 'vue'
import { GitBranch, Package, Plug } from 'lucide-vue-next'
import type { RailgridContext } from './types'
import { setAPIContext, setBasePath } from './api'
import ConnectionsView from './views/ConnectionsView.vue'
import ConnectionCreateView from './views/ConnectionCreateView.vue'
import ConnectionDetailView from './views/ConnectionDetailView.vue'
import RepositoriesView from './views/RepositoriesView.vue'
import RepositoryCreateView from './views/RepositoryCreateView.vue'
import RepoDetailView from './views/RepoDetailView.vue'
import PackagesView from './views/PackagesView.vue'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { resolveConfirm } from '@portal/portalkit/confirm'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import { createResourceDeletions } from './refresh'
import Tabs from '@portal/portalkit/Tabs.vue'
import { contextGenerationKey } from './context'
import {
  clearCodeReturnIntent,
  codeJourneyStorage,
  codeJourneyTenantKey,
  readCodeReturnIntent,
  writeCodeReturnIntent,
  type CodeReturnPath,
} from './journey'
import { parseCodeSubPath, type CodeRoute } from './routes'

// Sub-path routing (the console hands down what follows its /addons/code page):
//   ''  | 'connections'        → Connections
//   'connections/<name>'       → ConnectionDetail
//   'repositories'             → Repositories
//   'repositories/<name>'      → RepoDetail
//   'packages'                 → Packages (workspace-wide)
//   'create/connection/token'  → token connection creation
//   'create/connection/github' → GitHub OAuth connection creation
//   'create/connection/app'    → GitHub App creation, or an existing App's installation
//   'create/repository'        → repository creation
const props = defineProps<{ ctx: RailgridContext | null }>()
provideAgentThreadReturn(() => props.ctx?.agentThreadReturn)

const route = computed<CodeRoute>(() => parseCodeSubPath(props.ctx?.subPath))
const contextGeneration = ref(0)
const viewGeneration = ref(0)
provide(contextGenerationKey, contextGeneration)
const contextInitialized = computed(() => props.ctx !== null)
const deletions = createResourceDeletions()
const journeyStorage = codeJourneyStorage()
const prerequisiteReturnPath = ref<CodeReturnPath | null>(null)
const prerequisiteExpectedPath = ref<string | null>(null)
const prerequisiteTenantKey = ref<string | null>(null)
let observedJourneyAuthorityKey: string | null = null
let deletionAuthority = ''

function journeyTenantKey(): string | null {
  if (!props.ctx?.cluster) return null
  const caller = props.ctx.user?.id || props.ctx.user?.email || null
  return codeJourneyTenantKey(props.ctx.cluster, caller)
}

function activeJourneyPath(): string {
  return (props.ctx?.subPath ?? '').replace(/^\/+|\/+$/g, '')
}

// Feed authority into the API client and fence mutations synchronously.
// Only caller/workspace identity changes remount routes; a replacement
// transport retains their useful snapshots, collection controls, and form
// drafts.
watch(
  [
    () => props.ctx?.basePath,
    () => props.ctx?.cluster,
    () => props.ctx?.user?.id || props.ctx?.user?.email,
    () => props.ctx?.user?.email,
    () => props.ctx?.fetch,
  ],
  ([basePath, tenant, userSub, userEmail], previous) => {
    const authority = [basePath, tenant, userSub, userEmail]
    const authorityChanged = !previous.length || authority.some((value, index) => value !== previous[index])
    // This must run synchronously. The keyed route remount is a Vue render
    // effect and therefore happens later; an async form continuation can
    // otherwise commit between the context update and that unmount.
    if (authorityChanged) {
      contextGeneration.value += 1
      // The dialog is module-global, so remounting the routed page is not enough
      // to revoke a confirmation opened under the previous authority.
      resolveConfirm(false)
      const nextDeletionAuthority = JSON.stringify([basePath ?? '', tenant ?? '', userSub ?? ''])
      if (nextDeletionAuthority !== deletionAuthority) {
        viewGeneration.value += 1
        deletions.clear()
      }
      deletionAuthority = nextDeletionAuthority
    }
    // A replacement host transport belongs to the same scope; update the
    // client without discarding its collection search, filters, and drafts.
    setBasePath(basePath)
    setAPIContext({ fetch: props.ctx?.fetch, tenant, user: userSub, track: props.ctx?.track })
  },
  { immediate: true, flush: 'sync' },
)
watch(
  () => [props.ctx?.cluster, props.ctx?.subPath, props.ctx?.user?.id || props.ctx?.user?.email] as const,
  () => {
    const tenantKey = journeyTenantKey()
    const activePath = activeJourneyPath()
    if (observedJourneyAuthorityKey && observedJourneyAuthorityKey !== tenantKey) {
      clearCodeReturnIntent(journeyStorage, observedJourneyAuthorityKey)
    }
    observedJourneyAuthorityKey = tenantKey
    const storedReturnPath = tenantKey
      ? readCodeReturnIntent(journeyStorage, tenantKey, activePath)
      : null
    if (storedReturnPath) {
      prerequisiteReturnPath.value = storedReturnPath
      prerequisiteExpectedPath.value = null
      prerequisiteTenantKey.value = tenantKey
      return
    }

    // Storage is reload continuity, not live-transition authority. Preserve an
    // intent seeded by the prerequisite CTA when storage is blocked or full,
    // but only for the exact tenant and route that CTA selected.
    if (prerequisiteReturnPath.value
      && prerequisiteExpectedPath.value === activePath
      && prerequisiteTenantKey.value === tenantKey) {
      prerequisiteExpectedPath.value = null
      return
    }
    prerequisiteReturnPath.value = null
    prerequisiteExpectedPath.value = null
    prerequisiteTenantKey.value = null
  },
  { immediate: true },
)

const hasTenant = computed(() => !!props.ctx?.cluster)

const tabs = [
  { id: 'connections', label: 'Connections', icon: Plug },
  { id: 'repositories', label: 'Repositories', icon: GitBranch },
  { id: 'packages', label: 'Packages', icon: Package },
] as const

// dispatchNavigation moves the address bar through the console's router
// (ctx.navigate), so back and forward work across the add-on's pages. path is
// the trailing segment below the add-on's own page.
function dispatchNavigation(path: string, options: { replace?: boolean } = {}) {
  props.ctx?.navigate(path.replace(/^\/+/, ''), options)
}

function clearCurrentJourneyIntent(): void {
  const tenantKey = journeyTenantKey()
  if (tenantKey) clearCodeReturnIntent(journeyStorage, tenantKey)
}

function navigate(path: string, options: { replace?: boolean } = {}) {
  prerequisiteReturnPath.value = null
  prerequisiteExpectedPath.value = null
  prerequisiteTenantKey.value = null
  clearCurrentJourneyIntent()
  dispatchNavigation(path, options)
}

function startRepositoryConnection(): void {
  const expectedPath = 'create/connection/token'
  const tenantKey = journeyTenantKey()
  prerequisiteReturnPath.value = route.value.create?.resource === 'repository' && route.value.create.mode === 'import' ? 'import/repository' : 'create/repository'
  prerequisiteExpectedPath.value = expectedPath
  prerequisiteTenantKey.value = tenantKey
  if (tenantKey) writeCodeReturnIntent(journeyStorage, tenantKey, prerequisiteReturnPath.value, expectedPath)
  dispatchNavigation(expectedPath)
}

function completeConnectionPrerequisite(success: boolean, connectionName?: string): void {
  const returnPath = prerequisiteReturnPath.value
  prerequisiteReturnPath.value = null
  prerequisiteExpectedPath.value = null
  prerequisiteTenantKey.value = null
  clearCurrentJourneyIntent()
  if (returnPath) {
    dispatchNavigation(success ? returnPath : 'repositories', { replace: true })
    return
  }
  dispatchNavigation(success && connectionName
    ? `connections/${encodeURIComponent(connectionName)}`
    : 'connections', { replace: true })
}
</script>

<template>
  <div class="app">
    <LoadingSkeleton v-if="!contextInitialized" class="page" label="Loading workspace context…" tabs />

    <template v-else>
      <template v-if="!route.repo && !route.connection">
        <template v-if="!route.create">
          <Tabs :tabs="tabs" :active="route.page" aria-label="Code provider sections" @select="navigate" />
        </template>
      </template>

      <p v-if="!hasTenant" class="empty">Select a workspace to manage code.</p>

      <template v-else>
        <ConnectionCreateView
          v-if="route.create?.resource === 'connection'"
          :key="`${viewGeneration}:create-connection:${route.create.method}`"
          :method="route.create.method"
          :deletions="deletions"
          @cancel="completeConnectionPrerequisite(false)"
          @created="(n: string) => completeConnectionPrerequisite(true, n)"
        />
        <RepositoryCreateView
          v-if="route.create?.resource === 'repository'"
          :key="`${viewGeneration}:create-repository:${route.create.mode || 'create'}`"
          :mode="route.create.mode || 'create'"
          :deletions="deletions"
          @cancel="navigate('repositories', { replace: true })"
          @created="(n: string) => navigate('repositories/' + encodeURIComponent(n), { replace: true })"
          @imported="navigate('repositories', { replace: true })"
          @create-connection="startRepositoryConnection"
        />
        <ConnectionDetailView v-if="route.page === 'connections' && route.connection" :key="`${viewGeneration}:connection:${route.connection}`" :name="route.connection" :deletions="deletions" @back="navigate('connections')" />
        <RepoDetailView
          v-if="route.repo"
          :key="`${viewGeneration}:repository:${route.repo}`"
          :name="route.repo"
          :deletions="deletions"
          @back="navigate('repositories')"
          @deleted="navigate('repositories', { replace: true })"
        />
        <PackagesView v-if="route.page === 'packages'" :key="`${viewGeneration}:packages`" @open="(n: string) => navigate('repositories/' + encodeURIComponent(n))" />

        <!-- Keep collection-local query/filter/page/scroll state while a routed
             create or detail surface is active. The context key still drops the
             cache immediately when workspace authority changes. -->
        <KeepAlive :max="1">
          <ConnectionsView
            v-if="route.page === 'connections' && !route.create && !route.connection"
            :key="`${viewGeneration}:connections`"
            :deletions="deletions"
            @open="(n: string) => navigate('connections/' + encodeURIComponent(n))"
            @create="(method: 'token' | 'github' | 'app') => navigate('create/connection/' + method)"
          />
        </KeepAlive>
        <KeepAlive :max="1">
          <RepositoriesView
            v-if="route.page === 'repositories' && !route.create && !route.repo"
            :key="`${viewGeneration}:repositories`"
            :deletions="deletions"
            @open="(n: string) => navigate('repositories/' + encodeURIComponent(n))"
            @create="(mode?: string) => navigate(mode === 'import' ? 'import/repository' : 'create/repository')"
            @create-connection="startRepositoryConnection"
          />
        </KeepAlive>
      </template>
    </template>

    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>
