// What the surfaces mounted over every page (the Agents overlay, the add-on
// docks) know of the page under them and how they lead elsewhere: the page
// context they attach (addons/pageContext.ts), and where an add-on's
// hrefFor/navigateTo target goes in this workspace (addons/addonNavigation.ts).
// One place, so the overlay and the docks see the same page.

import { useRoute } from 'vue-router'
import type { AddonTarget } from '@/addons/addonContext'
import { resolveAddonTarget } from '@/addons/addonNavigation'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { offerAssistantEvent } from '@/addons/assistantEvents'
import { pageResource, type PageContext } from '@/addons/pageContext'
import { getActiveAddonViewState } from '@/addons/viewStateRegistry'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { portalRoutePath } from '@/portalkit/navigation'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

export function useConsolePage() {
  const route = useRoute()
  const tenant = useTenantStore()
  const addons = useAddonsStore()
  const { scopePath } = useScopedNavigation()

  // pageContext is what the person is looking at now: the console's route,
  // the add-on page in view, and the object a resource route says it shows.
  function pageContext(cluster: string): PageContext | null {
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
    const viewState = getActiveAddonViewState({ cluster, addon, view })
    if (viewState) context.viewState = viewState
    return context
  }

  // resolveTarget is where a target leads in this workspace, or null when
  // the console refuses it.
  function resolveTarget(target: AddonTarget) {
    const resolved = resolveAddonTarget(target, name => addons.withPages.some(row => row.name === name))
    if (!resolved) return null
    return { path: scopePath(resolved.path), query: resolved.query, hash: resolved.hash }
  }

  // shownByPage offers an object the person opens from a surface over the
  // page to the add-on page in view, when it is that add-on's
  // (addons/assistantEvents.ts). true: the page showed it, and the console
  // stays where it is.
  function shownByPage(target: AddonTarget): boolean {
    if (!('addon' in target) || route.name !== 'addon' || route.params.addon !== target.addon) return false
    const path = (target.path ?? '').replace(/^\/+/, '')
    const resource = pageResource(target.addon, path, resourceRouteCatalog(addons.withPages))
    if (!resource) return false
    return offerAssistantEvent(target.addon, { type: 'resource', resource: resource.resource, name: resource.name, path })
  }

  return { pageContext, resolveTarget, shownByPage }
}
