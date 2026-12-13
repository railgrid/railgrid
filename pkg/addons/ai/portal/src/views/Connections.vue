<!-- Tool connections: list, Railgrid Precision Flat single-screen creation
     (paste tool link -> Continue -> personal/shared OAuth sign-in or token, with
     GitHub / Web search / Custom API direct shortcuts and collapsed Advanced),
     detail editing, OAuth sign-in status/connect/disconnect, and access grants. -->
<script setup lang="ts">
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@portal/portalkit/ResourceTableEditButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowLeft, ArrowRight, Check, Eye, EyeOff, Globe, KeyRound, Loader2, Plug, Plus, Search, Trash2, Wrench, type LucideIcon } from 'lucide-vue-next'
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { api, currentCluster, errorMessage } from '../api'
import AccessSection from '../components/AccessSection.vue'
import { connDef } from '../conn-defs'
import { isValidEndpoint, isValidOAuthEndpoint } from '../endpoint'
import { addonHref } from '../links'
import {
  OAUTH_CALLBACK_PATH,
  buildAuthorizeURL,
  generatePKCE,
  openMCPOAuthPopupWindow,
  runMCPOAuthPopup,
} from '../mcpOAuth'
import {
  buildHeadersPayload,
  credentialSummary,
  deriveConnectionSlug,
  deriveToolLabel,
  parseScopesInput,
  toHeaderDrafts,
  type HeaderDraft,
} from '../toolConnectionForm'
import type {
  OAuthDiscoverResult,
  OAuthStatusResult,
  ToolConnection,
  ToolConnectionAuthMode,
  ToolConnectionOAuthScope,
  ToolConnectionType,
} from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ view: 'list' | 'create' | 'detail'; name?: string; type?: string }>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean] }>()

const NAME = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const GLYPHS: Record<string, LucideIcon> = { github: Plug, mcp: Wrench, websearch: Search, http: Globe }

const fullCallbackURL = computed(() =>
  typeof window !== 'undefined' && window.location?.origin
    ? `${window.location.origin}${OAUTH_CALLBACK_PATH}`
    : OAUTH_CALLBACK_PATH,
)

const connections = useRead(() => api.listToolConnections(), list => list.some(c => c.ready === undefined), ['toolconnections'])
const deleting = ref<string | null>(null)
const actionError = ref<string | null>(null)

function statusOf(c: ToolConnection): { label: string; tone: 'success' | 'warning' | 'danger' | 'muted' } {
  if (c.ready === true) return { label: 'Ready', tone: 'success' }
  if (c.ready === false) {
    if (c.reason === 'AuthorizationRequired') return { label: 'Sign in needed', tone: 'warning' }
    if (c.reason === 'TokenExpired' || c.reason === 'RefreshFailed') return { label: 'Reconnect needed', tone: 'danger' }
    if (c.reason === 'HeaderSecretMissing') return { label: 'Missing header secret', tone: 'danger' }
    if (c.reason === 'SecretUnresolved' || c.reason === 'SecretIncomplete') return { label: 'Needs credential', tone: 'danger' }
    return { label: 'Needs attention', tone: 'danger' }
  }
  return { label: 'Checking…', tone: 'muted' }
}

function authSummary(c: ToolConnection): string {
  if (c.auth?.mode === 'oauth') {
    const scope = c.auth.oauth?.scope === 'workspace' ? 'Shared workspace' : 'Per user'
    return `OAuth 2.1 · ${scope}`
  }
  if (c.auth?.mode === 'bearer') return 'Bearer token'
  return 'None'
}

function endpoint(c: ToolConnection): string {
  if (c.url) return c.url
  if (c.type === 'github') return 'api.githubcopilot.com'
  if (c.type === 'websearch') return 'Brave Search API'
  return ''
}

const rows = computed(() => (connections.value.value ?? []).map(c => ({
  id: c.name,
  name: c.displayName || c.name,
  type: connDef(c.type)?.label ?? c.type,
  endpoint: endpoint(c),
  credential: credentialSummary(c),
  status: statusOf(c).label,
  item: c,
})))
const asConn = (row: Record<string, unknown>): ToolConnection => row.item as ToolConnection
const showFirstRun = computed(() => connections.loaded.value && !rows.value.length && !connections.error.value)

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  emit('navigate', subPath)
}

async function remove(c: ToolConnection) {
  const ok = await confirmDialog({
    title: `Delete connection “${c.displayName || c.name}”?`,
    message: 'Agents and apps using this connection will lose access through it. Its stored credentials are deleted with it.',
    danger: true,
    confirmLabel: 'Delete',
  })
  if (!ok) return
  deleting.value = c.name
  try {
    await api.deleteToolConnection(c.name)
    actionError.value = null
    toast('info', 'Connection deletion requested.')
    await connections.reload()
    if (props.view === 'detail') emit('navigate', 'tools', true)
  } catch (e) {
    actionError.value = `Could not delete ${c.name}: ${errorMessage(e)}`
  } finally {
    deleting.value = null
  }
}

// ---- custom header row helpers --------------------------------------------
let nextHeaderId = 1
const allocHeaderId = () => nextHeaderId++
function addHeaderRow(list: HeaderDraft[]) {
  list.push({ id: allocHeaderId(), name: '', value: '', secret: false })
}
function removeHeaderRow(list: HeaderDraft[], id: number) {
  const idx = list.findIndex(r => r.id === id)
  if (idx !== -1) list.splice(idx, 1)
}

// ---- create (Railgrid Precision Flat simple flow) -------------------------
type CreateScreen = 'link' | 'oauth-ready' | 'oauth-appid' | 'token' | 'open' | 'github' | 'websearch' | 'http'

const createScreen = ref<CreateScreen>('link')
const createState = reactive({
  url: '',
  token: '',
  showToken: false,
  webMode: 'brave' as 'brave' | 'searxng',
  oauthScope: 'user' as ToolConnectionOAuthScope,
  authMode: 'none' as ToolConnectionAuthMode,
  authorizationEndpoint: '',
  tokenEndpoint: '',
  clientID: '',
  clientSecret: '',
  showClientSecret: false,
  scopesText: '',
  resource: '',
  callbackURL: '',
  dcrUsed: false,
  requiresClientID: false,
  displayName: '',
  customName: '',
})
const createHeaders = ref<HeaderDraft[]>([])
const createAdvancedOpen = ref(false)
const createProbeBusy = ref(false)
const createProbeFailed = ref(false)
const createBusy = ref(false)
const createOAuthWaiting = ref(false)
const createError = ref('')
const callbackCopied = ref(false)
let componentMounted = true
let activeOAuthAbort: AbortController | null = null
let activeOAuthPopup: Window | null = null
let createOAuthRedirectOnAbort = false
let detailOAuthToastOnAbort = false
const createDiscoverCache = new Map<string, OAuthDiscoverResult>()

function abortActiveOAuth() {
  activeOAuthAbort?.abort()
  activeOAuthAbort = null
  try { activeOAuthPopup?.close() } catch { /* ignore */ }
  activeOAuthPopup = null
}

function cancelCreateOAuthSignIn() {
  if (!createOAuthWaiting.value) return
  createOAuthRedirectOnAbort = true
  abortActiveOAuth()
}

function cancelDetailOAuthSignIn() {
  if (!oauthPopupWaiting.value) return
  detailOAuthToastOnAbort = true
  abortActiveOAuth()
}

onUnmounted(() => {
  componentMounted = false
  abortActiveOAuth()
})

const effectiveCallbackURL = computed(() => createState.callbackURL || fullCallbackURL.value)

function screenForRouteType(t: string | undefined): CreateScreen {
  if (t === 'github' || t === 'websearch' || t === 'http') return t
  return 'link'
}

function clearCreateAuthState() {
  createState.token = ''
  createState.showToken = false
  createState.authMode = 'none'
  createState.authorizationEndpoint = ''
  createState.tokenEndpoint = ''
  createState.clientID = ''
  createState.clientSecret = ''
  createState.showClientSecret = false
  createState.scopesText = ''
  createState.resource = ''
  createState.callbackURL = ''
  createState.dcrUsed = false
  createState.requiresClientID = false
  createHeaders.value = []
  createError.value = ''
  createProbeFailed.value = false
  callbackCopied.value = false
}

function resetCreateState(targetScreen: CreateScreen = screenForRouteType(props.type)) {
  abortActiveOAuth()
  createDiscoverCache.clear()
  createScreen.value = targetScreen
  createState.url = ''
  createState.webMode = 'brave'
  createState.oauthScope = 'user'
  createState.displayName = ''
  createState.customName = ''
  clearCreateAuthState()
  createAdvancedOpen.value = false
  createProbeBusy.value = false
  createBusy.value = false
  createOAuthWaiting.value = false
}

watch([() => props.view, () => props.type], ([view]) => {
  if (view === 'create') resetCreateState(screenForRouteType(props.type))
}, { immediate: true })

