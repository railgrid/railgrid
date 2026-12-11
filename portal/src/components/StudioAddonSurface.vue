<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Loader2 } from 'lucide-vue-next'
import type { AddonContext, AddonTarget } from '@/addons/addonContext'
import { createAddonFetch } from '@/addons/addonFetch'
import { pointKubeconfigAt, withToken, workspaceSubPath } from '@/addons/addonKubeconfig'
import { resolveAddonTarget } from '@/addons/addonNavigation'
import { resourceRouteCatalog } from '@/addons/addonResourceRoutes'
import { coreAddonScript, loadAddonScript } from '@/addons/addonScript'
import { chatHandoffKey, takeChatHandoff, takeChatHandoffPayload } from '@/addons/chatHandoff'
import { authFetch } from '@/auth/session'
import { loadAuth } from '@/auth/token'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { kubeconfigURL, statusMessage } from '@/lib/tenancyApi'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useAddonsStore } from '@/stores/addons'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { useTerminalSessionsStore } from '@/stores/terminalSessions'
import { useThemeStore } from '@/stores/theme'

type AddonElement = HTMLElement & { railgridContext: AddonContext | null }

const props = defineProps<{
  addonName: 'apps' | 'agents'
  subPath: string
  remountKey?: number
  missingTitle?: string
  missingMessage?: string
}>()

const emit = defineEmits<{
  (e: 'navigate', subPath: string, replace: boolean): void
  (e: 'fullBleed', value: boolean): void
}>()

const router = useRouter()
const auth = useAuthStore()
const tenant = useTenantStore()
const theme = useThemeStore()
const addons = useAddonsStore()
const terminals = useTerminalSessionsStore()
const { scopePath } = useScopedNavigation()

const workspace = computed(() => tenant.activeWorkspace)
const cluster = computed(() => workspace.value?.clusterName ?? '')
const addon = computed(() => addons.withPages.find(row => row.name === props.addonName) ?? null)
const catalogReady = computed(() =>
  addons.loaded && !!tenant.orgUUID && !!workspace.value && addons.scope === `${tenant.orgUUID}:${workspace.value.uuid}`,
)
const userKey = computed(() => auth.user?.userId || auth.user?.email || '')

const mount = ref<HTMLElement | null>(null)
const loading = ref(false)
const failure = ref('')
const attached = ref(false)

let element: AddonElement | null = null
let mountedAddon: string | null = null
let mountedCluster = ''
let mountedRemountKey: number | undefined
let epoch = 0
let ended = new AbortController()

function detach(): void {
  epoch++
  ended.abort(new DOMException('The Studio surface changed', 'AbortError'))
  ended = new AbortController()
  attached.value = false
  mountedAddon = null
  mountedCluster = ''
  mountedRemountKey = undefined
  emit('fullBleed', false)
  if (element) {
    element.railgridContext = null
    element.remove()
    element = null
  }
}

