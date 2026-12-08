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
  The console's Agents overlay (v1's AgentOverlay.vue): a panel over any page
  of a workspace that has bound the agents add-on, with one agent's chat in
  it. The chat is the agents add-on's own element, <railgrid-addon-agents>,
  loaded through the same trusted-script path as its page
  (addons/addonScript.ts) and told it is an overlay by its context's
  `overlay` field (addons/overlayContext.ts). The console supplies what the
  person is looking at (addons/pageContext.ts), read when a message is sent.

  It is not offered on the agents add-on's own pages, which are the chat.
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Bot, Loader2 } from 'lucide-vue-next'
import type { AddonContext, AddonTarget } from '@/addons/addonContext'
import { createAddonFetch } from '@/addons/addonFetch'
import { resolveAddonTarget } from '@/addons/addonNavigation'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { coreAddonScript, loadAddonScript } from '@/addons/addonScript'
import { offerAssistantEvent } from '@/addons/assistantEvents'
import { assistantDraftKey, takeChatHandoff } from '@/addons/chatHandoff'
import type { AddonOverlay } from '@/addons/overlayContext'
import { pageResource, type PageContext } from '@/addons/pageContext'
import { portalRoutePath } from '@/portalkit/navigation'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useAddonsStore } from '@/stores/addons'
import { AGENTS_ADDON, useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const tenant = useTenantStore()
const theme = useThemeStore()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const { scopePath } = useScopedNavigation()

const onAgentsPage = computed(() => route.name === 'addon' && route.params.addon === AGENTS_ADDON)
const offered = computed(() => overlay.available && !onAgentsPage.value)
const cluster = computed(() => overlay.cluster)

// Leaving the workspace, or arriving on the agents add-on's own pages,
// closes the panel.
watch([() => overlay.scope, offered], ([, isOffered], [previousScope]) => {
  if (!isOffered || overlay.scope !== previousScope) overlay.close()
})

const mount = ref<HTMLElement | null>(null)
const panel = ref<HTMLElement | null>(null)
const launcher = ref<HTMLButtonElement | null>(null)
const loading = ref(false)
const failure = ref('')
let element: AddonElement | null = null
let epoch = 0
let ended = new AbortController()

function detach() {
  epoch++
  ended.abort(new DOMException('The Agents panel closed', 'AbortError'))
  ended = new AbortController()
  if (element) {
    element.railgridContext = null
    element.remove()
    element = null
  }
}

function resolveTarget(target: AddonTarget) {
  const resolved = resolveAddonTarget(target, name => addons.withPages.some(row => row.name === name))
  if (!resolved) return null
  return { path: scopePath(resolved.path), query: resolved.query, hash: resolved.hash }
}

// shownByPage offers an object the person opens from the overlay to the
// add-on page in view, when it is that add-on's (addons/assistantEvents.ts).
// true: the page showed it, and the console stays where it is.
function shownByPage(target: AddonTarget): boolean {
  if (!('addon' in target) || route.name !== 'addon' || route.params.addon !== target.addon) return false
  const path = (target.path ?? '').replace(/^\/+/, '')
  const resource = pageResource(target.addon, path, resourceRouteCatalog(addons.withPages))
  if (!resource) return false
  return offerAssistantEvent(target.addon, { type: 'resource', resource: resource.resource, name: resource.name, path })
}

// pageContext is what the person is looking at now: the console's route,
// the add-on page in view, and the object a resource route says it shows.
function pageContext(): PageContext | null {
  const workspace = tenant.activeWorkspace
  if (!workspace) return null
  const addon = route.name === 'addon' ? String(route.params.addon ?? '') || null : null
  const rest = route.params.subPath
  const view = addon ? (Array.isArray(rest) ? rest : rest ? [rest] : []).join('/') || null : null
  const context: PageContext = {
    workspace: workspace.displayName?.trim() || workspace.uuid,
    addon,
    path: portalRoutePath(route.path),
    view,
  }
  const resource = pageResource(addon, view, resourceRouteCatalog(addons.withPages))
  if (resource) context.resource = resource
  return context
}

function context(current: number): AddonContext {
  const base = scopePath(`/addons/${AGENTS_ADDON}`)
  const overlayContext: AddonOverlay = {
    agent: overlay.agent,
    selectAgent: name => { if (current === epoch) overlay.select(name) },
    pageContext: () => (current === epoch ? pageContext() : null),
    close: () => { if (current === epoch) overlay.close() },
  }
  return {
    addon: AGENTS_ADDON,
    user: auth.user ? { id: auth.user.userId, email: auth.user.email } : null,
    cluster: cluster.value,
    orgUUID: tenant.orgUUID ?? '',
    workspaceUUID: tenant.activeWorkspace?.uuid ?? '',
    theme: theme.resolved,
    basePath: router.resolve(base).href,
    // The overlay does not route: its element always renders the chat.
    subPath: '',
    fetch: createAddonFetch({
      addon: AGENTS_ADDON,
      cluster: cluster.value,
      getToken: () => auth.getValidToken(),
      isCurrent: () => current === epoch,
      ended: ended.signal,
    }),
    // A page of the add-on is the full page, and the panel closes for it.
    navigate: (to, options) => {
      if (current !== epoch) return
      const target = to ? `${base}/${to.replace(/^\/+/, '')}` : base
      overlay.close()
      void (options?.replace ? router.replace(target) : router.push(target))
    },
    openTerminal: () => {},
    downloadKubeconfig: async () => { throw new Error('Not available in the Agents panel.') },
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
    // An add-on page's askAssistant: drafted in whichever agent's chat the
    // overlay shows.
    takeChatHandoff: () => (current === epoch
      ? takeChatHandoff(assistantDraftKey(cluster.value, auth.user?.userId || auth.user?.email || ''))
      : undefined),
    overlay: overlayContext,
  }
}

async function attach() {
  detach()
  failure.value = ''
  if (!overlay.open || !offered.value || !cluster.value || !mount.value) return
  const current = epoch
  loading.value = true
  try {
    await loadAddonScript(coreAddonScript(AGENTS_ADDON))
  } catch (e) {
    if (current !== epoch) return
    failure.value = e instanceof Error ? e.message : 'The Agents panel could not be loaded.'
    return
  } finally {
    if (current === epoch) loading.value = false
  }
  if (current !== epoch || !mount.value) return
  element = document.createElement(coreAddonScript(AGENTS_ADDON).tag) as AddonElement
  element.railgridContext = context(current)
  mount.value.appendChild(element)
}

// A draft offered while the panel is open opens it afresh: the chat takes a
// draft when it starts.
watch([() => overlay.open, () => overlay.drafts, offered, cluster, mount], () => void attach(), { flush: 'post' })
// The chosen agent and the theme are the same element told again.
watch([() => overlay.agent, () => theme.resolved], () => {
  if (element?.railgridContext) element.railgridContext = context(epoch)
})
onBeforeUnmount(detach)

function toggle() {
  if (overlay.open) overlay.close()
  else overlay.openOverlay()
}

function onKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented) return
  // A dialog or menu inside the chat closes first.
  if (event.target instanceof Element && event.target.closest('[role="dialog"], [role="menu"], [role="listbox"]')) return
  overlay.close()
  launcher.value?.focus()
}
</script>