const createLocked = computed(() => createProbeBusy.value || createBusy.value)
const activeCreateType = computed<ToolConnectionType>(() => {
  if (createScreen.value === 'github' || createScreen.value === 'websearch' || createScreen.value === 'http') {
    return createScreen.value
  }
  return 'mcp'
})
const detectedToolTitle = computed(() =>
  createState.displayName.trim() || deriveToolLabel(createState.url, 'MCP server'),
)
const detectedHost = computed(() => {
  try {
    return new URL(createState.url.trim()).hostname
  } catch {
    return createState.url.trim()
  }
})
const existingConnectionNames = computed(() => (connections.value.value ?? []).map(c => c.name))
const derivedSlug = computed(() =>
  deriveConnectionSlug({
    customName: createState.customName,
    displayName: createState.displayName,
    url: createState.url,
    type: activeCreateType.value,
    existingNames: existingConnectionNames.value,
  }),
)
const hasCreateDraft = computed(() =>
  Boolean(
    createState.url.trim()
    || createState.token.trim()
    || createState.clientID.trim()
    || createState.clientSecret.trim()
    || createState.displayName.trim()
    || createState.customName.trim()
    || createHeaders.value.some(h => h.name.trim() || h.value.trim()),
  ),
)

const createLinkError = computed(() => {
  const trimmed = createState.url.trim()
  if (!trimmed || (createScreen.value !== 'link' && createScreen.value !== 'http' && !(createScreen.value === 'websearch' && createState.webMode === 'searxng'))) {
    return ''
  }
  return isValidEndpoint(trimmed) ? '' : 'Enter a valid HTTP or HTTPS URL without credentials, a query, or a fragment.'
})

const createHeaderTitle = computed(() => {
  if (createScreen.value === 'github') return 'Connect GitHub'
  if (createScreen.value === 'websearch') return 'Connect Web search'
  if (createScreen.value === 'http') return 'Connect a custom API'
  return 'Connect a tool'
})
const createHeaderDescription = computed(() => {
  if (createScreen.value === 'github') return 'Give agents access to issues, pull requests, and code search.'
  if (createScreen.value === 'websearch') return 'Enable live web search with Brave Search or a self-hosted SearXNG instance.'
  if (createScreen.value === 'http') return 'Expose an HTTP API endpoint to agents and apps in this workspace.'
  return 'Paste the link from an external tool, or choose a direct integration below.'
})

const createPrimaryLabel = computed(() => {
  if (createProbeBusy.value) return 'Checking…'
  if (createBusy.value) return 'Connecting…'
  if (createScreen.value === 'link') return 'Continue'
  if (createScreen.value === 'oauth-ready' || createScreen.value === 'oauth-appid') {
    return `Sign in with ${detectedToolTitle.value}`
  }
  if (createScreen.value === 'github') return 'Connect GitHub'
  if (createScreen.value === 'websearch') return 'Connect Web search'
  return 'Connect'
})

const createAsideBadge = computed<{ label: string; tone: 'success' | 'warning' | 'danger' | 'muted' }>(() => {
  if (createScreen.value === 'oauth-ready' || createScreen.value === 'open') {
    return { label: createScreen.value === 'oauth-ready' ? 'Ready to sign in' : 'Open tool', tone: 'success' }
  }
  if (createScreen.value === 'oauth-appid') return { label: 'Needs App ID', tone: 'warning' }
  if (createScreen.value === 'token') return { label: 'Token required', tone: 'muted' }
  return { label: 'Direct setup', tone: 'muted' }
})
const createAsideAccess = computed(() => {
  if (createScreen.value === 'oauth-ready' || createScreen.value === 'oauth-appid') {
    return createState.oauthScope === 'user' ? 'Each person uses their own account' : 'Shared workspace account'
  }
  if (createScreen.value === 'token') return 'Shared workspace token'
  if (createScreen.value === 'open') return 'Open (no sign-in required)'
  if (createScreen.value === 'websearch' && createState.webMode === 'searxng') return 'Open (no key required)'
  if (createScreen.value === 'http' && !createState.token.trim()) return 'Open or custom headers'
  return 'Shared workspace key'
})
const createAsideRunsIn = computed(() =>
  (createScreen.value === 'oauth-ready' || createScreen.value === 'oauth-appid') && createState.oauthScope === 'user'
    ? 'Interactive chat only'
    : 'Chat & background tasks',
)

const showHeadersInAdvanced = computed(() =>
  activeCreateType.value === 'mcp' || activeCreateType.value === 'http',
)
const showManualOAuthInAdvanced = computed(() =>
  activeCreateType.value === 'mcp' && createScreen.value !== 'link',
)

function switchShortcut(target: 'link' | 'github' | 'websearch' | 'http') {
  if (createLocked.value) return
  if (target === 'link') {
    clearCreateAuthState()
    createScreen.value = target
    emit('navigate', 'create/tool', true)
    return
  }
  createError.value = ''
  createProbeFailed.value = false
  createScreen.value = target
  emit('navigate', `create/tool/${target}`, true)
}

function setManualAuthOverride(mode: ToolConnectionAuthMode) {
  createState.authMode = mode
  createError.value = ''
  createProbeFailed.value = false
  if (mode === 'oauth') {
    createScreen.value = createState.clientID.trim() && createState.authorizationEndpoint.trim() ? 'oauth-ready' : 'oauth-appid'
  } else if (mode === 'bearer') {
    createScreen.value = 'token'
  } else {
    createScreen.value = 'open'
  }
}

function openManualSetup() {
  createAdvancedOpen.value = true
  createError.value = ''
  createProbeFailed.value = false
  createState.authMode = 'oauth'
  createScreen.value = 'oauth-appid'
}

async function copyCallbackURI() {
  const url = effectiveCallbackURL.value
  try {
    if (!navigator.clipboard?.writeText) throw new Error('clipboard unavailable')
    await navigator.clipboard.writeText(url)
    callbackCopied.value = true
    window.setTimeout(() => { callbackCopied.value = false }, 1600)
  } catch {
    toast('info', `Copy this URL: ${url}`)
  }
}

async function probeCreateLink() {
  if (createLocked.value) return
  createError.value = ''
  createProbeFailed.value = false
  const url = createState.url.trim()
  if (!url) {
    createError.value = 'Enter a tool link to continue.'
    return
  }
  if (!isValidEndpoint(url)) {
    createError.value = 'Enter a valid HTTP or HTTPS URL without credentials, a query, or a fragment.'
    return
  }
  createProbeBusy.value = true
  try {
    const scopes = parseScopesInput(createState.scopesText)
    const manualClientID = createState.clientID.trim()
    const cacheKey = `${url}\0${fullCallbackURL.value}\0${scopes.join(' ')}`
    let discovered = !manualClientID ? createDiscoverCache.get(cacheKey) : undefined
    if (!discovered) {
      const slugHint = NAME.test(derivedSlug.value) ? derivedSlug.value : 'draft'
      discovered = await api.discoverToolConnectionOAuth(slugHint, {
        url,
        redirectURI: fullCallbackURL.value,
        clientID: manualClientID || undefined,
        scopes,
      })
      if (!manualClientID && discovered.supportsOAuth && discovered.dcrUsed) {
        createDiscoverCache.set(cacheKey, discovered)
      }
    }
    if (discovered.supportsOAuth) {
      createState.authMode = 'oauth'
      createState.authorizationEndpoint = discovered.authorizationEndpoint ?? ''
      createState.tokenEndpoint = discovered.tokenEndpoint ?? ''
      createState.resource = discovered.resource ?? url
      createState.callbackURL = discovered.callbackURL ?? ''
      createState.scopesText = discovered.scopes?.length ? discovered.scopes.join(' ') : ''
      createState.clientID = discovered.clientID ?? ''
      createState.clientSecret = discovered.clientSecret ?? ''
      createState.dcrUsed = Boolean(discovered.dcrUsed)
      createState.requiresClientID = Boolean(discovered.requiresClientID)
      createScreen.value = createState.clientID.trim() ? 'oauth-ready' : 'oauth-appid'
    } else if (discovered.requiresAuth) {
      createState.authMode = 'bearer'
      createState.authorizationEndpoint = ''
      createState.tokenEndpoint = ''
      createState.clientID = ''
      createState.clientSecret = ''
      createState.scopesText = ''
      createState.resource = ''
      createState.callbackURL = ''
      createState.dcrUsed = false
      createState.requiresClientID = false
      createScreen.value = 'token'
    } else {
      createState.authMode = 'none'
      createState.authorizationEndpoint = ''
      createState.tokenEndpoint = ''
      createState.clientID = ''
      createState.clientSecret = ''
      createState.scopesText = ''
      createState.resource = ''
      createState.callbackURL = ''
      createState.dcrUsed = false
      createState.requiresClientID = false
      createScreen.value = 'open'
    }
  } catch (e) {
    createProbeFailed.value = true
    createError.value = `Could not inspect ${detectedHost.value}: ${errorMessage(e)}`
  } finally {
    createProbeBusy.value = false
  }
}

