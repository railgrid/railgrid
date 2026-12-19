// The add-ons of the workspace the portal is open in: what its catalog
// offers, and which of them it has bound. The catalog page, the navigation
// and an add-on's own page all read the same list, so binding an add-on
// shows its pages at once.

import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { authFetch } from '@/auth/session'
import { authSessionRevision } from '@/auth/token'
import { addonRow, catalogURL, type AddonObject, type AddonRow } from '@/lib/extensionsApi'
import { statusMessage } from '@/lib/tenancyApi'

export const useAddonsStore = defineStore('addons', () => {
  const addons = ref<AddonRow[]>([])
  const loading = ref(false)
  // loaded says the list is the answer for `scope`, not a leftover or a blank.
  const loaded = ref(false)
  const error = ref('')
  // scope is the workspace the list is for, as "<organization>:<workspace>".
  const scope = ref('')
  let generation = 0

  // withPages are the bound add-ons that bring pages of their own.
  const withPages = computed(() => addons.value.filter(addon => addon.bound && addon.hasUI))
  // withDocks are the bound add-ons with pages whose element the console
  // also mounts over every page of the workspace.
  const withDocks = computed(() => withPages.value.filter(addon => addon.dock))

  function clear() {
    generation++
    addons.value = []
    loading.value = false
    loaded.value = false
    error.value = ''
    scope.value = ''
  }

  function commitCatalog(orgUUID: string, workspaceUUID: string, items: AddonObject[]) {
    generation++
    scope.value = `${orgUUID}:${workspaceUUID}`
    addons.value = items.map(addonRow).sort((a, b) => a.displayName.localeCompare(b.displayName))
    loaded.value = true
    loading.value = false
    error.value = ''
  }

  function commitError(orgUUID: string, workspaceUUID: string, message: string) {
    generation++
    scope.value = `${orgUUID}:${workspaceUUID}`
    addons.value = []
    loaded.value = false
    loading.value = false
    error.value = message || 'Could not load add-ons.'
  }

  async function retry() {
    const sep = scope.value.indexOf(':')
    if (sep <= 0) return
    const orgUUID = scope.value.slice(0, sep)
    const workspaceUUID = scope.value.slice(sep + 1)
    if (!orgUUID || !workspaceUUID) return
    await load(orgUUID, workspaceUUID)
  }

  // load reads the catalog of a team workspace. Asking for the workspace the
  // list is already for reads it again, keeping what is shown meanwhile.
  async function load(orgUUID: string, workspaceUUID: string) {
    const wanted = `${orgUUID}:${workspaceUUID}`
    if (scope.value !== wanted) {
      clear()
      scope.value = wanted
    }
    const revision = ++generation
    const session = authSessionRevision()
    loading.value = true
    error.value = ''
    try {
      const response = await authFetch(catalogURL(orgUUID, workspaceUUID))
      if (revision !== generation || session !== authSessionRevision()) return
      if (!response.ok) {
        throw new Error((await statusMessage(response)) || `Could not load add-ons (HTTP ${response.status}).`)
      }
      const list = (await response.json()) as { items?: AddonObject[] }
      if (revision !== generation || session !== authSessionRevision()) return
      addons.value = (list.items ?? []).map(addonRow).sort((a, b) => a.displayName.localeCompare(b.displayName))
      loaded.value = true
    } catch (e) {
      if (revision !== generation || session !== authSessionRevision()) return
      error.value = e instanceof Error ? e.message : 'Could not load add-ons.'
    } finally {
      if (revision === generation && session === authSessionRevision()) loading.value = false
    }
  }

  return { addons, withPages, withDocks, loading, loaded, error, scope, load, commitCatalog, commitError, retry, clear }
})