<template>
  <template v-if="offered">
    <button
      v-show="!overlay.open"
      ref="launcher"
      type="button"
      class="agents-overlay-launcher"
      aria-label="Ask an agent"
      title="Ask an agent about this page"
      @click="toggle"
    >
      <Bot class="h-5 w-5" :stroke-width="1.75" aria-hidden="true" />
    </button>
    <aside
      v-if="overlay.open"
      ref="panel"
      class="agents-overlay-panel"
      role="complementary"
      aria-label="Agents"
      @keydown="onKeydown"
    >
      <InlineNotification
        v-if="failure"
        class="m-3"
        tone="error"
        title="Could not open the Agents panel"
        :message="failure"
        action-label="Retry"
        :action-busy="loading"
        @action="attach"
      />
      <div v-else-if="loading" class="flex items-center gap-2 p-4 text-[12px] text-text-muted" role="status">
        <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
        Opening Agents…
      </div>
      <!-- The add-on's element is attached here by hand: it is not Vue's. -->
      <div ref="mount" class="agents-overlay-mount" />
    </aside>
  </template>
</template>

<style scoped>
.agents-overlay-launcher {
  position: fixed;
  right: 16px;
  bottom: calc(16px + var(--k-toast-bottom-offset, 0px));
  z-index: 60;
  display: grid;
  place-items: center;
  width: 44px;
  height: 44px;
  border-radius: 9999px;
  border: 1px solid var(--color-border-default);
  background: var(--color-accent);
  color: var(--color-on-accent);
  box-shadow: 0 6px 20px rgb(0 0 0 / 0.18);
  cursor: pointer;
}
.agents-overlay-launcher:hover { filter: brightness(1.08); }
.agents-overlay-launcher:focus-visible { outline: 2px solid var(--color-accent); outline-offset: 3px; }
.agents-overlay-panel {
  position: fixed;
  top: 0;
  right: 0;
  bottom: 0;
  z-index: 60;
  display: flex;
  flex-direction: column;
  width: min(440px, 100vw);
  background: var(--color-surface);
  border-left: 1px solid var(--color-border-default);
  box-shadow: -12px 0 32px rgb(0 0 0 / 0.16);
}
.agents-overlay-mount { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
.agents-overlay-mount :deep(railgrid-addon-agents) { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
.agents-overlay-mount :deep(.agents-vue-root) { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
@media (max-width: 640px) {
  .agents-overlay-panel { width: 100vw; border-left: 0; }
}
</style>