async function submitCreate(mode: 'primary' | 'save-only' = 'primary') {
  if (createLocked.value) return
  if (createScreen.value === 'link' && mode === 'primary') {
    await probeCreateLink()
    return
  }

  createError.value = ''
  const customSlug = createState.customName.trim()
  if (customSlug && !NAME.test(customSlug)) {
    createAdvancedOpen.value = true
    createError.value = 'Resource name: use lowercase letters, numbers, and hyphens.'
    return
  }
  const slug = derivedSlug.value
  if (existingConnectionNames.value.includes(slug)) {
    createAdvancedOpen.value = true
    createError.value = `A connection named “${slug}” already exists. Choose another resource name.`
    return
  }

  const type = activeCreateType.value
  const url = createState.url.trim()
  const headerAuthMode =
    (createScreen.value === 'oauth-ready' || createScreen.value === 'oauth-appid') ? 'oauth'
    : (createScreen.value === 'token' || createScreen.value === 'github') ? 'bearer'
    : createScreen.value === 'websearch' ? (createState.webMode === 'brave' ? 'bearer' : 'none')
    : createScreen.value === 'http' ? (createState.token.trim() ? 'bearer' : 'none')
    : 'none'
  const headerOut = (type === 'mcp' || type === 'http') ? buildHeadersPayload(createHeaders.value, { type, authMode: headerAuthMode }) : { headers: [], secretData: {} }
  if (headerOut.error) {
    createAdvancedOpen.value = true
    createError.value = headerOut.error
    return
  }

  const secretData: Record<string, string> = { ...headerOut.secretData }
  let auth: ToolConnection['auth'] = { mode: 'none' }

  if (createScreen.value === 'oauth-ready' || createScreen.value === 'oauth-appid') {
    const authEP = createState.authorizationEndpoint.trim()
    const tokEP = createState.tokenEndpoint.trim()
    if (!authEP || !isValidOAuthEndpoint(authEP) || !tokEP || !isValidOAuthEndpoint(tokEP)) {
      createAdvancedOpen.value = true
      createError.value = 'Enter valid HTTP or HTTPS OAuth authorization and token endpoints.'
      return
    }
    const clientID = createState.clientID.trim()
    if (mode === 'primary' && !clientID) {
      createError.value = 'Paste your App ID before signing in, or choose "Save without signing in".'
      return
    }
    const scopes = parseScopesInput(createState.scopesText)
    const clientSecret = createState.clientSecret.trim()
    if (clientSecret) secretData.client_secret = clientSecret
    auth = {
      mode: 'oauth',
      oauth: {
        scope: createState.oauthScope,
        authorizationEndpoint: authEP,
        tokenEndpoint: tokEP,
        resource: createState.resource.trim() || undefined,
        scopes: scopes.length ? scopes : undefined,
        clientID: clientID || undefined,
        clientSecretKey: clientSecret ? 'client_secret' : undefined,
      },
    }
  } else if (createScreen.value === 'token' || createScreen.value === 'github') {
    const tok = createState.token.trim()
    if (!tok) {
      createError.value = createScreen.value === 'github' ? 'Paste your personal access token.' : 'Paste an access token to connect.'
      return
    }
    if (createScreen.value === 'github' && url && !isValidEndpoint(url)) {
      createAdvancedOpen.value = true
      createError.value = 'Enter a valid HTTP or HTTPS GitHub Enterprise endpoint.'
      return
    }
    auth = { mode: 'bearer' }
    secretData.token = tok
  } else if (createScreen.value === 'websearch') {
    if (createState.webMode === 'brave') {
      const tok = createState.token.trim()
      if (!tok) {
        createError.value = 'Enter your Brave Search API key.'
        return
      }
      auth = { mode: 'bearer' }
      secretData.token = tok
    } else {
      if (!url || !isValidEndpoint(url)) {
        createError.value = 'Enter a valid HTTP or HTTPS SearXNG URL.'
        return
      }
      auth = { mode: 'none' }
    }
  } else if (createScreen.value === 'http') {
    if (!url || !isValidEndpoint(url)) {
      createError.value = 'Enter a valid HTTP or HTTPS base URL.'
      return
    }
    const tok = createState.token.trim()
    if (tok) {
      auth = { mode: 'bearer' }
      secretData.token = tok
    }
  } else if (createScreen.value === 'open') {
    if (!url || !isValidEndpoint(url)) {
      createError.value = 'Enter a valid HTTP or HTTPS server URL.'
      return
    }
    auth = { mode: 'none' }
  }

  const wantsOAuthSignIn = (createScreen.value === 'oauth-ready' || createScreen.value === 'oauth-appid') && mode === 'primary'
  const expectedCluster = currentCluster()
  abortActiveOAuth()
  const popup = wantsOAuthSignIn ? openMCPOAuthPopupWindow() : null
  if (popup) activeOAuthPopup = popup

  const displayName = createState.displayName.trim() || (type === 'mcp' && url ? deriveToolLabel(url, '') : '')

  createBusy.value = true
  try {
    await api.createToolConnection(slug, {
      type,
      displayName: displayName || undefined,
      url: (createScreen.value === 'websearch' && createState.webMode === 'brave') ? undefined : (url || undefined),
      auth,
      headers: headerOut.headers.length ? headerOut.headers : undefined,
      secretData,
    })
  } catch (e) {
    try { popup?.close() } catch { /* ignore */ }
    if (activeOAuthPopup === popup) activeOAuthPopup = null
    if (componentMounted) {
      createError.value = errorMessage(e)
      createBusy.value = false
    }
    return
  }

  if (!componentMounted || expectedCluster !== currentCluster()) {
    try { popup?.close() } catch { /* ignore */ }
    if (activeOAuthPopup === popup) activeOAuthPopup = null
    if (componentMounted) createBusy.value = false
    return
  }

  if (wantsOAuthSignIn && auth.oauth?.clientID) {
    const redirectURI = effectiveCallbackURL.value
    if (popup) activeOAuthPopup = popup
    const controller = new AbortController()
    activeOAuthAbort = controller
    createOAuthRedirectOnAbort = false
    createOAuthWaiting.value = true
    try {
      const pkce = await generatePKCE()
      const authorizeURL = buildAuthorizeURL({
        authorizationEndpoint: auth.oauth.authorizationEndpoint,
        clientID: auth.oauth.clientID,
        redirectURI,
        state: pkce.state,
        codeChallenge: pkce.codeChallenge,
        scopes: auth.oauth.scopes,
        resource: auth.oauth.resource || url,
      })
      const { code } = await runMCPOAuthPopup({
        authorizeURL,
        state: pkce.state,
        popup,
        signal: controller.signal,
      })
      if (!componentMounted || controller.signal.aborted || expectedCluster !== currentCluster()) return
      await api.exchangeToolConnectionOAuth(slug, {
        code,
        codeVerifier: pkce.codeVerifier,
        redirectURI,
        clientID: auth.oauth.clientID,
      })
      if (!componentMounted || expectedCluster !== currentCluster()) return
      toast('info', `${displayName || slug} connected and signed in.`)
    } catch (e) {
      try { popup?.close() } catch { /* ignore */ }
      if (!componentMounted || expectedCluster !== currentCluster()) return
      if (controller.signal.aborted) {
        if (!createOAuthRedirectOnAbort) return
        toast('info', 'Connection saved — sign-in canceled.')
      } else {
        toast('warning', `Connection saved — ${errorMessage(e)}`)
      }
    } finally {
      createOAuthRedirectOnAbort = false
      if (activeOAuthAbort === controller) activeOAuthAbort = null
      if (activeOAuthPopup === popup) activeOAuthPopup = null
      if (componentMounted) {
        createOAuthWaiting.value = false
        createBusy.value = false
      }
    }
  } else {
    toast('info', 'Connection created.')
  }

  if (!componentMounted || expectedCluster !== currentCluster()) {
    if (componentMounted) createBusy.value = false
    return
  }
  createBusy.value = false
  resetCreateState('link')
  emit('navigate', `tools/${encodeURIComponent(slug)}`, true)
}

async function cancelCreate() {
  if (createOAuthWaiting.value) {
    abortActiveOAuth()
    toast('info', 'Connection saved — sign-in canceled.')
    resetCreateState('link')
    emit('navigate', 'tools', true)
    return
  }
  if (createLocked.value) return
  if (hasCreateDraft.value) {
    const ok = await confirmDialog({
      title: 'Discard connection changes?',
      message: 'Your unsaved changes will be lost.',
      confirmLabel: 'Discard changes',
    })
    if (!ok) return
  }
  resetCreateState('link')
  emit('navigate', 'tools', true)
}

function followCreateBack(event: MouseEvent) {
  if (createLocked.value && !createOAuthWaiting.value) { event.preventDefault(); return }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  void cancelCreate()
}

// ---- detail ---------------------------------------------------------------
const detail = useRead(() => props.view === 'detail' && props.name ? api.getToolConnection(props.name) : Promise.resolve(null), c => !!c && c.ready === undefined, props.view === 'detail' ? ['toolconnections'] : [])
const current = computed(() => detail.value.value)
const notFound = computed(() => !!detail.error.value && /not found/i.test(detail.error.value))
const editValues = ref({ displayName: '', url: '', token: '', clientID: '', clientSecret: '' })
const editShowToken = ref(false)
const editShowClientSecret = ref(false)
const editHeaders = ref<HeaderDraft[]>([])
const initialHeadersSnapshot = ref('')
const hydratedFor = ref('')
const editBusy = ref(false)
const editError = ref('')

// OAuth status & connect/disconnect flow
const oauthStatus = ref<OAuthStatusResult | null>(null)
const detailCallbackURL = computed(() => oauthStatus.value?.callbackURL || fullCallbackURL.value)
const oauthPopupWaiting = ref(false)
const oauthStatusLoading = ref(false)
const oauthActionBusy = ref(false)
const oauthActionError = ref('')

