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
  One add-on's dock: its element, <railgrid-addon-{name}>, loaded through the
  same trusted-script path as its page (addons/addonScript.ts) and told it is
  a dock by its context's `dock` field (addons/dockContext.ts). AddonDocks.vue
  keys this component by workspace, cluster, person and add-on, so the element
  lives exactly as long as all four stay the same, across every page.
-->
<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { AddonContext } from '@/addons/addonContext'
import { createAddonFetch } from '@/addons/addonFetch'
import { workspaceSubPath } from '@/addons/addonKubeconfig'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { coreAddonScript, loadAddonScript } from '@/addons/addonScript'
import { useAddonContextUser } from '@/addons/useAddonContextUser'
import { notifySessionExpired } from '@/auth/session'
import type { DockInsets } from '@/lib/dockLayout'
import { useConsolePage } from '@/composables/useConsolePage'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useAddonDocksStore } from '@/stores/addonDocks'
import { useAddonsStore } from '@/stores/addons'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const props = defineProps<{
  addon: string
  insets: DockInsets
}>()

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const tenant = useTenantStore()
const theme = useThemeStore()
const addons = useAddonsStore()
const docks = useAddonDocksStore()
const terminals = useTerminalSessionsStore()
const { scopePath } = useScopedNavigation()
const { pageContext, resolveTarget, shownByPage } = useConsolePage()
const contextUser = useAddonContextUser(auth)

// The workspace this dock is for. The parent's key changes with it, so it
// never changes under a mounted element.
const cluster = docks.cluster
const orgUUID = tenant.orgUUID ?? ''
const workspaceUUID = tenant.activeWorkspace?.uuid ?? ''

const mount = ref<HTMLElement | null>(null)
let element: AddonElement | null = null
let epoch = 0
let ended = new AbortController()
let addonFetch: AddonContext['fetch'] | null = null

function context(current: number): AddonContext {
  const name = props.addon
  const base = scopePath(`/addons/${name}`)
  return {
    addon: name,
    user: contextUser.value,
    cluster,
    orgUUID,
    workspaceUUID,
    theme: theme.resolved,
    basePath: router.resolve(base).href,
    // A dock does not route: it is over whatever page is open.
    subPath: '',
    fetch: addonFetch!,
    // The address bar belongs to the page under the dock. The dock keeps its
    // own views in its own state, and goes to a page with navigateTo.
    navigate: () => {},
    openTerminal: session => {
      const path = workspaceSubPath(session.path)
      if (current !== epoch || !path) return
      terminals.openSession({ path: `/clusters/${encodeURIComponent(cluster)}/${path}`, displayName: session.title })
    },
    downloadKubeconfig: async () => { throw new Error('Not available in a dock.') },
    hrefFor: target => {
      if (current !== epoch) return null
      const location = resolveTarget(target)
      return location ? router.resolve(location).href : null
    },
    navigateTo: (target, options) => {
      if (current !== epoch) return false
      const location = resolveTarget(target)
      if (!location) return false
      if (shownByPage(target)) return true
      void (options?.replace ? router.replace(location) : router.push(location))
      return true
    },
    resourceRoutes: () => (current === epoch ? resourceRouteCatalog(addons.withPages) : []),
    dockAvailable: addon => current === epoch && docks.available(addon),
    openDock: (addon, payload) => { if (current === epoch) docks.open(addon, payload) },
    docks: () => (current === epoch ? docks.mountedDocks() : []),
    members: () => (current === epoch ? docks.listMembers() : Promise.reject(new DOMException('The dock has closed', 'AbortError'))),
    dock: {
      pageContext: () => (current === epoch ? pageContext(cluster) : null),
      insets: { top: props.insets.top, right: props.insets.right, bottom: props.insets.bottom, left: props.insets.left, bottomRight: props.insets.bottomRight },
      reserve: edges => { if (current === epoch) docks.reserve(name, edges) },
      pendingOpen: docks.pending[name] ?? null,
      consumeOpen: id => { if (current === epoch) docks.consume(name, id) },
    },
  }
}

function detach(): void {
  epoch++
  ended.abort(new DOMException('The dock has closed', 'AbortError'))
  ended = new AbortController()
  addonFetch = null
  docks.setMounted(props.addon, false)
  if (element) {
    element.railgridContext = null
    element.remove()
    element = null
  }
}

async function attach(): Promise<void> {
  detach()
  if (!cluster) return
  const current = epoch
  const script = coreAddonScript(props.addon)
  addonFetch = createAddonFetch({
    addon: props.addon,
    cluster,
    getToken: () => auth.getValidToken(),
    onUnauthorized: () => notifySessionExpired(),
    isCurrent: () => current === epoch,
    ended: ended.signal,
  })
  if (typeof customElements === 'undefined' || !customElements.get(script.tag)) {
    try {
      await loadAddonScript(script)
    } catch {
      // A dock is ambient: one that cannot load leaves the page as it is,
      // and the add-on's own page says what went wrong when opened.
      return
    }
  }
  if (current !== epoch || !mount.value) return
  element = document.createElement(script.tag) as AddonElement
  // The context is there before the element is attached, so its first
  // render already knows it is a dock.
  element.railgridContext = context(current)
  mount.value.appendChild(element)
  docks.setMounted(props.addon, true)
}

// The same dock moving on (the page under it, the theme, the person's name,
// the room it has, a page asking it to open) is the same element told again.
// What it reserved is not among these: insets never include it, so a dock
// attaching a panel is not told again because of it.
watch(
  [
    () => route.fullPath,
    () => theme.resolved,
    () => props.insets.top,
    () => props.insets.right,
    () => props.insets.bottom,
    () => props.insets.left,
    () => props.insets.bottomRight,
    () => docks.pending[props.addon],
    () => docks.mounted,
    () => addons.withPages,
    () => contextUser.value?.id,
    () => contextUser.value?.email,
    () => contextUser.value?.displayName,
  ],
  () => {
    if (element?.railgridContext) element.railgridContext = context(epoch)
  },
)

onMounted(() => void attach())
onBeforeUnmount(detach)
</script>

<template>
  <!-- The add-on's element is attached here by hand: it is not Vue's. It
       places what it shows with position: fixed, over the viewport. -->
  <div ref="mount" class="addon-dock" :data-addon="addon" />
</template>