async function downloadKubeconfig(org: string, workspaceUUID: string, clusterName: string, target: { path: string; name: string }) {
  const subPath = workspaceSubPath(target.path)
  if (!subPath || !/^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/.test(target.name)) {
    throw new Error('The add-on asked for a kubeconfig the portal cannot write.')
  }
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

function resolveTarget(target: AddonTarget) {
  const resolved = resolveAddonTarget(target, name => addons.withPages.some(row => row.name === name))
  if (!resolved) return null
  return { path: scopePath(resolved.path), query: resolved.query, hash: resolved.hash }
}

function context(current: number): AddonContext {
  const base = scopePath('/studio')
  const signal = ended.signal
  const org = tenant.orgUUID ?? ''
  const workspaceUUID = workspace.value?.uuid ?? ''
  const clusterName = cluster.value
  const targetAddon = props.addonName
  return {
    addon: targetAddon,
    user: auth.user ? { id: auth.user.userId, email: auth.user.email } : null,
    cluster: clusterName,
    orgUUID: org,
    workspaceUUID,
    theme: theme.resolved,
    basePath: router.resolve(base).href,
    subPath: props.subPath,
    fetch: createAddonFetch({
      addon: targetAddon,
      organization: '',
      cluster: clusterName,
      getToken: () => auth.getValidToken(),
      isCurrent: () => current === epoch,
      ended: signal,
    }),
    navigate: (to, options) => {
      if (current !== epoch) return
      emit('navigate', to ? to.replace(/^\/+/, '') : '', Boolean(options?.replace))
    },
    openTerminal: session => {
      const subPath = workspaceSubPath(session.path)
      if (current !== epoch || !subPath) return
      terminals.openSession({ path: `/clusters/${encodeURIComponent(clusterName)}/${subPath}`, displayName: session.title })
    },
    downloadKubeconfig: async target => {
      if (current !== epoch) throw new DOMException('The Studio surface changed', 'AbortError')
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
    takeChatHandoff: agent => (current === epoch && targetAddon === 'agents'
      ? takeChatHandoff(chatHandoffKey(clusterName, userKey.value, agent))
      : undefined),
    takeChatHandoffPayload: agent => (current === epoch && targetAddon === 'agents'
      ? takeChatHandoffPayload(chatHandoffKey(clusterName, userKey.value, agent))
      : undefined),
    assistantAvailable: false,
    setFullBleed: value => {
      if (current !== epoch) return
      emit('fullBleed', Boolean(value))
    },
  }
}

async function attach(): Promise<void> {
  if (!addon.value || !cluster.value || !mount.value) {
    detach()
    failure.value = ''
    return
  }
  if (
    element &&
    mountedAddon === props.addonName &&
    mountedCluster === cluster.value &&
    mountedRemountKey === props.remountKey
  ) {
    element.railgridContext = {
      ...context(epoch),
      fetch: element.railgridContext?.fetch ?? context(epoch).fetch,
    }
    return
  }

  detach()
  failure.value = ''
  const current = epoch
  const targetAddon = props.addonName
  const targetCluster = cluster.value
  const targetRemountKey = props.remountKey
  loading.value = true
  try {
    const script = coreAddonScript(targetAddon)
    await loadAddonScript(script)
    if (current !== epoch || !mount.value) return
    element = document.createElement(script.tag) as AddonElement
    mountedAddon = targetAddon
    mountedCluster = targetCluster
    mountedRemountKey = targetRemountKey
    element.railgridContext = context(current)
    mount.value.appendChild(element)
    attached.value = true
  } catch (e) {
    if (current !== epoch) return
    failure.value = e instanceof Error ? e.message : `Could not open ${targetAddon}.`
  } finally {
    if (current === epoch) loading.value = false
  }
}

watch([() => props.addonName, cluster, () => addon.value?.name, () => props.remountKey, mount], () => void attach(), { immediate: true, flush: 'post' })

watch([() => props.subPath, () => theme.resolved, () => addons.withPages], () => {
  if (element?.railgridContext && mountedAddon === props.addonName && mountedCluster === cluster.value) {
    element.railgridContext = {
      ...element.railgridContext,
      subPath: props.subPath,
      theme: theme.resolved,
    }
  }
})

onBeforeUnmount(() => {
  detach()
})
</script>

<template>
  <div class="flex h-full min-h-0 min-w-0 flex-1 flex-col">
    <div v-if="!catalogReady && !addons.error" class="flex items-center gap-2 p-6 text-xs text-text-muted" role="status">
      <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
      Loading workspace capabilities…
    </div>
    <InlineNotification
      v-else-if="addons.error"
      class="m-4"
      tone="error"
      title="Could not load workspace add-ons"
      :message="addons.error"
      action-label="Retry"
      :action-busy="addons.loading"
      @action="tenant.orgUUID && workspace && addons.load(tenant.orgUUID, workspace.uuid)"
    />
    <div v-else-if="!addon" class="m-6 rounded-[6px] border border-dashed border-border-default bg-surface-raised p-8 text-center">
      <h2 class="text-sm font-semibold text-text-primary">
        {{ missingTitle || (addonName === 'apps' ? 'App building requires the Apps, Code, and Infrastructure capabilities' : 'Agents capability is not enabled') }}
      </h2>
      <p class="mx-auto mt-1.5 max-w-md text-xs text-text-secondary">
        {{ missingMessage || (addonName === 'apps'
          ? 'Core workspace chat and agents run without them. Bind Apps (along with Code and Infrastructure) in Add-ons to unlock live Preview, Code, History, and Publishing.'
          : 'Bind the Agents add-on in this workspace to unlock chat, schedules, webhooks, and toolsets.') }}
      </p>
      <router-link :to="scopePath('/addons')" class="k-btn k-btn--primary mt-4 inline-flex text-xs">
        Open Add-ons Catalog
      </router-link>
    </div>
    <InlineNotification
      v-else-if="failure"
      class="m-4"
      tone="error"
      :title="`Could not load ${addon.displayName}`"
      :message="failure"
      action-label="Retry"
      :action-busy="loading"
      @action="attach"
    />
    <div v-else-if="loading" class="flex items-center gap-2 p-6 text-xs text-text-muted" role="status">
      <Loader2 class="h-4 w-4 animate-spin motion-reduce:animate-none" aria-hidden="true" />
      Opening {{ addon.displayName }}…
    </div>
    <div ref="mount" class="flex h-full min-h-0 min-w-0 flex-1 flex-col" />
  </div>
</template>