async function loadOAuthStatus(name: string) {
  oauthStatusLoading.value = true
  oauthActionError.value = ''
  try {
    oauthStatus.value = await api.getToolConnectionOAuthStatus(name)
  } catch (e) {
    oauthActionError.value = errorMessage(e)
  } finally {
    oauthStatusLoading.value = false
  }
}

watch(current, c => {
  if (!c) {
    oauthStatus.value = null
    return
  }
  if (c.auth?.mode === 'oauth' && (!oauthStatus.value || hydratedFor.value !== c.name)) {
    void loadOAuthStatus(c.name)
  } else if (c.auth?.mode !== 'oauth') {
    oauthStatus.value = null
  }
  if (hydratedFor.value === c.name) return
  hydratedFor.value = c.name
  editValues.value = {
    displayName: c.displayName ?? '',
    url: c.url ?? '',
    token: '',
    clientID: c.auth?.oauth?.clientID ?? '',
    clientSecret: '',
  }
  editShowToken.value = false
  editShowClientSecret.value = false
  editHeaders.value = toHeaderDrafts(c.headers, allocHeaderId)
  initialHeadersSnapshot.value = JSON.stringify(c.headers ?? [])
})

const editHeadersChanged = computed(() => {
  if (!current.value || (current.value.type !== 'mcp' && current.value.type !== 'http')) return false
  const out = buildHeadersPayload(editHeaders.value, { type: current.value.type, authMode: current.value.auth?.mode })
  return Boolean(out.error) || Object.keys(out.secretData).length > 0 || JSON.stringify(out.headers) !== initialHeadersSnapshot.value
})

const editChanged = computed(() => {
  const c = current.value
  if (!c) return false
  return (
    editValues.value.token.trim() !== ''
    || editValues.value.clientSecret.trim() !== ''
    || editValues.value.displayName.trim() !== (c.displayName ?? '')
    || editValues.value.url.trim() !== (c.url ?? '')
    || (c.auth?.mode === 'oauth' && editValues.value.clientID.trim() !== (c.auth.oauth?.clientID ?? ''))
    || editHeadersChanged.value
  )
})

const urlLabel = computed(() => {
  const c = current.value
  if (!c) return 'Endpoint URL'
  if (c.type === 'github') return 'MCP endpoint (GitHub Enterprise only)'
  if (c.type === 'websearch') return 'SearXNG URL (empty for the Brave API)'
  return c.type === 'mcp' ? 'Server endpoint' : 'Base URL'
})

async function startOAuthSignIn() {
  const c = current.value
  if (!c || c.auth?.mode !== 'oauth' || !c.auth.oauth || oauthActionBusy.value) return
  oauthActionError.value = ''
  const redirectURI = detailCallbackURL.value
  const clientID = c.auth.oauth.clientID?.trim()
  if (!clientID) {
    oauthActionError.value = `Register redirect URI ${redirectURI}, then enter and save a Client ID below before signing in.`
    return
  }
  const expectedCluster = currentCluster()
  const popup = openMCPOAuthPopupWindow()
  abortActiveOAuth()
  if (popup) activeOAuthPopup = popup
  const controller = new AbortController()
  activeOAuthAbort = controller
  detailOAuthToastOnAbort = false
  oauthActionBusy.value = true
  oauthPopupWaiting.value = true
  try {
    const pkce = await generatePKCE()
    const authorizeURL = buildAuthorizeURL({
      authorizationEndpoint: c.auth.oauth.authorizationEndpoint,
      clientID,
      redirectURI,
      state: pkce.state,
      codeChallenge: pkce.codeChallenge,
      scopes: c.auth.oauth.scopes,
      resource: c.auth.oauth.resource || c.url,
    })
    const { code } = await runMCPOAuthPopup({
      authorizeURL,
      state: pkce.state,
      popup,
      signal: controller.signal,
    })
    if (!componentMounted || controller.signal.aborted || expectedCluster !== currentCluster()) return
    oauthStatus.value = await api.exchangeToolConnectionOAuth(c.name, {
      code,
      codeVerifier: pkce.codeVerifier,
      redirectURI,
      clientID,
    })
    if (!componentMounted || expectedCluster !== currentCluster()) return
    toast('info', 'OAuth authorization completed.')
    await detail.reload()
  } catch (e) {
    try { popup?.close() } catch { /* ignore */ }
    if (!componentMounted || expectedCluster !== currentCluster()) return
    if (controller.signal.aborted) {
      if (detailOAuthToastOnAbort) toast('info', 'OAuth sign-in canceled.')
      return
    }
    oauthActionError.value = errorMessage(e)
  } finally {
    detailOAuthToastOnAbort = false
    if (activeOAuthAbort === controller) activeOAuthAbort = null
    if (activeOAuthPopup === popup) activeOAuthPopup = null
    if (componentMounted) {
      oauthPopupWaiting.value = false
      oauthActionBusy.value = false
    }
  }
}

async function disconnectOAuth() {
  const c = current.value
  if (!c || oauthActionBusy.value) return
  oauthActionBusy.value = true
  oauthActionError.value = ''
  try {
    oauthStatus.value = await api.disconnectToolConnectionOAuth(c.name)
    toast('info', 'OAuth session disconnected.')
    await detail.reload()
  } catch (e) {
    oauthActionError.value = errorMessage(e)
  } finally {
    oauthActionBusy.value = false
  }
}

async function saveEdit() {
  const c = current.value
  if (!c || editBusy.value) return
  editError.value = ''
  const url = editValues.value.url.trim()
  if ((c.type === 'mcp' || c.type === 'http') && !url) { editError.value = `${urlLabel.value} is required.`; return }
  if (url && !isValidEndpoint(url)) { editError.value = 'Enter a valid HTTP or HTTPS URL, without credentials, a query or a fragment.'; return }

  const secretData: Record<string, string> = {}
  if (c.auth?.mode === 'bearer' && editValues.value.token.trim()) {
    secretData[c.secretKey || 'token'] = editValues.value.token.trim()
  }

  let headersUpdate: ToolConnection['headers'] | null | undefined = undefined
  if (c.type === 'mcp' || c.type === 'http') {
    const headerOut = buildHeadersPayload(editHeaders.value, { type: c.type, authMode: c.auth?.mode })
    if (headerOut.error) { editError.value = headerOut.error; return }
    headersUpdate = headerOut.headers.length ? headerOut.headers : null
    Object.assign(secretData, headerOut.secretData)
  }

  let authUpdate: Parameters<typeof api.updateToolConnection>[1]['auth'] = undefined
  if (c.auth?.mode === 'oauth' && c.auth.oauth) {
    const nextClientID = editValues.value.clientID.trim()
    const nextClientSecret = editValues.value.clientSecret.trim()
    const clientSecretKey = nextClientSecret ? (c.auth.oauth.clientSecretKey || 'client_secret') : c.auth.oauth.clientSecretKey
    if (nextClientSecret && clientSecretKey) {
      secretData[clientSecretKey] = nextClientSecret
    }
    if (nextClientID !== (c.auth.oauth.clientID ?? '') || nextClientSecret) {
      authUpdate = {
        mode: 'oauth',
        oauth: {
          ...c.auth.oauth,
          clientID: nextClientID || null,
          clientSecretKey,
        },
      }
    }
  }

  editBusy.value = true
  try {
    await api.updateToolConnection(c, {
      displayName: editValues.value.displayName.trim(),
      url,
      auth: authUpdate,
      headers: headersUpdate,
      secretData,
    })
    toast('info', 'Connection updated.')
    hydratedFor.value = ''
    await detail.reload()
  } catch (e) {
    editError.value = errorMessage(e)
  } finally {
    editBusy.value = false
  }
}
</script>

