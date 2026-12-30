<!--
  Chromeless public viewer host for /s/<addon>/<token>.
  Loads only core add-ons from the console's own origin and mounts the
  add-on element with a strictly scoped publicShare context (no user
  session, no workspace credentials, GET-only /addons/<addon>/* fetch).
-->
<script lang="ts">
const failedRedirectTargets = new Set<string>()
function markRedirectFailed(key: string): void {
  if (failedRedirectTargets.size >= 64) {
    const oldest = failedRedirectTargets.values().next().value
    if (oldest !== undefined) failedRedirectTargets.delete(oldest)
  }
  failedRedirectTargets.add(key)
}
</script>
<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { isNavigationFailure, NavigationFailureType, useRoute, useRouter } from 'vue-router'
import { Loader2, Unlink } from 'lucide-vue-next'
import AuthShell from '@/components/AuthShell.vue'
import StatusEmblem from '@/components/StatusEmblem.vue'
import type { AddonContext, PublicShareViewerAuth } from '@/addons/addonContext'
import { coreAddonScript, isOrganizationAddon, loadAddonScript, setAddonsRelease } from '@/addons/addonScript'
import { createPublicAddonFetch } from '@/addons/publicAddonFetch'
import { buildPublicShareAuthUrls, resolveMemberShareTarget } from '@/addons/publicShareResolve'
import { loadConsoleConfig } from '@/lib/api'
import { setApiOrigin } from '@/lib/apiOrigin'
import { useAuthStore } from '@/stores/auth'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const theme = useThemeStore()

const addonName = computed(() => String(route.params.addon ?? '').trim())
const shareToken = computed(() => String(route.params.token ?? '').trim())
const basePath = computed(() => `/s/${encodeURIComponent(addonName.value)}/${encodeURIComponent(shareToken.value)}`)

const mountRef = ref<HTMLElement | null>(null)
const loading = ref(true)
const errorMessage = ref('')
const canRetry = ref(false)
const configuredSignupUrl = ref<string | undefined>(undefined)
const forceSwitch = ref(false)
const viewerAuth = ref<PublicShareViewerAuth>({
  signedIn: false,
  ...buildPublicShareAuthUrls(route.fullPath || '/'),
})
const loginRecoveryUrl = computed(() => buildPublicShareAuthUrls(route.fullPath || '/', configuredSignupUrl.value, { forceSwitch: forceSwitch.value }).loginUrl)

let element: AddonElement | null = null
let activeAbort: AbortController | null = null
let resolveAbort: AbortController | null = null
let mountSeq = 0

function currentSuffix(): string {
  const full = route.fullPath || ''
  const queryIdx = full.indexOf('?')
  const hashIdx = full.indexOf('#')
  const start = queryIdx >= 0 && hashIdx >= 0 ? Math.min(queryIdx, hashIdx) : Math.max(queryIdx, hashIdx)
  return start >= 0 ? full.slice(start) : ''
}

function buildContext(abort: AbortController): AddonContext {
  const addon = addonName.value
  const token = shareToken.value
  const endpointBase = `/addons/${encodeURIComponent(addon)}`
  return {
    addon,
    user: null,
    cluster: '',
    orgUUID: '',
    workspaceUUID: '',
    theme: theme.resolved,
    setTheme: (next: 'light' | 'dark') => {
      theme.setMode(next)
    },
    basePath: basePath.value,
    subPath: currentSuffix(),
    fetch: createPublicAddonFetch({
      addon,
      token,
      ended: abort.signal,
    }),
    navigate: (nextSubPath: string, options?: { replace?: boolean }) => {
      const cleaned = String(nextSubPath ?? '').trim()
      const suffix = cleaned.startsWith('?') || cleaned.startsWith('#') ? cleaned : ''
      const target = `${basePath.value}${suffix}`
      if (options?.replace) void router.replace(target)
      else void router.push(target)
    },
    openTerminal: () => {},
    downloadKubeconfig: () => Promise.reject(new Error('Kubeconfig download is unavailable on public links')),
    publicShare: {
      token,
      endpointBase,
      viewer: {
        ...viewerAuth.value,
        ...buildPublicShareAuthUrls(route.fullPath || '/', configuredSignupUrl.value, { forceSwitch: forceSwitch.value }),
      },
    },
  }
}

function teardown(): void {
  if (resolveAbort) {
    resolveAbort.abort()
    resolveAbort = null
  }
  if (activeAbort) {
    activeAbort.abort()
    activeAbort = null
  }
  if (element) {
    element.railgridContext = null
    element.remove()
    element = null
  }
}

async function mountViewer(): Promise<void> {
  const seq = ++mountSeq
  teardown()
  errorMessage.value = ''
  canRetry.value = false
  forceSwitch.value = false

  const addon = addonName.value
  const token = shareToken.value
  if (!addon || !token || isOrganizationAddon(addon)) {
    loading.value = false
    errorMessage.value = 'This public link is not available.'
    return
  }

  loading.value = true
  try {
    const cfg = await loadConsoleConfig()
    if (seq !== mountSeq) return
    if (typeof cfg.release === 'string' && cfg.release.trim()) {
      setAddonsRelease(cfg.release.trim())
    }
    if (cfg.apiUrl !== undefined) {
      setApiOrigin(cfg.apiUrl)
    }
    configuredSignupUrl.value = cfg.signupUrl

    const resolverController = new AbortController()
    resolveAbort = resolverController
    const resolved = await resolveMemberShareTarget({
      addon,
      token,
      suffix: currentSuffix(),
      signal: resolverController.signal,
      consoleConfig: cfg,
    })
    if (resolveAbort === resolverController) resolveAbort = null
    if (seq !== mountSeq) return

    auth.syncFromStorage()
    if (!auth.token) {
      resolved.viewer.signedIn = false
    }
    forceSwitch.value = Boolean(resolved.viewer.forceSwitch)

    if (resolved.redirectPath) {
      await auth.detectAuthMode()
      if (seq !== mountSeq) return
      if (!auth.token) {
        resolved.viewer.signedIn = false
        forceSwitch.value = true
      } else {
        const redirectKey = `${addon}:${token}:${resolved.redirectPath}`
        if (!failedRedirectTargets.has(redirectKey)) {
          let redirectFailed = false
          try {
            const failure = await router.replace(resolved.redirectPath)
            if (!failure || isNavigationFailure(failure, NavigationFailureType.cancelled) || router.currentRoute.value.name !== 'public-addon-share') {
              failedRedirectTargets.delete(redirectKey)
              return
            }
            redirectFailed = true
          } catch {
            redirectFailed = true
          }
          if (redirectFailed) {
            markRedirectFailed(redirectKey)
          }
          if (seq !== mountSeq) return
          if (!auth.token) {
            resolved.viewer.signedIn = false
            forceSwitch.value = true
          }
        }
      }
    }

    viewerAuth.value = {
      signedIn: resolved.viewer.signedIn,
      ...(resolved.viewer.signedIn
        ? { displayName: resolved.viewer.displayName, email: resolved.viewer.email }
        : {}),
      ...buildPublicShareAuthUrls(route.fullPath || '/', configuredSignupUrl.value, { forceSwitch: forceSwitch.value }),
    }

    const script = coreAddonScript(addon)
    await loadAddonScript(script)
    if (seq !== mountSeq) return
    const host = mountRef.value
    if (!host) return

    const abort = new AbortController()
    activeAbort = abort
    const el = document.createElement(script.tag) as AddonElement
    el.style.display = 'block'
    el.style.width = '100%'
    el.railgridContext = buildContext(abort)
    host.appendChild(el)
    element = el
    loading.value = false
  } catch {
    if (seq !== mountSeq) return
    loading.value = false
    canRetry.value = true
    errorMessage.value = 'This public link could not be loaded.'
  }
}

watch([addonName, shareToken], () => {
  void mountViewer()
})

watch([() => theme.resolved, () => route.fullPath], () => {
  viewerAuth.value = {
    ...viewerAuth.value,
    ...buildPublicShareAuthUrls(route.fullPath || '/', configuredSignupUrl.value, { forceSwitch: forceSwitch.value }),
  }
  if (element && activeAbort) {
    element.railgridContext = buildContext(activeAbort)
  }
})

onMounted(() => {
  void mountViewer()
})

onBeforeUnmount(() => {
  mountSeq++
  teardown()
})
</script>

<template>
  <div class="public-share-shell">
    <div v-if="loading" class="public-share-state" role="status" aria-live="polite">
      <Loader2 class="k-spin" :size="20" :stroke-width="2" aria-hidden="true" />
      <span>Loading shared view…</span>
    </div>
    <AuthShell v-else-if="errorMessage">
      <div role="alert">
        <StatusEmblem>
          <Unlink class="size-[22px]" :stroke-width="1.75" />
        </StatusEmblem>
        <h1 class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">Link unavailable</h1>
        <p class="mt-2 text-sm/5 text-balance text-text-secondary">{{ errorMessage }}</p>
        <div class="mt-6 flex flex-col gap-2.5">
          <button v-if="canRetry" type="button" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold" @click="mountViewer()">Try again</button>
          <a
            :href="loginRecoveryUrl"
            class="k-btn min-h-11 w-full text-sm"
            :class="canRetry ? 'k-btn--ghost font-medium' : 'k-btn--primary font-semibold'"
          >
            Workspace member? Sign in
          </a>
        </div>
      </div>
    </AuthShell>
    <div v-show="!loading && !errorMessage" ref="mountRef" class="public-share-mount" />
  </div>
</template>

<style scoped>
.public-share-shell {
  min-height: 100vh;
  min-height: 100dvh;
  width: 100%;
  background: var(--color-surface-base, #0a0b12);
  color: var(--color-text-primary, #e9e9f2);
}
.public-share-mount {
  min-height: 100vh;
  min-height: 100dvh;
  width: 100%;
}
.public-share-mount :deep(> *) {
  min-height: 100vh;
  min-height: 100dvh;
}
.public-share-state {
  position: fixed;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 24px;
  font-size: 14px;
  color: var(--color-text-secondary, #a7a9c2);
}
</style>
