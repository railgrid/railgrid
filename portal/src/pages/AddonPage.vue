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
  An add-on's pages. The add-on brings them as a micro-frontend: one script
  that defines the custom element <railgrid-addon-{name}>, which this page
  loads, attaches, and keeps told about the workspace through its
  `railgridContext` property (addons/addonContext.ts).

  The script runs as trusted code in this document, with everything the
  portal itself can reach. That is why only an add-on the workspace has bound
  and the catalog says has pages is ever loaded, and why the hub serves a
  micro-frontend for the platform's own add-ons only.
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Loader2 } from 'lucide-vue-next'
import type { AddonContext, AddonTarget } from '@/addons/addonContext'
import { createAddonFetch } from '@/addons/addonFetch'
import { resolveAddonTarget } from '@/addons/addonNavigation'
import { pointKubeconfigAt, withToken, workspaceSubPath } from '@/addons/addonKubeconfig'
import { addonTag, loadAddonScript } from '@/addons/addonScript'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { chatHandoffKey, takeChatHandoff } from '@/addons/chatHandoff'
import { authFetch } from '@/auth/session'
import { loadAuth } from '@/auth/token'
import AppLayout from '@/components/AppLayout.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { kubeconfigURL, statusMessage } from '@/lib/tenancyApi'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useAddonsStore } from '@/stores/addons'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const tenant = useTenantStore()
const theme = useThemeStore()
const addons = useAddonsStore()
const terminals = useTerminalSessionsStore()
const { scopePath } = useScopedNavigation()

const name = computed(() => String(route.params.addon ?? ''))
const subPath = computed(() => {
  const rest = route.params.subPath
  return (Array.isArray(rest) ? rest : rest ? [rest] : []).join('/')
})
const workspace = computed(() => tenant.activeWorkspace)
const cluster = computed(() => workspace.value?.clusterName ?? '')
const addon = computed(() => addons.withPages.find(row => row.name === name.value) ?? null)
// The catalog decides: until it has answered for this workspace nothing loads.
const catalogReady = computed(() =>
  addons.loaded && !!tenant.orgUUID && !!workspace.value && addons.scope === `${tenant.orgUUID}:${workspace.value.uuid}`)

const mount = ref<HTMLElement | null>(null)
const loading = ref(false)
const failure = ref('')
let element: AddonElement | null = null
// epoch ends a context: its fetch refuses once the page has moved on.
let epoch = 0
// ended aborts with the epoch, cutting the context's requests still open (a
// watch) as well as refusing new ones.
let ended = new AbortController()

function detach() {
  epoch++
  ended.abort(new DOMException('The workspace has changed', 'AbortError'))
  ended = new AbortController()
  if (element) {
    element.railgridContext = null
    element.remove()
    element = null
  }
}

// downloadKubeconfig saves the workspace's kubeconfig pointed at a path
// below the workspace: see addons/addonKubeconfig.ts.
async function downloadKubeconfig(org: string, workspaceUUID: string, clusterName: string, target: { path: string; name: string }) {
  const subPath = workspaceSubPath(target.path)
  if (!subPath || !/^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/.test(target.name)) throw new Error('The add-on asked for a kubeconfig the portal cannot write.')
  const response = await authFetch(kubeconfigURL(org, workspaceUUID))
  if (!response.ok) throw new Error((await statusMessage(response)) || `Could not get the kubeconfig (HTTP ${response.status}).`)
  let text = pointKubeconfigAt(await response.text(), clusterName, subPath, target.name)
  if (text === null) throw new Error('The workspace\'s kubeconfig is not for this workspace\'s cluster.')
  const stored = loadAuth()
  if (stored && !stored.issuerUrl) text = withToken(text, stored.idToken)
  const link = document.createElement('a')
  link.href = URL.createObjectURL(new Blob([text], { type: 'application/yaml' }))
  link.download = `${target.name}.kubeconfig`
  link.click()
  URL.revokeObjectURL(link.href)
}

// resolveTarget is where an add-on's hrefFor/navigateTo target leads, in this
// workspace (addons/addonNavigation.ts), or null when refused.
function resolveTarget(target: AddonTarget) {
  const resolved = resolveAddonTarget(target, addonName => addons.withPages.some(row => row.name === addonName))
  if (!resolved) return null
  return { path: scopePath(resolved.path), query: resolved.query, hash: resolved.hash }
}

