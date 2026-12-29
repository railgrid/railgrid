// The docks of the workspace the console is open in: the add-ons whose
// element the console mounts over every page (components/AddonDocks.vue,
// addons/dockContext.ts), which of them are mounted now, what pages asked
// them to open (ctx.openDock) that they have not taken yet, and how wide the
// panels are that each has attached to the sides (dock.reserve), which the
// page is laid out beside (AppLayout.vue, lib/dockLayout.ts). Everything here
// belongs to one workspace, cluster and person, and is dropped when any of
// them changes.

import { defineStore } from 'pinia'
import { computed, ref, watch } from 'vue'
import type { DockMember, DockOpenRequest } from '@/addons/dockContext'
import { isOrganizationAddon } from '@/addons/addonScript'
import { sanitizeEdges, sumEdges, type DockEdges } from '@/lib/dockLayout'
import { authFetch } from '@/auth/session'
import { listRows, memberRow, membershipsURL, statusMessage, workspaceDirectoryURL } from '@/lib/tenancyApi'
import type { MemberRow } from '@/stores/tenant'
import { useAddonsStore } from './addons'
import { useAuthStore } from './auth'
import { useTenantStore } from './tenant'

// MEMBERS_TTL_MS is how long the workspace's member list is reused: a dock
// asks for it on every @ typed, as may a page (ctx.members), and a new member
// may wait this long.
export const MEMBERS_TTL_MS = 60_000

// dockMember is a workspace member as a dock sees it.
export function dockMember(row: MemberRow): DockMember {
  return {
    user: row.user,
    ...(row.rbacIdentity ? { rbacIdentity: row.rbacIdentity } : {}),
    ...(row.email ? { email: row.email } : {}),
    ...(row.userDisplayName ? { displayName: row.userDisplayName } : {}),
  }
}

// directoryDockMember maps one workspace directory entry to DockMember.
export function directoryDockMember(entry: {
  userId?: string
  rbacIdentity?: string
  email?: string
  displayName?: string
}): DockMember | null {
  const user = entry.userId?.trim() ?? ''
  if (!user) return null
  return {
    user,
    ...(entry.rbacIdentity ? { rbacIdentity: entry.rbacIdentity } : {}),
    ...(entry.email ? { email: entry.email } : {}),
    ...(entry.displayName ? { displayName: entry.displayName } : {}),
  }
}

