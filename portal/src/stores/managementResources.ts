// What the management pages list: every organization (and, on demand, its
// workspaces), every user and every add-on on the platform, and the platform
// services and workspace seeds its managers write. Each list keeps
// its own loading / loaded / error state, ignores a response that a newer
// request or another identity has superseded, and is forgotten on logout and
// account change, the same way the management store forgets isManager.
import { defineStore } from 'pinia'
import { computed, reactive, watch } from 'vue'
import { authFetch } from '@/auth/session'
import {
  addonRow,
  addonsURL,
  failureMessage,
  listItems,
  organizationRow,
  organizationsURL,
  seedRow,
  serviceRow,
  systemWorkspacesURL,
  userRow,
  usersURL,
  workspaceRow,
  workspaceSeedsURL,
  workspacesURL,
  type ManagementAddonRow,
  type ManagementObject,
  type ManagementOrganizationRow,
  type ManagementSeedRow,
  type ManagementServiceRow,
  type ManagementUserRow,
  type ManagementWorkspaceRow,
} from '@/lib/managementApi'
import { useAuthStore } from './auth'

export interface ManagementList<T> {
  rows: T[]
  // A request is in flight.
  loading: boolean
  // The list has been read successfully at least once.
  loaded: boolean
  // Why the latest read failed; rows keep the last successful result.
  error: string | null
}

const UNREACHABLE = 'Could not reach the hub. Check your connection and try again.'

function emptyList<T>(): ManagementList<T> {
  return { rows: [], loading: false, loaded: false, error: null }
}

export const useManagementResourcesStore = defineStore('managementResources', () => {
  const auth = useAuthStore()
  const organizations = reactive(emptyList<ManagementOrganizationRow>()) as ManagementList<ManagementOrganizationRow>
  const users = reactive(emptyList<ManagementUserRow>()) as ManagementList<ManagementUserRow>
  const addons = reactive(emptyList<ManagementAddonRow>()) as ManagementList<ManagementAddonRow>
  const services = reactive(emptyList<ManagementServiceRow>()) as ManagementList<ManagementServiceRow>
  const seeds = reactive(emptyList<ManagementSeedRow>()) as ManagementList<ManagementSeedRow>
  // Keyed by organization UUID; an entry exists once its workspaces were asked for.
  const workspaces = reactive<Record<string, ManagementList<ManagementWorkspaceRow>>>({})

  // Every request remembers the identity and the request it was; an answer
  // for anything else is dropped.
  let identityRevision = 0
  const latest = new Map<string, number>()
  let nextRequest = 0

  watch(() => JSON.stringify(auth.user), () => {
    identityRevision++
    latest.clear()
    Object.assign(organizations, emptyList())
    Object.assign(users, emptyList())
    Object.assign(addons, emptyList())
    Object.assign(services, emptyList())
    Object.assign(seeds, emptyList())
    for (const org of Object.keys(workspaces)) delete workspaces[org]
  }, { flush: 'sync' })

  async function load<T>(key: string, state: ManagementList<T>, url: string, row: (object: ManagementObject) => T, what: string): Promise<void> {
    const request = ++nextRequest
    const revision = identityRevision
    latest.set(key, request)
    const current = () => revision === identityRevision && latest.get(key) === request
    state.loading = true
    try {
      const resp = await authFetch(url)
      if (!current()) return
      if (!resp.ok) {
        const message = await failureMessage(resp, what)
        if (current()) state.error = message
        return
      }
      const rows = await listItems(resp, row)
      if (!current()) return
      state.rows = rows
      state.loaded = true
      state.error = null
    } catch {
      if (current()) state.error = UNREACHABLE
    } finally {
      if (current()) state.loading = false
    }
  }

  function loadOrganizations(): Promise<void> {
    return load('organizations', organizations, organizationsURL(), organizationRow, 'organizations')
  }

  function loadUsers(): Promise<void> {
    return load('users', users, usersURL(), userRow, 'users')
  }

  function loadAddons(): Promise<void> {
    return load('addons', addons, addonsURL(), addonRow, 'add-ons')
  }

  function loadServices(): Promise<void> {
    return load('services', services, systemWorkspacesURL(), serviceRow, 'platform services')
  }

  function loadSeeds(): Promise<void> {
    return load('seeds', seeds, workspaceSeedsURL(), seedRow, 'workspace seeds')
  }

  // ensureOrganizations reads the organizations once, for pages that only
  // use them to name things; a failure there leaves the UUIDs showing.
  function ensureOrganizations(): Promise<void> {
    if (organizations.loaded || organizations.loading || organizations.error) return Promise.resolve()
    return loadOrganizations()
  }

  // loadWorkspaces reads an organization's workspaces the first time they
  // are shown; force reads them again.
  function loadWorkspaces(orgUUID: string, options: { force?: boolean } = {}): Promise<void> {
    let state = workspaces[orgUUID]
    if (state && !options.force && (state.loaded || state.loading)) return Promise.resolve()
    if (!state) {
      workspaces[orgUUID] = emptyList<ManagementWorkspaceRow>()
      state = workspaces[orgUUID]
    }
    return load(`workspaces/${orgUUID}`, state, workspacesURL(orgUUID), object => workspaceRow(object, orgUUID), 'workspaces')
  }

  // organizationNames maps each known organization UUID to its display name.
  const organizationNames = computed(() => new Map(
    organizations.rows.filter(org => org.displayName).map(org => [org.uuid, org.displayName] as [string, string]),
  ))

  return {
    organizations,
    users,
    addons,
    services,
    seeds,
    workspaces,
    organizationNames,
    loadOrganizations,
    loadUsers,
    loadAddons,
    loadServices,
    loadSeeds,
    ensureOrganizations,
    loadWorkspaces,
  }
})