<template>
  <!-- create: Railgrid Precision Flat two-column workbench -->
  <div v-if="view === 'create'" class="k-create-page ai-create-page">
    <a class="k-btn k-btn--ghost k-back-action" :href="addonHref('tools')" :aria-disabled="(createLocked && !createOAuthWaiting) ? 'true' : undefined" @click="followCreateBack">
      <ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Tool connections
    </a>
    <header class="k-create-header">
      <h1 class="k-create-title" tabindex="-1">{{ createHeaderTitle }}</h1>
      <p class="k-create-description">{{ createHeaderDescription }}</p>
    </header>

    <form class="k-create-surface ai-create-surface k-model-form" :aria-busy="createLocked" novalidate @submit.prevent="submitCreate('primary')">
      <div class="ai-workbench">
        <div class="ai-workbench__primary">
        <!-- Entry screen: Paste tool link or pick a direct shortcut -->
        <template v-if="createScreen === 'link'">
          <label for="ai-tool-link" class="ai-field">
            <span>Tool link</span>
            <input
              id="ai-tool-link"
              v-model="createState.url"
              class="k-input ai-mono"
              type="url"
              placeholder="https://mcp.linear.app/mcp"
              autocomplete="off"
              :disabled="createLocked"
              :aria-invalid="Boolean(createLinkError) || undefined"
              aria-describedby="ai-tool-link-hint"
            />
            <span id="ai-tool-link-hint" class="ai-hint">Works with Linear, Notion, Figma, and any MCP-compatible tool link.</span>
            <span v-if="createLinkError" class="ai-hint ai-danger" role="alert">{{ createLinkError }}</span>
          </label>

          <div class="ai-connect-section-divider">
            <span class="ai-connect-kicker">Or connect directly</span>
            <div class="ai-connect-shortcuts">
              <button type="button" class="ai-connect-tile" :disabled="createLocked" @click="switchShortcut('github')">
                <span class="ai-connect-tile__head"><Plug :size="16" :stroke-width="1.75" aria-hidden="true" /></span>
                <span class="ai-connect-tile__title">GitHub</span>
                <span class="ai-connect-tile__desc">Access token</span>
              </button>
              <button type="button" class="ai-connect-tile" :disabled="createLocked" @click="switchShortcut('websearch')">
                <span class="ai-connect-tile__head"><Search :size="16" :stroke-width="1.75" aria-hidden="true" /></span>
                <span class="ai-connect-tile__title">Web search</span>
                <span class="ai-connect-tile__desc">Brave or SearXNG</span>
              </button>
              <button type="button" class="ai-connect-tile" :disabled="createLocked" @click="switchShortcut('http')">
                <span class="ai-connect-tile__head"><Globe :size="16" :stroke-width="1.75" aria-hidden="true" /></span>
                <span class="ai-connect-tile__title">Custom API</span>
                <span class="ai-connect-tile__desc">HTTP endpoint</span>
              </button>
            </div>
          </div>
        </template>

        <!-- Detected OAuth (auto-registered or Client ID already known) -->
        <template v-else-if="createScreen === 'oauth-ready'">
          <div class="ai-connect-identity">
            <div class="ai-connect-identity__main">
              <span class="ai-connect-identity__glyph" aria-hidden="true"><Wrench :size="16" :stroke-width="1.75" /></span>
              <div>
                <div class="ai-connect-identity__title">
                  <span>{{ detectedToolTitle }}</span>
                  <StatusBadge status="Sign-in ready" tone="success" />
                </div>
                <p class="ai-hint ai-mono">{{ detectedHost }}</p>
              </div>
            </div>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Change</button>
          </div>

          <div class="ai-connect-section-divider">
            <span class="ai-field"><span>Account access</span></span>
            <div class="ai-connect-scopes" role="group" aria-label="Account access">
              <button type="button" class="ai-connect-tile" :aria-pressed="createState.oauthScope === 'user'" :disabled="createLocked" @click="createState.oauthScope = 'user'">
                <span class="ai-connect-tile__head">
                  <span class="ai-connect-tile__title">Personal account</span>
                  <span v-if="createState.oauthScope === 'user'" class="ai-active-dot" aria-hidden="true" />
                </span>
                <span class="ai-connect-tile__desc">Each person signs in with their own account in chat.</span>
              </button>
              <button type="button" class="ai-connect-tile" :aria-pressed="createState.oauthScope === 'workspace'" :disabled="createLocked" @click="createState.oauthScope = 'workspace'">
                <span class="ai-connect-tile__head">
                  <span class="ai-connect-tile__title">Shared workspace</span>
                  <span v-if="createState.oauthScope === 'workspace'" class="ai-active-dot" aria-hidden="true" />
                </span>
                <span class="ai-connect-tile__desc">One login shared by teammates and scheduled tasks.</span>
              </button>
            </div>
          </div>
        </template>

        <!-- Detected OAuth requiring manual App / Client ID -->
        <template v-else-if="createScreen === 'oauth-appid'">
          <div class="ai-connect-identity">
            <div class="ai-connect-identity__main">
              <span class="ai-connect-identity__glyph" aria-hidden="true"><Wrench :size="16" :stroke-width="1.75" /></span>
              <div>
                <div class="ai-connect-identity__title">
                  <span>{{ detectedToolTitle }}</span>
                  <StatusBadge status="App ID needed" tone="warning" />
                </div>
                <p class="ai-hint ai-mono">{{ detectedHost }}</p>
              </div>
            </div>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Change</button>
          </div>

          <div class="ai-connect-section-divider">
            <div class="ai-field">
              <span>1. Add this redirect link in {{ detectedToolTitle }}</span>
              <div class="ai-connect-copybox">
                <code class="ai-mono">{{ effectiveCallbackURL }}</code>
                <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="copyCallbackURI">
                  {{ callbackCopied ? 'Copied' : 'Copy' }}
                </button>
              </div>
            </div>
            <label for="ai-oauth-appid" class="ai-field">
              <span>2. Paste your App ID *</span>
              <input id="ai-oauth-appid" v-model="createState.clientID" class="k-input ai-mono" placeholder="Client or App ID" autocomplete="off" :disabled="createLocked" />
            </label>
          </div>

          <div class="ai-connect-section-divider">
            <span class="ai-field"><span>Account access</span></span>
            <div class="ai-connect-scopes" role="group" aria-label="Account access">
              <button type="button" class="ai-connect-tile" :aria-pressed="createState.oauthScope === 'user'" :disabled="createLocked" @click="createState.oauthScope = 'user'">
                <span class="ai-connect-tile__head">
                  <span class="ai-connect-tile__title">Personal account</span>
                  <span v-if="createState.oauthScope === 'user'" class="ai-active-dot" aria-hidden="true" />
                </span>
                <span class="ai-connect-tile__desc">Each person signs in with their own account in chat.</span>
              </button>
              <button type="button" class="ai-connect-tile" :aria-pressed="createState.oauthScope === 'workspace'" :disabled="createLocked" @click="createState.oauthScope = 'workspace'">
                <span class="ai-connect-tile__head">
                  <span class="ai-connect-tile__title">Shared workspace</span>
                  <span v-if="createState.oauthScope === 'workspace'" class="ai-active-dot" aria-hidden="true" />
                </span>
                <span class="ai-connect-tile__desc">One login shared by teammates and scheduled tasks.</span>
              </button>
            </div>
          </div>
        </template>

        <!-- Detected token-based MCP server -->
        <template v-else-if="createScreen === 'token'">
          <div class="ai-connect-identity">
            <div class="ai-connect-identity__main">
              <span class="ai-connect-identity__glyph" aria-hidden="true"><Wrench :size="16" :stroke-width="1.75" /></span>
              <div>
                <div class="ai-connect-identity__title">
                  <span>{{ detectedToolTitle }}</span>
                  <StatusBadge status="Access token" tone="muted" />
                </div>
                <p class="ai-hint ai-mono">{{ detectedHost }}</p>
              </div>
            </div>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Change</button>
          </div>

          <div class="ai-connect-section-divider">
            <label for="ai-tool-token" class="ai-field">
              <span>Access token *</span>
              <div class="ai-password-wrap">
                <input
                  id="ai-tool-token"
                  v-model="createState.token"
                  class="k-input k-input--eye"
                  :class="{ 'ai-mono': createState.showToken }"
                  :type="createState.showToken ? 'text' : 'password'"
                  placeholder="Paste access token"
                  autocomplete="new-password"
                  :disabled="createLocked"
                />
                <button type="button" class="ai-eye-btn" :aria-label="createState.showToken ? 'Hide token' : 'Show token'" :disabled="createLocked" @click="createState.showToken = !createState.showToken">
                  <EyeOff v-if="createState.showToken" :size="15" :stroke-width="1.75" aria-hidden="true" />
                  <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                </button>
              </div>
              <span class="ai-hint">Stored in a workspace Secret and never shown again.</span>
            </label>
          </div>
        </template>

        <!-- Open / no-auth MCP server -->
        <template v-else-if="createScreen === 'open'">
          <div class="ai-connect-identity">
            <div class="ai-connect-identity__main">
              <span class="ai-connect-identity__glyph" aria-hidden="true"><Wrench :size="16" :stroke-width="1.75" /></span>
              <div>
                <div class="ai-connect-identity__title">
                  <span>{{ detectedToolTitle }}</span>
                  <StatusBadge status="No login needed" tone="success" />
                </div>
                <p class="ai-hint ai-mono">{{ detectedHost }}</p>
              </div>
            </div>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Change</button>
          </div>
          <div class="ai-connect-section-divider">
            <p class="ai-hint">This tool answered without requiring authentication. Click <strong>Connect</strong> below to save it.</p>
          </div>
        </template>

        <!-- Direct shortcut: GitHub -->
        <template v-else-if="createScreen === 'github'">
          <div class="ai-connect-direct-head">
            <span class="ai-connect-kicker">Direct integration · GitHub</span>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Use a tool link instead</button>
          </div>
          <label for="ai-github-token" class="ai-field">
            <span>Personal access token *</span>
            <div class="ai-password-wrap">
              <input
                id="ai-github-token"
                v-model="createState.token"
                class="k-input k-input--eye"
                :class="{ 'ai-mono': createState.showToken }"
                :type="createState.showToken ? 'text' : 'password'"
                placeholder="ghp_... or github_pat_..."
                autocomplete="new-password"
                :disabled="createLocked"
              />
              <button type="button" class="ai-eye-btn" :aria-label="createState.showToken ? 'Hide token' : 'Show token'" :disabled="createLocked" @click="createState.showToken = !createState.showToken">
                <EyeOff v-if="createState.showToken" :size="15" :stroke-width="1.75" aria-hidden="true" />
                <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
            <span class="ai-hint">Create at github.com/settings/tokens — grant <code>repo</code> (and <code>read:org</code> for org access).</span>
          </label>
        </template>

        <!-- Direct shortcut: Web search -->
        <template v-else-if="createScreen === 'websearch'">
          <div class="ai-connect-direct-head">
            <span class="ai-connect-kicker">Direct integration · Web search</span>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Use a tool link instead</button>
          </div>
          <div class="ai-choice-list" role="group" aria-label="Search provider">
            <button type="button" class="ai-choice-pill" :aria-pressed="createState.webMode === 'brave'" :disabled="createLocked" @click="createState.webMode = 'brave'">Brave API key</button>
            <button type="button" class="ai-choice-pill" :aria-pressed="createState.webMode === 'searxng'" :disabled="createLocked" @click="createState.webMode = 'searxng'">Self-hosted (SearXNG)</button>
          </div>
          <label v-if="createState.webMode === 'brave'" for="ai-brave-key" class="ai-field">
            <span>Brave API key *</span>
            <div class="ai-password-wrap">
              <input
                id="ai-brave-key"
                v-model="createState.token"
                class="k-input k-input--eye"
                :class="{ 'ai-mono': createState.showToken }"
                :type="createState.showToken ? 'text' : 'password'"
                placeholder="BSA..."
                autocomplete="new-password"
                :disabled="createLocked"
              />
              <button type="button" class="ai-eye-btn" :aria-label="createState.showToken ? 'Hide API key' : 'Show API key'" :disabled="createLocked" @click="createState.showToken = !createState.showToken">
                <EyeOff v-if="createState.showToken" :size="15" :stroke-width="1.75" aria-hidden="true" />
                <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
            <span class="ai-hint">Brave Search API key from <code>api.search.brave.com/app/keys</code>.</span>
          </label>
          <label v-else for="ai-searxng-url" class="ai-field">
            <span>SearXNG URL *</span>
            <input id="ai-searxng-url" v-model="createState.url" class="k-input ai-mono" type="url" placeholder="https://search.example.com" autocomplete="off" :disabled="createLocked" />
            <span class="ai-hint">The instance’s address; it must answer <code>/search?format=json</code>.</span>
          </label>
        </template>

        <!-- Direct shortcut: Custom HTTP API -->
        <template v-else-if="createScreen === 'http'">
          <div class="ai-connect-direct-head">
            <span class="ai-connect-kicker">Direct integration · Custom API</span>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="switchShortcut('link')">Use a tool link instead</button>
          </div>
          <label for="ai-http-url" class="ai-field">
            <span>Base URL *</span>
            <input id="ai-http-url" v-model="createState.url" class="k-input ai-mono" type="url" placeholder="https://api.example.com" autocomplete="off" :disabled="createLocked" />
          </label>
          <label for="ai-http-token" class="ai-field">
            <span>Access token <span class="ai-muted">(optional)</span></span>
            <div class="ai-password-wrap">
              <input
                id="ai-http-token"
                v-model="createState.token"
                class="k-input k-input--eye"
                :class="{ 'ai-mono': createState.showToken }"
                :type="createState.showToken ? 'text' : 'password'"
                placeholder="Leave blank if public or using custom headers"
                autocomplete="new-password"
                :disabled="createLocked"
              />
              <button type="button" class="ai-eye-btn" :aria-label="createState.showToken ? 'Hide token' : 'Show token'" :disabled="createLocked" @click="createState.showToken = !createState.showToken">
                <EyeOff v-if="createState.showToken" :size="15" :stroke-width="1.75" aria-hidden="true" />
                <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
          </label>
        </template>

        <InlineNotification
          v-if="createError"
          tone="error"
          :message="createError"
          :action-label="createProbeFailed ? 'Configure manually' : undefined"
          @action="openManualSetup"
        />

        <!-- Understated Advanced drawer (hidden until toggled from footer) -->
        <div v-if="createAdvancedOpen" class="ai-connect-advanced">
        <div class="ai-connect-two">
          <label for="ai-adv-display" class="ai-field">
            <span>Display name</span>
            <input id="ai-adv-display" v-model="createState.displayName" class="k-input" :placeholder="detectedToolTitle" autocomplete="off" :disabled="createLocked" />
          </label>
          <label for="ai-adv-slug" class="ai-field">
            <span>Resource name</span>
            <input id="ai-adv-slug" v-model="createState.customName" class="k-input ai-mono" :placeholder="derivedSlug" autocomplete="off" :disabled="createLocked" />
          </label>
        </div>

        <label v-if="createScreen === 'github'" for="ai-adv-ghe" class="ai-field">
          <span>GitHub Enterprise MCP endpoint</span>
          <input id="ai-adv-ghe" v-model="createState.url" class="k-input ai-mono" type="url" placeholder="https://api.githubcopilot.com/mcp" autocomplete="off" :disabled="createLocked" />
        </label>

        <div v-if="showHeadersInAdvanced" class="ai-connect-section-divider">
          <div class="k-model-form-row">
            <span class="ai-field"><span>Custom HTTP headers</span></span>
            <button type="button" class="ai-connect-actionlink" :disabled="createLocked" @click="addHeaderRow(createHeaders)">+ Add header</button>
          </div>
          <div v-if="createHeaders.length" class="ai-headers-list">
            <div v-for="row in createHeaders" :key="row.id" class="ai-header-row">
              <input v-model="row.name" class="k-input ai-mono" placeholder="Header name (e.g. X-Tenant)" aria-label="Header name" :disabled="createLocked" />
              <input v-model="row.value" class="k-input" :class="{ 'ai-mono': !row.secret }" :type="row.secret ? 'password' : 'text'" placeholder="Value" aria-label="Header value" autocomplete="off" :disabled="createLocked" />
              <label class="ai-header-secret"><input v-model="row.secret" class="k-checkbox" type="checkbox" :disabled="createLocked" /> Secret</label>
              <button type="button" class="k-icon-action ai-danger" aria-label="Remove header" title="Remove header" :disabled="createLocked" @click="removeHeaderRow(createHeaders, row.id)"><Trash2 :size="14" aria-hidden="true" /></button>
            </div>
          </div>
        </div>

        <div v-if="showManualOAuthInAdvanced" class="ai-connect-section-divider">
          <div class="k-model-form-row">
            <span class="ai-field"><span>Authentication method</span></span>
            <div class="ai-choice-list" role="group" aria-label="Authentication method">
              <button type="button" class="ai-choice-pill" :aria-pressed="createScreen === 'oauth-ready' || createScreen === 'oauth-appid'" :disabled="createLocked" @click="setManualAuthOverride('oauth')">OAuth 2.1</button>
              <button type="button" class="ai-choice-pill" :aria-pressed="createScreen === 'token'" :disabled="createLocked" @click="setManualAuthOverride('bearer')">Access token</button>
              <button type="button" class="ai-choice-pill" :aria-pressed="createScreen === 'open'" :disabled="createLocked" @click="setManualAuthOverride('none')">None</button>
            </div>
          </div>
          <div v-if="createScreen === 'oauth-ready' || createScreen === 'oauth-appid'" class="ai-connect-two">
            <label v-if="createScreen === 'oauth-ready'" for="ai-adv-clientid" class="ai-field">
              <span>Client ID</span>
              <input id="ai-adv-clientid" v-model="createState.clientID" class="k-input ai-mono" placeholder="OAuth Client ID" autocomplete="off" :disabled="createLocked" />
            </label>
            <label for="ai-adv-auth-ep" class="ai-field">
              <span>Authorization endpoint</span>
              <input id="ai-adv-auth-ep" v-model="createState.authorizationEndpoint" class="k-input ai-mono" placeholder="https://auth.example.com/authorize" autocomplete="off" :disabled="createLocked" />
            </label>
            <label for="ai-adv-tok-ep" class="ai-field">
              <span>Token endpoint</span>
              <input id="ai-adv-tok-ep" v-model="createState.tokenEndpoint" class="k-input ai-mono" placeholder="https://auth.example.com/token" autocomplete="off" :disabled="createLocked" />
            </label>
            <label for="ai-adv-scopes" class="ai-field">
              <span>Scopes</span>
              <input id="ai-adv-scopes" v-model="createState.scopesText" class="k-input ai-mono" placeholder="Space or comma separated" autocomplete="off" :disabled="createLocked" />
            </label>
            <label for="ai-adv-secret" class="ai-field">
              <span>Client secret</span>
              <div class="ai-password-wrap">
                <input
                  id="ai-adv-secret"
                  v-model="createState.clientSecret"
                  class="k-input k-input--eye"
                  :class="{ 'ai-mono': createState.showClientSecret }"
                  :type="createState.showClientSecret ? 'text' : 'password'"
                  placeholder="Optional — confidential clients only"
                  autocomplete="new-password"
                  :disabled="createLocked"
                />
                <button type="button" class="ai-eye-btn" :aria-label="createState.showClientSecret ? 'Hide client secret' : 'Show client secret'" :disabled="createLocked" @click="createState.showClientSecret = !createState.showClientSecret">
                  <EyeOff v-if="createState.showClientSecret" :size="15" :stroke-width="1.75" aria-hidden="true" />
                  <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                </button>
              </div>
            </label>
            <label for="ai-adv-resource" class="ai-field">
              <span>Resource identifier (RFC 8707)</span>
              <input id="ai-adv-resource" v-model="createState.resource" class="k-input ai-mono" placeholder="Defaults to server link" autocomplete="off" :disabled="createLocked" />
            </label>
          </div>
        </div>
        </div>
        </div>

        <aside class="ai-workbench__aside" aria-labelledby="ai-connect-aside-heading">
          <template v-if="createScreen === 'link'">
            <div class="k-model-form-row">
              <h2 id="ai-connect-aside-heading" class="k-model-form-heading">How it works</h2>
            </div>
            <ol class="ai-connect-guide">
              <li>Paste the tool’s link, or choose a direct integration on the left.</li>
              <li>We check how the tool signs you in — no manual endpoints needed.</li>
              <li>Choose whether everyone signs in with their own account or shares one workspace connection.</li>
            </ol>
            <p class="k-model-form-hint ai-aside-note">
              Personal sign-ins stay private to each person and never run unattended in the background.
            </p>
          </template>

          <template v-else-if="createScreen === 'oauth-ready' || createScreen === 'oauth-appid' || createScreen === 'token' || createScreen === 'open'">
            <div class="k-model-form-row">
              <h2 id="ai-connect-aside-heading" class="k-model-form-heading">Connection summary</h2>
              <StatusBadge :status="createAsideBadge.label" :tone="createAsideBadge.tone" />
            </div>
            <dl class="ai-summary-dl">
              <div><dt>Tool</dt><dd>{{ detectedToolTitle }}</dd></div>
              <div v-if="detectedHost"><dt>Host</dt><dd>{{ detectedHost }}</dd></div>
              <div><dt>Access</dt><dd>{{ createAsideAccess }}</dd></div>
              <div><dt>Runs in</dt><dd>{{ createAsideRunsIn }}</dd></div>
            </dl>
            <div class="ai-aside-section">
              <h3 class="k-model-form-heading">Next</h3>
              <ol class="ai-connect-guide">
                <li v-if="createScreen === 'oauth-ready'">Click <strong>{{ createPrimaryLabel }}</strong> to finish signing in with {{ detectedToolTitle }}.</li>
                <li v-else-if="createScreen === 'oauth-appid'">Copy the callback link, enter your App ID, and sign in.</li>
                <li v-else-if="createScreen === 'token'">Paste an access token for {{ detectedToolTitle }} and click Connect.</li>
                <li v-else>Click <strong>Connect</strong> to save this tool for agents in your workspace.</li>
                <li>Turn the tool on for any agent in its configuration once connected.</li>
              </ol>
            </div>
            <p
              v-if="(createScreen === 'oauth-ready' || createScreen === 'oauth-appid') && createState.oauthScope === 'user'"
              class="k-model-form-hint ai-aside-note"
            >
              Teammates will see a prompt to sign in with their own {{ detectedToolTitle }} account before using this tool.
            </p>
          </template>

          <template v-else>
            <div class="k-model-form-row">
              <h2 id="ai-connect-aside-heading" class="k-model-form-heading">Setup tips</h2>
              <StatusBadge :status="createAsideBadge.label" :tone="createAsideBadge.tone" />
            </div>
            <dl class="ai-summary-dl">
              <div>
                <dt>Tool</dt>
                <dd>{{ createScreen === 'github' ? 'GitHub' : createScreen === 'websearch' ? (createState.webMode === 'brave' ? 'Brave Search' : 'SearXNG') : 'Custom API' }}</dd>
              </div>
              <div><dt>Access</dt><dd>{{ createAsideAccess }}</dd></div>
              <div><dt>Runs in</dt><dd>{{ createAsideRunsIn }}</dd></div>
            </dl>
            <div class="ai-aside-section">
              <ol class="ai-connect-guide">
                <template v-if="createScreen === 'github'">
                  <li>Create a fine-grained token with access only to the repositories agents should read.</li>
                  <li>Using GitHub Enterprise? Open <strong>Advanced</strong> below to set your server URL.</li>
                </template>
                <template v-else-if="createScreen === 'websearch'">
                  <li v-if="createState.webMode === 'brave'">Brave keys give agents live web search without hosting your own search server.</li>
                  <li v-else>Make sure your SearXNG instance allows JSON search responses (<code>/search?format=json</code>).</li>
                </template>
                <template v-else>
                  <li>Enter the base API URL agents should call and any access token if required.</li>
                  <li>Need custom headers like <code>X-API-Key</code>? Add them under <strong>Advanced</strong>.</li>
                </template>
              </ol>
            </div>
          </template>
        </aside>
      </div>

      <footer class="k-create-actions k-create-actions--split">
        <div class="ai-create-actions__left">
          <button type="button" class="k-btn k-btn--quiet" :disabled="createLocked" @click="createAdvancedOpen = !createAdvancedOpen">
            {{ createAdvancedOpen ? 'Hide advanced' : 'Advanced' }}
          </button>
          <button
            v-if="createScreen === 'oauth-ready' || createScreen === 'oauth-appid'"
            type="button"
            class="k-btn k-btn--quiet"
            :disabled="createLocked"
            @click="submitCreate('save-only')"
          >
            Save without signing in
          </button>
        </div>
        <div class="ai-create-actions__right">
          <button type="button" class="k-btn k-btn--ghost" :disabled="createLocked && !createOAuthWaiting" @click="createOAuthWaiting ? cancelCreateOAuthSignIn() : cancelCreate()">
            {{ createOAuthWaiting ? 'Cancel sign-in' : 'Cancel' }}
          </button>
          <button class="k-btn k-btn--primary" type="submit" :disabled="createLocked">
            <Loader2 v-if="createLocked" :size="14" class="k-spin" aria-hidden="true" />
            {{ createPrimaryLabel }}
          </button>
        </div>
      </footer>
    </form>
  </div>

  <!-- one connection -->
  <div v-else-if="view === 'detail'" class="ai-detail">
    <ResourceBackLink :href="addonHref('tools')" :disabled="editBusy || (oauthActionBusy && !oauthPopupWaiting)" @back="abortActiveOAuth(); emit('navigate', 'tools')">Tool connections</ResourceBackLink>
    <ResourcePage :title="current?.displayName || name || ''" kind="Tool connection" subtitle="Update this connection without exposing its stored credential." :loaded="!!current || notFound" :loading="detail.loading.value" :error="notFound ? null : detail.error.value" :stale="!!current && !!detail.error.value" retryable @retry="detail.reload">
      <template v-if="current && current.displayName" #meta><code>{{ current.name }}</code></template>
      <template v-if="current" #status><StatusBadge :status="statusOf(current).label" :tone="statusOf(current).tone" /></template>
      <template v-if="current" #actions>
        <button type="button" class="k-icon-action ai-danger" :disabled="deleting !== null" :aria-label="`Delete connection ${current.name}`" :title="`Delete connection ${current.name}`" @click="remove(current)"><Loader2 v-if="deleting" class="k-spin" aria-hidden="true" /><Trash2 v-else :stroke-width="1.75" aria-hidden="true" /></button>
      </template>
      <template #body>
        <div v-if="notFound" class="k-card ai-state" role="status">Connection “{{ name }}” was not found in this workspace.</div>
        <div v-else-if="current" class="ai-detail__sections">
          <InlineNotification v-if="actionError" tone="error" :message="actionError" dismissible @dismiss="actionError = null" />
          <InlineNotification v-if="current.ready === false" tone="warning" title="Needs attention" :message="current.message" />

          <!-- OAuth authorization card -->
          <ResourceSectionCard v-if="current.auth?.mode === 'oauth'" eyebrow="Authorization" title="OAuth 2.1 access" :description="current.auth.oauth?.scope === 'workspace' ? 'One OAuth grant shared by workspace members and unattended runs.' : 'Per-user OAuth: each signed-in user connects their own account.'">
            <div class="ai-settings-form">
              <dl class="ai-facts">
                <div><dt>Scope</dt><dd>{{ current.auth.oauth?.scope === 'workspace' ? 'Shared workspace' : 'Per user' }}</dd></div>
                <div>
                  <dt>{{ current.auth.oauth?.scope === 'workspace' ? 'Workspace status' : 'Your status' }}</dt>
                  <dd>
                    <span v-if="oauthStatusLoading && !oauthStatus" class="ai-muted">Checking authorization…</span>
                    <template v-else-if="oauthStatus">
                      <StatusBadge :status="oauthStatus.authorized ? 'Authorized' : oauthStatus.needsReconnect ? 'Not authorized' : 'Signed out'" :tone="oauthStatus.authorized ? 'success' : 'warning'" />
                      <span v-if="oauthStatus.expiresAt" class="ai-hint"> Expires {{ new Date(oauthStatus.expiresAt).toLocaleString() }}</span>
                    </template>
                  </dd>
                </div>
                <div v-if="current.auth.oauth?.scope === 'user' && current.authorizedUsers !== undefined">
                  <dt>Workspace users</dt><dd>{{ current.authorizedUsers }} connected</dd>
                </div>
              </dl>
              <InlineNotification v-if="oauthStatus?.error" tone="warning" :message="oauthStatus.error" />
              <InlineNotification v-else-if="oauthStatus?.message && !oauthStatus.authorized" tone="info" :message="oauthStatus.message" />
              <InlineNotification v-if="oauthActionError" tone="error" :message="oauthActionError" />
              <div class="ai-oauth-actions">
                <button type="button" class="k-btn k-btn--primary" :disabled="oauthActionBusy" @click="startOAuthSignIn">
                  <Loader2 v-if="oauthActionBusy" :size="14" class="k-spin" aria-hidden="true" />
                  <KeyRound v-else :size="14" aria-hidden="true" />
                  {{ oauthStatus?.authorized ? 'Reconnect with OAuth' : 'Sign in with OAuth' }}
                </button>
                <button v-if="oauthPopupWaiting" type="button" class="k-btn k-btn--ghost" @click="cancelDetailOAuthSignIn">Cancel</button>
                <button v-else-if="oauthStatus?.authorized" type="button" class="k-btn k-btn--ghost ai-danger" :disabled="oauthActionBusy" @click="disconnectOAuth">Disconnect</button>
              </div>
            </div>
          </ResourceSectionCard>

          <ResourceSectionCard eyebrow="Configuration" title="Connection settings" description="Change the endpoint or display name, update custom headers, or rotate stored credentials.">
            <form class="ai-settings-form" novalidate :aria-busy="editBusy" @submit.prevent="saveEdit">
              <dl class="ai-facts">
                <div><dt>Type</dt><dd>{{ connDef(current.type)?.label ?? current.type }}</dd></div>
                <div><dt>Authentication</dt><dd>{{ authSummary(current) }}</dd></div>
                <div><dt>Secret</dt><dd><template v-if="current.secretName"><code>{{ current.secretName }}</code><template v-if="current.secretKey"> · entry <code>{{ current.secretKey }}</code></template></template><template v-else>None</template></dd></div>
              </dl>
              <label class="ai-field"><span>Display name</span><input v-model="editValues.displayName" class="k-input" :placeholder="current.name" :disabled="editBusy" /></label>
              <label class="ai-field"><span>{{ urlLabel }}{{ current.type === 'mcp' || current.type === 'http' ? ' *' : '' }}</span><input v-model="editValues.url" class="k-input ai-mono" type="url" :disabled="editBusy" /></label>
              <label v-if="current.auth?.mode === 'bearer'" class="ai-field">
                <span>New {{ current.type === 'websearch' ? 'API key' : current.type === 'github' ? 'access token' : 'bearer token' }}</span>
                <div class="ai-password-wrap">
                  <input v-model="editValues.token" class="k-input k-input--eye" :class="{ 'ai-mono': editShowToken }" :type="editShowToken ? 'text' : 'password'" placeholder="leave blank to keep the current one" autocomplete="new-password" :disabled="editBusy" aria-describedby="ai-conn-edit-secret-hint" />
                  <button type="button" class="ai-eye-btn" :aria-label="editShowToken ? 'Hide token' : 'Show token'" :disabled="editBusy" @click="editShowToken = !editShowToken">
                    <EyeOff v-if="editShowToken" :size="15" :stroke-width="1.75" aria-hidden="true" />
                    <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </div>
                <span id="ai-conn-edit-secret-hint" class="ai-hint">Only set this to rotate the credential.</span>
              </label>
              <template v-if="current.auth?.mode === 'oauth'">
                <label class="ai-field"><span>OAuth Client ID</span><input v-model="editValues.clientID" class="k-input ai-mono" placeholder="OAuth client identifier" autocomplete="off" :disabled="editBusy" /></label>
                <label class="ai-field">
                  <span>New OAuth Client secret</span>
                  <div class="ai-password-wrap">
                    <input v-model="editValues.clientSecret" class="k-input k-input--eye" :class="{ 'ai-mono': editShowClientSecret }" :type="editShowClientSecret ? 'text' : 'password'" placeholder="leave blank to keep existing" autocomplete="new-password" :disabled="editBusy" />
                    <button type="button" class="ai-eye-btn" :aria-label="editShowClientSecret ? 'Hide client secret' : 'Show client secret'" :disabled="editBusy" @click="editShowClientSecret = !editShowClientSecret">
                      <EyeOff v-if="editShowClientSecret" :size="15" :stroke-width="1.75" aria-hidden="true" />
                      <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                    </button>
                  </div>
                </label>
              </template>
              <fieldset v-if="current.type === 'mcp' || current.type === 'http'" class="ai-fieldset">
                <legend>Custom headers</legend>
                <div v-if="editHeaders.length" class="ai-headers-list">
                  <div v-for="row in editHeaders" :key="row.id" class="ai-header-row">
                    <input v-model="row.name" class="k-input ai-mono" placeholder="Header name" aria-label="Header name" :disabled="editBusy" />
                    <input v-model="row.value" class="k-input" :class="{ 'ai-mono': !row.secret }" :type="row.secret ? 'password' : 'text'" :placeholder="row.secret && row.existingSecretKey ? 'Stored in Secret — blank keeps current' : 'Header value'" aria-label="Header value" autocomplete="off" :disabled="editBusy" />
                    <label class="ai-header-secret"><input v-model="row.secret" class="k-checkbox" type="checkbox" :disabled="editBusy" /> Secret</label>
                    <button type="button" class="k-icon-action ai-danger" aria-label="Remove header" title="Remove header" :disabled="editBusy" @click="removeHeaderRow(editHeaders, row.id)"><Trash2 :size="14" aria-hidden="true" /></button>
                  </div>
                </div>
                <div class="ai-self-start">
                  <button type="button" class="k-btn k-btn--ghost" :disabled="editBusy" @click="addHeaderRow(editHeaders)"><Plus :size="14" aria-hidden="true" /> Add header</button>
                </div>
              </fieldset>
              <InlineNotification v-if="editError" tone="error" :message="editError" />
              <div class="ai-form-actions"><button class="k-btn k-btn--primary" type="submit" :disabled="editBusy || !editChanged"><Loader2 v-if="editBusy" :size="14" class="k-spin" aria-hidden="true" /><Check v-else :size="14" aria-hidden="true" /> {{ editBusy ? 'Saving…' : 'Save changes' }}</button></div>
            </form>
          </ResourceSectionCard>
          <AccessSection resource="toolconnections" :name="current.name" :label="current.displayName || current.name" />
          <ResourceSectionCard eyebrow="Diagnostics" title="Health" description="Whether the connection is complete as written and its Secret holds the credential. The source itself is not called.">
            <ConditionsPanel :conditions="current.conditions" :generation="current.generation" :observed-generation="current.observedGeneration" :show-title="false" empty-text="The add-on has not checked this connection yet." />
          </ResourceSectionCard>
        </div>
      </template>
    </ResourcePage>
  </div>

  <!-- the list -->
  <ResourcePage v-else title="Tool connections" variant="collection" subtitle="Connections give agents and apps reusable access to external tools.">
    <template v-if="!showFirstRun" #actions>
      <a class="k-btn k-btn--primary" :href="addonHref('create/tool')" @click="follow($event, 'create/tool')"><Plus :stroke-width="1.75" aria-hidden="true" /> New connection</a>
    </template>
    <InlineNotification v-if="actionError" tone="error" :message="actionError" dismissible @dismiss="actionError = null" />
    <FirstRunGuide v-if="showFirstRun" title="Connect tools" description="Add reusable access to an MCP server, an HTTP API, GitHub or web search once, then grant it to agents and apps." :steps="[]">
      <template #icon><Plug :stroke-width="1.75" aria-hidden="true" /></template>
      <template #actions><a class="k-btn k-btn--primary" :href="addonHref('create/tool')" @click="follow($event, 'create/tool')">Create connection <ArrowRight :stroke-width="1.75" aria-hidden="true" /></a></template>
    </FirstRunGuide>
    <ResourceTable v-else :columns="[{ key: 'name', label: 'Name', primary: true }, { key: 'type', label: 'Type' }, { key: 'endpoint', label: 'Endpoint' }, { key: 'credential', label: 'Auth' }, { key: 'status', label: 'Readiness' }, { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' }]"
      :rows="rows" row-key="id" aria-label="Tool connections" :loaded="connections.loaded.value" :loading="connections.loading.value" :error="connections.error.value" :stale="connections.loaded.value && !!connections.error.value" retryable searchable search-placeholder="Search connections…" :search-keys="['name', 'type', 'endpoint']" :filters="[{ key: 'type', label: 'Type', allLabel: 'All types' }]" paginated :interactive="false" @retry="connections.reload">
      <template #name="{ row }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="addonHref(`tools/${encodeURIComponent(String(row.id))}`)" :title="String(row.id)" @click="follow($event, `tools/${encodeURIComponent(String(row.id))}`)">{{ row.name }}</a>
        <code v-if="asConn(row).displayName" class="ai-resource-id">{{ row.id }}</code>
      </template>
      <template #type="{ row }"><span class="k-badge k-badge--muted k-badge--label"><component :is="GLYPHS[asConn(row).type] ?? Plug" :size="12" :stroke-width="1.75" aria-hidden="true" /> {{ row.type }}</span></template>
      <template #endpoint="{ row }"><span class="ai-endpoint" :title="String(row.endpoint)">{{ row.endpoint || '—' }}</span></template>
      <template #status="{ row }"><StatusBadge :status="String(row.status)" :tone="statusOf(asConn(row)).tone" :title="asConn(row).message || ''" /></template>
      <template #actions="{ row }">
        <ResourceTableEditButton :label="`Edit connection ${row.id}`" :disabled="deleting !== null" @click="emit('navigate', `tools/${encodeURIComponent(String(row.id))}`)" />
        <ResourceTableDeleteButton :label="`Delete connection ${row.id}`" :busy="deleting === row.id" :disabled="deleting !== null" @click="remove(asConn(row))" />
      </template>
    </ResourceTable>
  </ResourcePage>
</template>