function context(current: number): AddonContext {
  const base = scopePath(`/addons/${name.value}`)
  const signal = ended.signal
  const org = tenant.orgUUID ?? ''
  const workspaceUUID = workspace.value?.uuid ?? ''
  const clusterName = cluster.value
  return {
    addon: name.value,
    user: auth.user ? { id: auth.user.userId, email: auth.user.email } : null,
    cluster: cluster.value,
    orgUUID: tenant.orgUUID ?? '',
    workspaceUUID: workspace.value?.uuid ?? '',
    theme: theme.resolved,
    basePath: router.resolve(base).href,
    subPath: subPath.value,
    fetch: createAddonFetch({
      addon: name.value,
      cluster: cluster.value,
      getToken: () => auth.getValidToken(),
      isCurrent: () => current === epoch,
      ended: signal,
    }),
    navigate: (to, options) => {
      if (current !== epoch) return
      const target = to ? `${base}/${to.replace(/^\/+/, '')}` : base
      void (options?.replace ? router.replace(target) : router.push(target))
    },
    openTerminal: session => {
      const subPath = workspaceSubPath(session.path)
      if (current !== epoch || !subPath) return
      terminals.openSession({ path: `/clusters/${encodeURIComponent(clusterName)}/${subPath}`, displayName: session.title })
    },
    downloadKubeconfig: async target => {
      if (current !== epoch) throw new DOMException('The workspace has changed', 'AbortError')
      await downloadKubeconfig(org, workspaceUUID, clusterName, target)
    },
    hrefFor: target => {
      if (current !== epoch) return null
      const location = resolveTarget(target)
      return location ? router.resolve(location).href : null
    },
    navigateTo: (target, options) => {
      if (current !== epoch) return false
      const location = resolveTarget(target)
      if (!location) return false
      void (options?.replace ? router.replace(location) : router.push(location))
      return true
    },
    resourceRoutes: () => (current === epoch ? resourceRouteCatalog(addons.withPages) : []),
    takeChatHandoff: agent => (current === epoch && name.value === 'agents'
      ? takeChatHandoff(chatHandoffKey(clusterName, auth.user?.userId || auth.user?.email || '', agent))
      : undefined),
  }
}

async function attach() {
  detach()
  failure.value = ''
  if (!addon.value || !cluster.value || !mount.value) return
  const current = epoch
  loading.value = true
  try {
    await loadAddonScript(name.value)
  } catch (e) {
    if (current !== epoch) return
    failure.value = e instanceof Error ? e.message : 'The add-on\'s interface could not be loaded.'
    return
  } finally {
    if (current === epoch) loading.value = false
  }
  if (current !== epoch || !mount.value) return
  element = document.createElement(addonTag(name.value)) as AddonElement
  // The context is there before the element is attached, so its first
  // render already knows where it is.
  element.railgridContext = context(current)
  mount.value.appendChild(element)
}

// A different add-on or workspace is a different element and a new context.
watch([name, cluster, () => addon.value?.name, mount], () => void attach(), { immediate: true, flush: 'post' })
// The same page moving on (its own routing, the theme) is the same element
// told again. The fetch stays: it is for the same workspace.
watch([subPath, () => theme.resolved], () => {
  if (element?.railgridContext) {
    element.railgridContext = { ...element.railgridContext, subPath: subPath.value, theme: theme.resolved }
  }
})
onBeforeUnmount(detach)
</script>

<template>
  <AppLayout>
    <div class="addon-page">
      <div v-if="!catalogReady && !addons.error" class="flex items-center gap-2 py-10 text-[12px] text-text-muted" role="status">
        <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
        Loading…
      </div>
      <InlineNotification
        v-else-if="addons.error"
        tone="error"
        title="Could not load this workspace's add-ons"
        :message="addons.error"
        action-label="Retry"
        :action-busy="addons.loading"
        @action="tenant.orgUUID && workspace && addons.load(tenant.orgUUID, workspace.uuid)"
      />
      <div v-else-if="!addon" class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center">
        <h1 class="text-[13px] font-semibold text-text-primary">This add-on is not in this workspace</h1>
        <p class="mx-auto mt-1 max-w-sm text-[12px] text-text-secondary">
          A workspace admin can bind it from the workspace's add-ons.
        </p>
        <router-link :to="scopePath('/addons')" class="k-btn k-btn--ghost mt-4 text-[12px]">Go to add-ons</router-link>
      </div>
      <template v-else>
        <InlineNotification
          v-if="failure"
          tone="error"
          :title="`Could not open ${addon.displayName}`"
          :message="failure"
          action-label="Retry"
          :action-busy="loading"
          @action="attach"
        />
        <div v-else-if="loading" class="flex items-center gap-2 py-10 text-[12px] text-text-muted" role="status">
          <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
          Opening {{ addon.displayName }}…
        </div>
      </template>
      <!-- The add-on's element is attached here by hand: it is not Vue's. -->
      <div ref="mount" />
    </div>
  </AppLayout>
</template>
