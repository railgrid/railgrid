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
  that defines a custom element (addons/addonScript.ts says which), which
  this page loads, attaches, and keeps told about the workspace through its
  `railgridContext` property (addons/addonContext.ts).

  The script runs as trusted code in this document, with everything the
  portal itself can reach. That is why only an add-on the workspace has bound
  and the catalog says has pages is ever loaded, and why an organization's
  own add-on is loaded only when the hub says so for this person (its
  authors, and the workspace's members once an admin approved the build:
  addons/organizationAddonUI.ts), from the address it grants, pinned to the
  build's digest.
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Loader2 } from 'lucide-vue-next'
import type { AddonContext, AddonTarget, AssistantOverlayMode } from '@/addons/addonContext'
import { useAddonContextUser } from '@/addons/useAddonContextUser'
import { createAddonFetch } from '@/addons/addonFetch'
import { expectsAddonFullBleed } from '@/addons/addonFullBleed'
import { resolveAddonTarget } from '@/addons/addonNavigation'
import { pointKubeconfigAt, withToken, workspaceSubPath } from '@/addons/addonKubeconfig'
import { buildID, coreAddonScript, isOrganizationAddon, loadAddonScript, organizationAddonScript, type AddonScript } from '@/addons/addonScript'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { AssistantHandlers, showAssistantPage } from '@/addons/assistantEvents'
import { clearActiveAddonViewState, setActiveAddonViewState } from '@/addons/viewStateRegistry'
import { chatHandoffKey, takeChatHandoff, takeChatHandoffPayload } from '@/addons/chatHandoff'
import { buildDevServerFixDraft, fetchDevServerProcess, findDevAddonProject, isDevServerStopped, type DevAddonProcess } from '@/addons/devAddonDiagnostics'
import { addonUIStatus, approveAddonUIRequest, buildChange, isUnavailableEscalated, nextPollIntervalMs, type AddonUIStatus } from '@/addons/organizationAddonUI'
import { authFetch, notifySessionExpired } from '@/auth/session'
import { loadAuth } from '@/auth/token'
import AddonLogo from '@/components/AddonLogo.vue'
import AppLayout from '@/components/AppLayout.vue'
import AIThreadsSkeleton from '@/agentkit/AIThreadsSkeleton.vue'
import { useAgentThreadReturn } from '@/composables/useAgentThreadReturn'
import { useExpectedObjectCheck } from '@/composables/useExpectedObjectCheck'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { requestOpenShellNavigation } from '@/composables/useSidebarExpansion'
import { addonBindingsURL } from '@/lib/extensionsApi'
import { kubeconfigURL, statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourceBackLink from '@/portalkit/ResourceBackLink.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { toast } from '@/portalkit/toast'
import { useAddonDocksStore } from '@/stores/addonDocks'
import { useAddonsStore } from '@/stores/addons'
import { AGENTS_ADDON, MAX_ASSISTANT_DRAFT, useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { missingAddonNotice, PROJECTS_PATH } from '@/addons/missingAddon'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { addonTrack } from '@/telemetry/install'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const tenant = useTenantStore()
const theme = useThemeStore()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const docks = useAddonDocksStore()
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
const missingNotice = computed(() => missingAddonNotice(name.value, addons.addons))
// organization is set for an organization's own add-on: its pages load only
// as the hub allows them, for this person.
const organization = computed(() => (isOrganizationAddon(name.value) ? tenant.orgUUID ?? '' : ''))
// The catalog decides: until it has answered for this workspace nothing loads.
const catalogReady = computed(() =>
  addons.loaded && !!tenant.orgUUID && !!workspace.value && addons.scope === `${tenant.orgUUID}:${workspace.value.uuid}`)
watch(subPath, () => { navSeq++ })
const userKey = computed(() => auth.user?.userId || auth.user?.email || '')
const contextUser = useAddonContextUser(auth)

const mount = ref<HTMLElement | null>(null)
const loading = ref(false)
const failure = ref('')
// gate is the hub's last answer for an organization's add-on (status.ui of
// the workspace's binding); null for a core add-on.
const gate = ref<AddonUIStatus | null>(null)
// shownDigest is the build attached now, for an organization's add-on.
const shownDigest = ref('')
const approving = ref(false)
// buildNotice is announced when a new build replaces the one shown.
const buildNotice = ref('')
// attached says the add-on's element is in the page.
const attached = ref(false)
const fullBleed = ref(false)
const overlayMode = ref<AssistantOverlayMode>('default')
// Transient state while an organization add-on's server is temporarily unavailable (e.g. rebuilding).
const unavailableSince = ref<number | null>(null)
const nowTick = ref(Date.now())
const checking = ref(false)
const devProject = ref('')
const devServer = ref<DevAddonProcess | null>(null)
let devProjectLookedUp = false
let devDiagnosticsInFlight = false
let pollInFlight = false

const isUnavailable = computed(() => gate.value?.access === 'Unavailable')
const isDevUnavailable = computed(() => Boolean(isUnavailable.value && gate.value?.development && gate.value?.author))
const serverStopped = computed(() => isDevUnavailable.value && isDevServerStopped(devServer.value))
const devServerLog = computed(() => (serverStopped.value ? (devServer.value?.logTail || '').trim() : ''))
const unavailableEscalated = computed(() => isUnavailable.value && isUnavailableEscalated(unavailableSince.value, nowTick.value))
const hasProjectsPage = computed(() => addons.withPages.some(row => row.name === AGENTS_ADDON))
const projectHref = computed(() => scopePath(devProject.value ? `${PROJECTS_PATH}/${encodeURIComponent(devProject.value)}` : PROJECTS_PATH))
const gateBlocked = computed(() =>
  !!gate.value && gate.value.access !== 'Allowed' && !(attached.value && gate.value.access === 'Unavailable'),
)
const expectedCheckEnabled = computed(() => catalogReady.value && !!addon.value && !gateBlocked.value && !isUnavailable.value && !failure.value)
const expectedObjectNotice = useExpectedObjectCheck(expectedCheckEnabled)
const agentThreadReturn = useAgentThreadReturn()
const claimedThreadReturn = shallowRef<{ element: HTMLElement; path: string; tokens: Set<symbol> } | null>(null)
const addonOwnsThreadReturn = computed(() =>
  !!claimedThreadReturn.value &&
  claimedThreadReturn.value.element === element &&
  claimedThreadReturn.value.path === `${name.value}/${subPath.value}` &&
  claimedThreadReturn.value.tokens.size > 0,
)
const agentThreadReturnHref = computed(() => (agentThreadReturn.value ? router.resolve(agentThreadReturn.value).href : ''))
function goBackToThread(): void {
  if (agentThreadReturn.value) void router.push(agentThreadReturn.value)
}

const attachedAddon = ref('')
const unmounting = ref(false)
const attachedForCurrentAddon = computed(() =>
  attached.value && (!attachedAddon.value || attachedAddon.value === name.value),
)
const pendingFullBleed = computed(() =>
  !unmounting.value &&
  !attachedForCurrentAddon.value &&
  !failure.value &&
  !gateBlocked.value &&
  !addons.error &&
  (!catalogReady.value || (!!addon.value && !!cluster.value)) &&
  expectsAddonFullBleed(name.value, subPath.value, addon.value),
)
const pendingNeutralWorkbenchSkeleton = computed(() =>
  pendingFullBleed.value && name.value !== AGENTS_ADDON,
)
const pendingThreadsSkeleton = computed(() =>
  name.value === AGENTS_ADDON &&
  subPath.value.replace(/^\/+|\/+$/g, '').split('/').filter(Boolean)[0] === 'threads',
)
const effectiveOverlayMode = computed<AssistantOverlayMode>(() =>
  !unmounting.value &&
  ((attachedForCurrentAddon.value && overlayMode.value === 'hidden') || (pendingFullBleed.value && pendingThreadsSkeleton.value))
    ? 'hidden'
    : 'default',
)
const assistantAvailable = computed(() =>
  overlay.available && name.value !== AGENTS_ADDON && effectiveOverlayMode.value !== 'hidden',
)
watch(
  effectiveOverlayMode,
  mode => {
    overlay.setAddonOverlayMode(mode)
  },
  { immediate: true, flush: 'sync' },
)
const pendingProjectPreviewSkeleton = computed(() =>
  name.value === AGENTS_ADDON &&
  subPath.value.replace(/^\/+|\/+$/g, '').split('/').filter(Boolean)[0] === 'projects',
)
const isFullBleed = computed(() => (attachedForCurrentAddon.value && fullBleed.value) || pendingFullBleed.value)
const onAgentsStandaloneDetailRoute = computed(() => {
  if (name.value !== AGENTS_ADDON) return false
  const [head, second] = subPath.value.replace(/^\/+|\/+$/g, '').split('/').filter(Boolean)
  return (head === 'projects' && !second) || (head === 'agents' && Boolean(second))
})
const showAddonHeader = computed(() =>
  catalogReady.value && !!addon.value && !isFullBleed.value && (!gateBlocked.value || isDevUnavailable.value) && !onAgentsStandaloneDetailRoute.value,
)
let element: AddonElement | null = null
// epoch ends a context: its fetch refuses once the page has moved on.
let epoch = 0
// navSeq invalidates async unbound-addon catalog refreshes across intra-addon navigations.
let navSeq = 0
// ended aborts with the epoch, cutting the context's requests still open (a
// watch) as well as refusing new ones.
let ended = new AbortController()
// handlers are the attached element's onAssistantEvent handlers.
const handlers = new AssistantHandlers()
let hideFromAssistant: (() => void) | null = null
let mountedScope: { cluster: string; addon: string } | null = null

const approvalWaiting = computed(() => gate.value?.access === 'ApprovalRequired')
const build = computed(() => buildID(gate.value?.digest ?? '') ?? '')
// authorNotice: the author sees pages the workspace's members cannot open yet.
const authorNotice = computed(() => attached.value && !!gate.value && gate.value.author && !gate.value.development && gate.value.canApprove)

function detach() {
  epoch++
  navSeq++
  ended.abort(new DOMException('The workspace has changed', 'AbortError'))
  ended = new AbortController()
  handlers.clear()
  if (mountedScope) {
    clearActiveAddonViewState(mountedScope)
    mountedScope = null
  } else {
    clearActiveAddonViewState()
  }
  hideFromAssistant?.()
  hideFromAssistant = null
  loading.value = false
  shownDigest.value = ''
  attached.value = false
  attachedAddon.value = ''
  fullBleed.value = false
  overlayMode.value = 'default'
  claimedThreadReturn.value = null
  checking.value = false
  devDiagnosticsInFlight = false
  pollInFlight = false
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

function buildAgentThreadReturn(current: number, addonName: string, currentSubPath: string): AddonContext['agentThreadReturn'] {
  const returnPath = agentThreadReturn.value
  if (!returnPath) return undefined
  const routeKey = `${addonName}/${currentSubPath}`
  const targetEl = element
  return {
    href: router.resolve(returnPath).href,
    navigate: () => {
      if (current !== epoch) return
      void router.push(returnPath)
    },
    claim: () => {
      if (current !== epoch || !targetEl) return
      const token = Symbol('thread-return-claim')
      const existing = claimedThreadReturn.value
      const tokens = existing && existing.element === targetEl && existing.path === routeKey
        ? new Set(existing.tokens)
        : new Set<symbol>()
      tokens.add(token)
      claimedThreadReturn.value = { element: targetEl, path: routeKey, tokens }
      return () => {
        const cur = claimedThreadReturn.value
        if (!cur || cur.element !== targetEl || cur.path !== routeKey || !cur.tokens.has(token)) return
        const remaining = new Set(cur.tokens)
        remaining.delete(token)
        claimedThreadReturn.value = remaining.size > 0
          ? { element: targetEl, path: routeKey, tokens: remaining }
          : null
      }
    },
  }
}

function context(current: number): AddonContext {
  const addonName = name.value
  const base = scopePath(`/addons/${addonName}`)
  const signal = ended.signal
  const org = tenant.orgUUID ?? ''
  const workspaceUUID = workspace.value?.uuid ?? ''
  const clusterName = cluster.value
  mountedScope = { cluster: clusterName, addon: addonName }
  return {
    addon: addonName,
    user: contextUser.value,
    cluster: clusterName,
    orgUUID: org,
    workspaceUUID,
    theme: theme.resolved,
    basePath: router.resolve(base).href,
    subPath: subPath.value,
    fetch: createAddonFetch({
      addon: addonName,
      organization: organization.value,
      cluster: clusterName,
      getToken: () => auth.getValidToken(),
      onUnauthorized: () => notifySessionExpired(),
      isCurrent: () => current === epoch,
      ended: signal,
    }),
    navigate: (to, options) => {
      if (current !== epoch) return
      navSeq++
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
    track: organization.value
      ? () => {}
      : (eventName, eventProps) => {
          if (current !== epoch) return
          addonTrack(addonName)(eventName, eventProps)
        },
    hrefFor: target => {
      if (current !== epoch) return null
      const location = resolveTarget(target)
      return location ? router.resolve(location).href : null
    },
    navigateTo: (target, options) => {
      if (current !== epoch) return false
      const resolved = resolveAddonTarget(target, addonName => addons.withPages.some(row => row.name === addonName))
      if (!resolved) return false
      const seq = ++navSeq
      if (resolved.missing && org && workspaceUUID) {
        void addons.load(org, workspaceUUID).then(() => {
          if (current !== epoch || seq !== navSeq) return
          const fresh = resolveTarget(target)
          if (fresh) void (options?.replace ? router.replace(fresh) : router.push(fresh))
        })
        return true
      }
      const location = { path: scopePath(resolved.path), query: resolved.query, hash: resolved.hash }
      void (options?.replace ? router.replace(location) : router.push(location))
      return true
    },
    resourceRoutes: () => (current === epoch ? resourceRouteCatalog(addons.withPages) : []),
    takeChatHandoff: agent => (current === epoch && name.value === AGENTS_ADDON
      ? takeChatHandoff(chatHandoffKey(clusterName, userKey.value, agent))
      : undefined),
    takeChatHandoffPayload: agent => (current === epoch && name.value === AGENTS_ADDON
      ? takeChatHandoffPayload(chatHandoffKey(clusterName, userKey.value, agent))
      : undefined),
    assistantAvailable: assistantAvailable.value,
    askAssistant: message => {
      if (current !== epoch || !assistantAvailable.value) return
      if (typeof message === 'string') {
        const draft = message.slice(0, MAX_ASSISTANT_DRAFT)
        if (!draft.trim()) return
        overlay.openWithDraft(draft)
        return
      }
      if (!message || typeof message !== 'object') return
      const text = typeof message.text === 'string' ? message.text.slice(0, MAX_ASSISTANT_DRAFT) : ''
      const quotes = Array.isArray(message.quotes) ? message.quotes : undefined
      if (!text.trim() && (!quotes || quotes.length === 0)) return
      overlay.openWithDraft({ text, ...(quotes ? { quotes } : {}) })
    },
    onAssistantEvent: handler => (current === epoch ? handlers.add(handler) : () => {}),
    publishViewState: state => {
      if (current !== epoch) return
      setActiveAddonViewState({ cluster: clusterName, addon: addonName, view: subPath.value || null }, state)
    },
    viewStateSkillTags: true,
    setFullBleed: value => {
      if (current !== epoch) return
      fullBleed.value = Boolean(value)
    },
    openNavigation: () => {
      if (current !== epoch) return
      requestOpenShellNavigation()
    },
    setAssistantOverlay: mode => {
      if (current !== epoch) return
      overlayMode.value = mode === 'hidden' ? 'hidden' : 'default'
    },
    agentThreadReturn: buildAgentThreadReturn(current, addonName, subPath.value),
    dockAvailable: addon => current === epoch && docks.available(addon),
    openDock: (addon, payload) => { if (current === epoch) docks.open(addon, payload) },
    docks: () => (current === epoch ? docks.mountedDocks() : []),
    members: () => (current === epoch ? docks.listMembers() : Promise.reject(new DOMException('The page has closed', 'AbortError'))),
  }
}

// readUIStatus asks the hub whether this person's console may load the
// organization's add-on's pages here.
async function readUIStatus(): Promise<AddonUIStatus> {
  const org = tenant.orgUUID ?? ''
  const response = await authFetch(addonBindingsURL(org, workspace.value?.uuid ?? '', name.value))
  if (!response.ok) {
    throw new Error((await statusMessage(response)) || `Could not read this add-on's binding (HTTP ${response.status}).`)
  }
  return addonUIStatus(await response.json()) ?? {
    access: 'Unavailable', digest: '', script: '', author: false, development: false, canApprove: false,
    message: 'The hub did not say whether this add-on\'s pages may open here.',
  }
}

function clearUnavailableState() {
  unavailableSince.value = null
  devServer.value = null
}

function resetDevDiagnostics() {
  clearUnavailableState()
  devProject.value = ''
  devProjectLookedUp = false
  devDiagnosticsInFlight = false
}

function markUnavailable() {
  const now = Date.now()
  if (unavailableSince.value === null) unavailableSince.value = now
  nowTick.value = now
}

async function refreshDevDiagnostics(current: number) {
  if (!isDevUnavailable.value || !cluster.value || !name.value || devDiagnosticsInFlight) return
  devDiagnosticsInFlight = true
  try {
    if (!devProjectLookedUp) {
      const found = await findDevAddonProject(cluster.value, name.value, authFetch, ended.signal)
      if (current !== epoch) return
      devProject.value = found
      devProjectLookedUp = true
    }
    if (!devProject.value) return
    const proc = await fetchDevServerProcess(cluster.value, devProject.value, authFetch, ended.signal)
    if (current !== epoch) return
    const wasStopped = serverStopped.value
    devServer.value = proc
    if (wasStopped && !serverStopped.value) {
      const now = Date.now()
      unavailableSince.value = now
      nowTick.value = now
      schedulePoll()
    } else if (!wasStopped && serverStopped.value) {
      schedulePoll()
    }
  } finally {
    if (current === epoch) devDiagnosticsInFlight = false
  }
}

let pollTimer: ReturnType<typeof setTimeout> | undefined
function clearPoll() {
  if (pollTimer !== undefined) {
    clearTimeout(pollTimer)
    pollTimer = undefined
  }
}

function schedulePoll() {
  clearPoll()
  if (unmounting.value || !organization.value || document.visibilityState !== 'visible') return
  const delay = nextPollIntervalMs(gate.value?.access, unavailableEscalated.value, serverStopped.value)
  pollTimer = setTimeout(() => {
    pollTimer = undefined
    void poll()
  }, delay)
}

function askAssistantToFix() {
  if (!assistantAvailable.value) return
  const displayName = addon.value?.displayName ?? name.value
  overlay.openWithDraft(buildDevServerFixDraft(displayName, devProject.value, devServerLog.value, MAX_ASSISTANT_DRAFT))
}

async function attach() {
  clearPoll()
  detach()
  failure.value = ''
  if (!addon.value || !cluster.value || !mount.value) {
    gate.value = null
    return
  }
  const current = epoch
  let script: AddonScript | null
  if (!organization.value) {
    gate.value = null
    script = coreAddonScript(name.value)
    if (typeof customElements !== 'undefined' && customElements.get(script.tag)) {
      element = document.createElement(script.tag) as AddonElement
      // The context is there before the element is attached, so its first
      // render already knows where it is.
      element.railgridContext = context(current)
      mount.value.appendChild(element)
      attached.value = true
      attachedAddon.value = name.value
      loading.value = false
      shownDigest.value = ''
      hideFromAssistant = showAssistantPage(name.value, event => current === epoch && handlers.deliver(event))
      return
    }
  }
  loading.value = true
  try {
    if (organization.value) {
      const status = await readUIStatus()
      if (current !== epoch) return
      gate.value = status
      if (status.access !== 'Allowed') {
        if (status.access === 'Unavailable') {
          markUnavailable()
          void refreshDevDiagnostics(current)
        } else {
          clearUnavailableState()
        }
        loading.value = false
        schedulePoll()
        return
      }
      clearUnavailableState()
      script = organizationAddonScript(organization.value, name.value, status)
      if (!script) throw new Error('The hub answered with an address the console does not load add-on pages from.')
    } else {
      gate.value = null
      script = coreAddonScript(name.value)
    }
    await loadAddonScript(script)
  } catch (e) {
    if (current !== epoch) return
    failure.value = e instanceof Error ? e.message : 'The add-on\'s interface could not be loaded.'
    loading.value = false
    if (organization.value) schedulePoll()
    return
  }
  if (current !== epoch || !mount.value) {
    if (current === epoch) loading.value = false
    return
  }
  element = document.createElement(script.tag) as AddonElement
  // The context is there before the element is attached, so its first
  // render already knows where it is.
  element.railgridContext = context(current)
  mount.value.appendChild(element)
  attached.value = true
  attachedAddon.value = name.value
  loading.value = false
  shownDigest.value = gate.value?.digest ?? ''
  hideFromAssistant = showAssistantPage(name.value, event => current === epoch && handlers.deliver(event))
  if (organization.value) schedulePoll()
}

// poll asks the hub again about an organization's add-on: a new build is
// loaded and swapped in, a build that may no longer be shown is taken down,
// and a temporary Unavailable keeps the current build mounted while retrying.
async function poll() {
  if (!organization.value || pollInFlight) return
  if (loading.value || approving.value) {
    schedulePoll()
    return
  }
  if (document.visibilityState !== 'visible') return
  const current = epoch
  pollInFlight = true
  let status: AddonUIStatus
  try {
    status = await readUIStatus()
  } catch {
    if (current === epoch) {
      pollInFlight = false
      schedulePoll()
    }
    return
  }
  if (current !== epoch || loading.value) {
    if (current === epoch) pollInFlight = false
    return
  }
  failure.value = ''
  try {
    const change = buildChange(shownDigest.value, status)
    if (change === 'unavailable') {
      gate.value = status
      markUnavailable()
      void refreshDevDiagnostics(current)
      schedulePoll()
      return
    }
    if (change === 'keep') {
      gate.value = status
      if (unavailableSince.value !== null) clearUnavailableState()
      schedulePoll()
      return
    }
    if (change === 'stop') {
      if (!attached.value && status.access === 'Unavailable') {
        gate.value = status
        markUnavailable()
        void refreshDevDiagnostics(current)
        schedulePoll()
        return
      }
      if (!attached.value && gate.value?.access === status.access && gate.value?.digest === status.digest) {
        gate.value = status
        schedulePoll()
        return
      }
      clearUnavailableState()
      await attach()
      return
    }
    clearUnavailableState()
    const replacing = attached.value
    await attach()
    if (replacing && attached.value) {
      const label = addon.value?.displayName ?? name.value
      buildNotice.value = `Loaded a new version of ${label}.`
      toast('ok', `Loaded a new version of ${label}.`)
    }
  } finally {
    if (current === epoch) pollInFlight = false
  }
}

async function checkNow() {
  if (checking.value || loading.value || pollInFlight) return
  const current = epoch
  checking.value = true
  clearPoll()
  if (!devProject.value) devProjectLookedUp = false
  try {
    if (attached.value || gate.value) {
      await poll()
    } else {
      await attach()
    }
  } finally {
    if (current === epoch) {
      checking.value = false
      if (!unmounting.value && organization.value && !loading.value) schedulePoll()
    }
  }
}

async function approve() {
  const status = gate.value
  const row = addon.value
  if (!status?.canApprove || !status.digest || !row || !tenant.orgUUID || !workspace.value) return
  const confirmed = await confirmDialog({
    title: `Approve ${row.displayName}'s pages?`,
    message: `Its pages run in this console with the access of whoever opens them. Approving lets the members of ${workspace.value.displayName || 'this workspace'} open this version (${build.value}). A new version needs approval again.`,
    confirmLabel: 'Approve',
  })
  if (!confirmed) return
  approving.value = true
  try {
    const response = await authFetch(addonBindingsURL(tenant.orgUUID, workspace.value.uuid, name.value), approveAddonUIRequest(status.digest))
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not approve ${row.displayName}'s pages (HTTP ${response.status}).`)
      return
    }
    toast('ok', `${row.displayName}'s pages are approved for this workspace.`)
  } finally {
    approving.value = false
  }
  await attach()
}

// A different add-on or workspace is a different element and a new context.
watch([name, cluster, () => addon.value?.name, mount], (next, prev) => {
  if (!prev || next[0] !== prev[0] || next[1] !== prev[1] || next[2] !== prev[2]) {
    resetDevDiagnostics()
  }
  void attach()
}, { immediate: true, flush: 'post' })
// The same page moving on (its own routing, the theme, whether the
// assistant is there) is the same element told again. The fetch stays: it
// is for the same workspace.
watch(subPath, (next, prev) => {
  if (next !== prev) {
    claimedThreadReturn.value = null
    if (mountedScope) clearActiveAddonViewState(mountedScope)
  }
})
watch([
  subPath,
  () => theme.resolved,
  assistantAvailable,
  () => addons.withPages,
  agentThreadReturn,
  () => contextUser.value?.id,
  () => contextUser.value?.email,
  () => contextUser.value?.displayName,
  () => docks.mounted,
], () => {
  if (element?.railgridContext && attachedForCurrentAddon.value && element.railgridContext.addon === name.value) {
    element.railgridContext = {
      ...element.railgridContext,
      user: contextUser.value,
      subPath: subPath.value,
      theme: theme.resolved,
      assistantAvailable: assistantAvailable.value,
      agentThreadReturn: buildAgentThreadReturn(epoch, name.value, subPath.value),
    }
  }
})

function onVisibility() {
  if (document.visibilityState === 'visible') {
    clearPoll()
    void poll()
  }
}
onMounted(() => {
  document.addEventListener('visibilitychange', onVisibility)
  schedulePoll()
})
onBeforeUnmount(() => {
  unmounting.value = true
  clearPoll()
  document.removeEventListener('visibilitychange', onVisibility)
  detach()
})
</script>

<template>
  <AppLayout :full-bleed="isFullBleed">
    <div class="addon-page" :class="isFullBleed ? 'flex h-full min-h-0 min-w-0 flex-col' : ''">
      <p class="sr-only" role="status">{{ buildNotice }}</p>
      <AIThreadsSkeleton v-if="!catalogReady && !addons.error && pendingFullBleed && pendingThreadsSkeleton" label="Loading threads…" />
      <div v-else-if="!catalogReady && !addons.error && pendingNeutralWorkbenchSkeleton" class="flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-surface" role="status" aria-busy="true">
        <span class="sr-only">Loading…</span>
        <div class="flex h-12 shrink-0 items-center justify-between gap-3 border-b border-border-subtle bg-surface-raised px-3">
          <div class="flex items-center gap-2.5">
            <div class="shimmer h-6 w-6 rounded bg-surface-overlay" aria-hidden="true" />
            <div class="shimmer h-3.5 w-32 rounded bg-surface-overlay" aria-hidden="true" />
          </div>
          <div class="flex items-center gap-2">
            <div class="shimmer h-7 w-7 rounded bg-surface-overlay" aria-hidden="true" />
            <div class="shimmer h-7 w-20 rounded bg-surface-overlay" aria-hidden="true" />
          </div>
        </div>
        <div class="flex-1 p-4">
          <div class="shimmer h-full w-full rounded-lg bg-surface-overlay/50" aria-hidden="true" />
        </div>
      </div>
      <div v-else-if="!catalogReady && !addons.error && pendingFullBleed" class="flex h-full min-h-0 flex-1 overflow-hidden bg-surface-raised/70" role="status" aria-busy="true">
        <span class="sr-only">Loading…</span>
        <div class="flex min-h-0 flex-1 flex-col border-r border-border-subtle">
          <div class="flex h-14 shrink-0 items-center gap-3 border-b border-border-subtle bg-surface-raised px-3">
            <div class="shimmer h-6 w-6 rounded bg-surface-overlay" aria-hidden="true" />
            <div class="shimmer h-3.5 w-36 rounded bg-surface-overlay" aria-hidden="true" />
          </div>
          <div class="flex-1 p-6">
            <div class="mx-auto grid max-w-[720px] gap-3">
              <div class="shimmer h-4 w-2/3 rounded bg-surface-overlay" aria-hidden="true" />
              <div class="shimmer h-4 w-1/2 rounded bg-surface-overlay" aria-hidden="true" />
            </div>
          </div>
        </div>
        <div v-if="!pendingProjectPreviewSkeleton" class="hidden min-h-0 w-[44%] flex-col md:flex">
          <div class="flex h-14 shrink-0 items-center gap-2 border-b border-border-subtle px-3">
            <div class="shimmer h-6 w-20 rounded bg-surface-overlay" aria-hidden="true" />
            <div class="shimmer h-6 w-16 rounded bg-surface-overlay" aria-hidden="true" />
          </div>
          <div class="flex-1 p-4">
            <div class="shimmer h-full w-full rounded-lg bg-surface-overlay/50" aria-hidden="true" />
          </div>
        </div>
      </div>
      <div v-else-if="!catalogReady && !addons.error" class="flex items-center gap-2 py-10 text-[12px] text-text-muted" role="status">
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
        <h1 class="text-[13px] font-semibold text-text-primary">{{ missingNotice.title }}</h1>
        <p class="mx-auto mt-1 max-w-md text-[12px] text-text-secondary">
          {{ missingNotice.state === 'unbound' ? 'A workspace admin can bind it from the workspace\'s add-ons.' : missingNotice.message }}
        </p>
        <router-link v-if="missingNotice.projectsLink" :to="scopePath(PROJECTS_PATH)" class="k-btn k-btn--ghost mt-4 text-[12px]">Open projects</router-link>
        <router-link v-else :to="scopePath('/addons')" class="k-btn k-btn--ghost mt-4 text-[12px]">Go to add-ons</router-link>
      </div>
      <template v-else>
        <nav
          v-if="attached && agentThreadReturn && !addonOwnsThreadReturn && !gateBlocked && !failure"
          aria-label="Return to agent thread"
          :class="isFullBleed ? 'shrink-0 px-4 pt-2' : 'mb-3'"
        >
          <ResourceBackLink :href="agentThreadReturnHref" @back="goBackToThread">
            Back to agent thread
          </ResourceBackLink>
        </nav>
        <div
          v-if="expectedObjectNotice && !gateBlocked && !failure"
          :class="isFullBleed ? 'shrink-0 px-4 pt-2' : 'mb-3'"
        >
          <InlineNotification
            :tone="expectedObjectNotice.tone"
            :title="expectedObjectNotice.title"
            :message="expectedObjectNotice.message"
          />
        </div>
        <header v-if="showAddonHeader" class="mb-4 flex items-center gap-2.5">
          <AddonLogo :logo="addon.logo" active />
          <h1 class="min-w-0 truncate text-base font-semibold text-text-primary">{{ addon.displayName }}</h1>
        </header>
        <InlineNotification
          v-if="failure"
          tone="error"
          :title="`Could not open ${addon.displayName}`"
          :message="failure"
          action-label="Retry"
          :action-busy="loading"
          @action="attach"
        />
        <AIThreadsSkeleton v-else-if="loading && !attached && pendingFullBleed && pendingThreadsSkeleton" :label="`Opening ${addon.displayName}…`" />
        <div v-else-if="loading && !attached && pendingNeutralWorkbenchSkeleton" class="flex h-full min-h-0 flex-1 flex-col overflow-hidden bg-surface" role="status" aria-busy="true">
          <span class="sr-only">Opening {{ addon.displayName }}…</span>
          <div class="flex h-12 shrink-0 items-center justify-between gap-3 border-b border-border-subtle bg-surface-raised px-3">
            <div class="flex items-center gap-2.5">
              <div class="shimmer h-6 w-6 rounded bg-surface-overlay" aria-hidden="true" />
              <div class="shimmer h-3.5 w-32 rounded bg-surface-overlay" aria-hidden="true" />
            </div>
            <div class="flex items-center gap-2">
              <div class="shimmer h-7 w-7 rounded bg-surface-overlay" aria-hidden="true" />
              <div class="shimmer h-7 w-20 rounded bg-surface-overlay" aria-hidden="true" />
            </div>
          </div>
          <div class="flex-1 p-4">
            <div class="shimmer h-full w-full rounded-lg bg-surface-overlay/50" aria-hidden="true" />
          </div>
        </div>
        <div v-else-if="loading && !attached && pendingFullBleed" class="flex h-full min-h-0 flex-1 overflow-hidden bg-surface-raised/70" role="status" aria-busy="true">
          <span class="sr-only">Opening {{ addon.displayName }}…</span>
          <div class="flex min-h-0 flex-1 flex-col border-r border-border-subtle">
            <div class="flex h-14 shrink-0 items-center gap-3 border-b border-border-subtle bg-surface-raised px-3">
              <div class="shimmer h-6 w-6 rounded bg-surface-overlay" aria-hidden="true" />
              <div class="shimmer h-3.5 w-36 rounded bg-surface-overlay" aria-hidden="true" />
            </div>
            <div class="flex-1 p-6">
              <div class="mx-auto grid max-w-[720px] gap-3">
                <div class="shimmer h-4 w-2/3 rounded bg-surface-overlay" aria-hidden="true" />
                <div class="shimmer h-4 w-1/2 rounded bg-surface-overlay" aria-hidden="true" />
              </div>
            </div>
          </div>
          <div v-if="!pendingProjectPreviewSkeleton" class="hidden min-h-0 w-[44%] flex-col md:flex">
            <div class="flex h-14 shrink-0 items-center gap-2 border-b border-border-subtle px-3">
              <div class="shimmer h-6 w-20 rounded bg-surface-overlay" aria-hidden="true" />
              <div class="shimmer h-6 w-16 rounded bg-surface-overlay" aria-hidden="true" />
            </div>
            <div class="flex-1 p-4">
              <div class="shimmer h-full w-full rounded-lg bg-surface-overlay/50" aria-hidden="true" />
            </div>
          </div>
        </div>
        <div v-else-if="loading && !attached" class="flex items-center gap-2 py-10 text-[12px] text-text-muted" role="status">
          <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
          Opening {{ addon.displayName }}…
        </div>
        <template v-else-if="gate && gate.access !== 'Allowed' && !attached">
          <template v-if="gate.access === 'Unavailable'">
            <section v-if="serverStopped" class="k-card max-w-[580px] space-y-3.5 p-5">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-text-primary">{{ addon.displayName }}</h2>
                <StatusBadge status="Server stopped" tone="danger" />
              </div>
              <p class="text-[13px] leading-relaxed text-text-secondary">
                {{ devServerLog
                  ? 'The add-on\'s server is not running. Its last log lines are below: fix the error (or ask the assistant to), and the sandbox will start it again on the next change.'
                  : 'The add-on\'s server is not running. Fix the error or open its project to inspect the development logs, and the sandbox will start it again on the next change.' }}
              </p>
              <div v-if="devServerLog" class="space-y-1">
                <p class="text-[12px] text-text-muted">Server log (last lines)</p>
                <pre
                  class="max-h-[220px] overflow-auto rounded-[6px] border border-border-subtle bg-surface-overlay px-2.5 py-2 font-mono text-[12px] leading-[1.45] whitespace-pre-wrap break-words text-text-primary"
                  aria-label="Last lines of the add-on server's log"
                >{{ devServerLog }}</pre>
              </div>
              <div class="flex flex-wrap items-center gap-2 pt-0.5">
                <button
                  v-if="assistantAvailable"
                  type="button"
                  class="k-btn k-btn--primary k-btn--sm"
                  @click="askAssistantToFix"
                >
                  Ask assistant
                </button>
                <router-link v-if="hasProjectsPage" :to="projectHref" class="k-btn k-btn--ghost k-btn--sm">Open project</router-link>
                <button
                  type="button"
                  class="k-btn k-btn--ghost k-btn--sm"
                  :disabled="checking || loading"
                  :aria-busy="checking || loading"
                  @click="checkNow"
                >
                  {{ checking || loading ? 'Checking…' : 'Check again' }}
                </button>
              </div>
            </section>
            <div
              v-else-if="isDevUnavailable && !unavailableEscalated"
              class="rounded-[6px] border border-dashed border-border-default px-6 py-12 text-center"
              role="status"
            >
              <div class="inline-flex items-center justify-center gap-2 text-text-primary">
                <Loader2 class="h-3.5 w-3.5 animate-spin text-accent motion-reduce:animate-none" aria-hidden="true" />
                <h2 class="text-[13px] font-semibold">Waiting for {{ addon.displayName }}</h2>
              </div>
              <p class="mx-auto mt-1.5 max-w-md text-[12px] leading-relaxed text-text-secondary">
                Its server is starting or rebuilding. This page will open here as soon as it is ready.
              </p>
              <div class="mt-4 flex flex-wrap justify-center gap-2">
                <button
                  type="button"
                  class="k-btn k-btn--ghost k-btn--sm"
                  :disabled="checking || loading"
                  :aria-busy="checking || loading"
                  @click="checkNow"
                >
                  {{ checking || loading ? 'Checking…' : 'Check now' }}
                </button>
                <router-link v-if="hasProjectsPage" :to="projectHref" class="k-btn k-btn--ghost k-btn--sm">Open project</router-link>
              </div>
            </div>
            <template v-else-if="isDevUnavailable && unavailableEscalated">
              <InlineNotification
                tone="warning"
                :title="`${addon.displayName} is still unavailable`"
                message="Its server has not answered yet. If a recent change did not build, open its project to check the development logs."
                class="mb-3"
              >
                <template #actions>
                  <router-link v-if="hasProjectsPage" :to="projectHref" class="k-btn k-btn--ghost k-btn--sm">Open project</router-link>
                  <button
                    type="button"
                    class="k-btn k-btn--ghost k-btn--sm"
                    :disabled="checking || loading"
                    :aria-busy="checking || loading"
                    @click="checkNow"
                  >
                    {{ checking || loading ? 'Checking…' : 'Check now' }}
                  </button>
                </template>
              </InlineNotification>
              <div class="rounded-[6px] border border-dashed border-border-default px-6 py-10 text-center">
                <p class="mx-auto max-w-md text-[12px] text-text-secondary">
                  Still checking in the background — this page will open once the server responds.
                </p>
              </div>
            </template>
            <InlineNotification
              v-else
              tone="error"
              :title="`Could not open ${addon.displayName}`"
              :message="gate.message"
              action-label="Retry"
              :action-busy="checking || loading"
              @action="checkNow"
            />
          </template>
          <div v-else class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center">
            <template v-if="approvalWaiting && gate.canApprove">
              <h1 class="text-[13px] font-semibold text-text-primary">Approve {{ addon.displayName }}'s pages</h1>
              <p class="mx-auto mt-1 max-w-md text-[12px] text-text-secondary">
                {{ gate.message }} Its pages run in this console with the access of whoever opens them, so each version is approved before it opens for this workspace's members.
              </p>
              <p class="mt-2 text-[11px] text-text-muted">Version <span class="font-mono">{{ build }}</span></p>
              <button type="button" class="k-btn k-btn--primary mt-4 text-[12px]" :disabled="approving" :aria-busy="approving" @click="approve">
                {{ approving ? 'Approving…' : 'Review and approve' }}
              </button>
            </template>
            <template v-else-if="approvalWaiting">
              <h1 class="text-[13px] font-semibold text-text-primary">{{ addon.displayName }} is waiting for approval</h1>
              <p class="mx-auto mt-1 max-w-md text-[12px] text-text-secondary">
                {{ gate.message }} Ask an admin of this workspace to approve it.
              </p>
            </template>
            <template v-else-if="gate.access === 'AuthorsOnly'">
              <h1 class="text-[13px] font-semibold text-text-primary">{{ addon.displayName }} is in development</h1>
              <p class="mx-auto mt-1 max-w-md text-[12px] text-text-secondary">
                Its pages open only for its authors while it is being built. Its API works in this workspace.
              </p>
            </template>
            <template v-else>
              <h1 class="text-[13px] font-semibold text-text-primary">Pages of organizations' own add-ons are off</h1>
              <p class="mx-auto mt-1 max-w-md text-[12px] text-text-secondary">
                This platform does not open pages that organizations build themselves. {{ addon.displayName }}'s API works in this workspace.
              </p>
            </template>
          </div>
        </template>
        <InlineNotification
          v-else-if="attached && isUnavailable"
          :class="isFullBleed ? 'mx-4 mt-3 mb-2 shrink-0 sm:mx-8' : 'mb-3'"
          :tone="serverStopped || unavailableEscalated ? 'warning' : 'info'"
          :busy="!serverStopped && !unavailableEscalated"
          :title="serverStopped
            ? `${addon.displayName} server stopped`
            : unavailableEscalated
              ? `${addon.displayName} is still unavailable`
              : isDevUnavailable
                ? `${addon.displayName} is rebuilding`
                : `Reconnecting to ${addon.displayName}`"
          :message="serverStopped
            ? 'The add-on server exited while rebuilding. Check the project logs or ask the assistant to fix it.'
            : unavailableEscalated
              ? 'Its server has not answered yet. This page will update once it responds.'
              : isDevUnavailable
                ? 'Its server is restarting. This page will update when it is back.'
                : 'The hub temporarily lost contact with this add-on\'s server.'"
          :action-label="isDevUnavailable ? '' : 'Check now'"
          :action-busy="checking || loading"
          @action="checkNow"
        >
          <template v-if="isDevUnavailable" #actions>
            <button
              v-if="serverStopped && assistantAvailable"
              type="button"
              class="k-btn k-btn--primary k-btn--sm"
              @click="askAssistantToFix"
            >
              Ask assistant
            </button>
            <router-link v-if="hasProjectsPage" :to="projectHref" class="k-btn k-btn--ghost k-btn--sm">Open project</router-link>
            <button
              type="button"
              class="k-btn k-btn--ghost k-btn--sm"
              :disabled="checking || loading"
              :aria-busy="checking || loading"
              @click="checkNow"
            >
              {{ checking || loading ? 'Checking…' : 'Check now' }}
            </button>
          </template>
        </InlineNotification>
        <InlineNotification
          v-else-if="authorNotice"
          :class="isFullBleed ? 'mx-4 mt-3 mb-2 shrink-0 sm:mx-8' : 'mb-3'"
          tone="info"
          title="Only this add-on's authors can open these pages here"
          message="The workspace's members can open this version once an admin approves it. Each new version needs approval again."
          action-label="Approve for this workspace"
          :action-busy="approving"
          announce="off"
          @action="approve"
        />
      </template>
      <!-- The add-on's element is attached here by hand: it is not Vue's. -->
      <div ref="mount" :class="isFullBleed ? 'flex h-full min-h-0 min-w-0 flex-1 flex-col' : ''" v-show="attached" />
    </div>
  </AppLayout>
</template>