export const useAddonDocksStore = defineStore('addonDocks', () => {
  const tenant = useTenantStore()
  const addons = useAddonsStore()
  const auth = useAuthStore()

  // pending holds, per add-on, the newest open request not yet consumed.
  const pending = ref<Record<string, DockOpenRequest>>({})
  // mounted are the add-ons whose dock element is in the page now.
  const mounted = ref<string[]>([])
  // reservations hold, per add-on, the sides its attached panels take. Only
  // non-zero ones are kept.
  const reservations = ref<Record<string, DockEdges>>({})
  let requestSeq = 0
  let members: { scope: string; at: number; promise: Promise<DockMember[]> } | null = null

  const scope = computed(() => tenant.orgUUID && tenant.activeWorkspace ? `${tenant.orgUUID}:${tenant.activeWorkspace.uuid}` : '')
  const cluster = computed(() => tenant.activeWorkspace?.clusterName ?? '')
  const userKey = computed(() => auth.user?.userId || auth.user?.email || '')

  watch([scope, cluster, userKey], () => {
    pending.value = {}
    mounted.value = []
    reservations.value = {}
    members = null
  }, { flush: 'sync' })

  // docks are the add-ons with a dock once the catalog has answered for this
  // workspace. An organization's own add-on is left out: its pages load only
  // behind the hub's per-person gate and approval (AddonPage.vue), which a
  // dock over every page does not go through.
  const docks = computed(() => {
    if (!scope.value || !cluster.value || !addons.loaded || addons.scope !== scope.value) return []
    return addons.withDocks.filter(addon => !isOrganizationAddon(addon.name))
  })

  function declared(addon: string): boolean {
    return docks.value.some(row => row.name === addon)
  }

  // available says the add-on's dock is mounted in this workspace now.
  function available(addon: string): boolean {
    return mounted.value.includes(addon)
  }

  // mountedDocks are the docks mounted now, in the order they came up, named
  // as the catalog names them: what ctx.docks() answers.
  function mountedDocks(): Array<{ addon: string; displayName: string }> {
    return mounted.value.flatMap(addon => {
      const row = docks.value.find(candidate => candidate.name === addon)
      return row ? [{ addon, displayName: row.displayName || addon }] : []
    })
  }

  // setMounted records a dock coming up or going away. A dock that goes away
  // takes its reservation with it, even one made before it finished mounting.
  function setMounted(addon: string, isMounted: boolean): void {
    const has = mounted.value.includes(addon)
    if (isMounted && !has && declared(addon)) mounted.value = [...mounted.value, addon]
    if (!isMounted && has) mounted.value = mounted.value.filter(name => name !== addon)
    if (!isMounted) dropReservation(addon)
  }

  // reserve records the sides an add-on's dock has attached panels to, in
  // whole non-negative pixels. A dock may call it while its element is still
  // being attached, so a declared dock is enough. Several docks reserving the
  // same side are summed: the page makes room for all of them, though each
  // dock places its panel at the same inset and they overlap.
  function reserve(addon: string, edges: unknown): void {
    if (!declared(addon)) return
    const next = sanitizeEdges(edges)
    const current = reservations.value[addon]
    if (!next.left && !next.right) {
      dropReservation(addon)
      return
    }
    if (current && current.left === next.left && current.right === next.right) return
    reservations.value = { ...reservations.value, [addon]: next }
  }

  function dropReservation(addon: string): void {
    if (!(addon in reservations.value)) return
    const next = { ...reservations.value }
    delete next[addon]
    reservations.value = next
  }

  // reserved is what every dock reserved, per side, before the layout clamps
  // it to leave the page room (lib/dockLayout.ts clampReservation).
  const reserved = computed<DockEdges>(() => sumEdges(Object.values(reservations.value)))

  // open leaves a request for the add-on's dock, replacing one it has not
  // taken yet. A dock still loading takes it once it is mounted.
  function open(addon: string, payload?: unknown): void {
    if (!declared(addon)) return
    pending.value = { ...pending.value, [addon]: { id: ++requestSeq, payload: payload ?? {} } }
  }

  function consume(addon: string, id: number): void {
    if (pending.value[addon]?.id !== id) return
    const next = { ...pending.value }
    delete next[addon]
    pending.value = next
  }

  // listMembers reads the workspace's effective member directory as the
  // signed-in person (falling back to membershipsURL on older hubs returning
  // 404 or 405), and reuses the answer for a short while. It rejects with what
  // went wrong; a rejection is not kept. It reads the tenancy API directly
  // rather than the tenant store, whose failures become the console's error
  // banner.
  function listMembers(): Promise<DockMember[]> {
    const key = scope.value
    const targetCluster = cluster.value
    const cacheKey = `${key}:${targetCluster}`
    const org = tenant.orgUUID ?? ''
    const workspace = tenant.activeWorkspace?.uuid ?? ''
    if (!key || !org || !workspace) return Promise.reject(new Error('No workspace is open.'))
    if (members && members.scope === cacheKey && Date.now() - members.at < MEMBERS_TTL_MS) return members.promise
    const entry = {
      scope: cacheKey,
      at: Date.now(),
      promise: (async () => {
        if (targetCluster) {
          const dirResp = await authFetch(workspaceDirectoryURL(targetCluster))
          if (dirResp.ok) {
            const payload = await dirResp.json() as { members?: Array<{ userId?: string; rbacIdentity?: string; email?: string; displayName?: string }> }
            return (payload.members ?? []).map(directoryDockMember).filter((m): m is DockMember => m !== null)
          }
          if (dirResp.status !== 404 && dirResp.status !== 405) {
            throw new Error((await statusMessage(dirResp)) || `Could not list the workspace's members (HTTP ${dirResp.status}).`)
          }
        }
        const response = await authFetch(membershipsURL(org, workspace))
        if (!response.ok) {
          throw new Error((await statusMessage(response)) || `Could not list the workspace's members (HTTP ${response.status}).`)
        }
        const rows = await listRows(response, object => memberRow(object, org, workspace))
        return rows.filter(row => !!row.user).map(dockMember)
      })(),
    }
    members = entry
    entry.promise.catch(() => {
      if (members === entry) members = null
    })
    return entry.promise
  }

  return { docks, pending, mounted, reservations, reserved, scope, cluster, available, mountedDocks, setMounted, reserve, open, consume, listMembers }
})
