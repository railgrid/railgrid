<!--
  One edge: where it stands, how to reach it, and what it reports.

  Reaching it is the console's to do, as the signed-in user: the terminal for
  a Linux host or a Mac and the kubeconfig for a Kubernetes cluster are both asked of
  the console (ctx.openTerminal, ctx.downloadKubeconfig), pointed at a verb of
  this edge. The page never holds the user's token.
-->
<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { AlertTriangle, Asterisk, Boxes, Cable, Check, ChevronDown, ChevronUp, Cloud, Code2, Copy, Cpu, Download, Globe2, Loader2, Plug, RefreshCw, TerminalSquare, Triangle } from 'lucide-vue-next'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceStatCards, { type ResourceStatCard } from '@portal/portalkit/ResourceStatCards.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { useClipboardFeedback } from '@portal/portalkit/useClipboardFeedback'
import { deleteEdge, edgeWatch, getEdge, isStale, patchEdge } from './api'
import { MASKED, agentCommand, agentCredential, helmCommand, verbPath } from './config'
import { href } from './links'
import { EDGE_DELETE_MESSAGE, KINDS, KIND_ICONS, edgeStatus, isServer, offersSSH, statusTone, type EdgeKind, type EdgesContext, type HarnessPermissionMode, type HarnessStatus } from './types'
import { usePolled } from './useEdges'
import { toYaml } from './yaml'

const props = defineProps<{ ctx: EdgesContext; kind: EdgeKind; name: string }>()

const read = usePolled(() => getEdge(props.ctx, props.kind, props.name), edge => !!edge && edge.connected && !edge.deleting, () => edgeWatch(props.ctx, props.kind, props.name))
const edge = computed(() => read.value.value ?? null)
const gone = computed(() => read.loaded.value && edge.value === null)
const info = computed(() => KINDS[props.kind])
const refreshing = computed(() => read.loading.value && read.foreground.value)
const error = computed(() => (gone.value ? 'This edge is no longer available.' : read.error.value || null))

const deleting = ref(false)
const deleteError = ref('')
// Until the first read has answered, the edge is being loaded, not missing.
const status = computed(() => edgeStatus(edge.value, !read.loaded.value || read.loading.value))
const tone = computed(() => statusTone(deleting.value ? 'deleting' : status.value))

async function remove() {
  const current = edge.value
  if (!current || deleting.value) return
  const label = `${info.value.label} edge`
  if (!(await confirmDialog({ title: `Delete ${label} "${props.name}"?`, message: EDGE_DELETE_MESSAGE, danger: true, confirmLabel: 'Delete' }))) return
  if (deleting.value || edge.value?.uid !== current.uid) return
  deleting.value = true
  try {
    await deleteEdge(props.ctx, props.kind, props.name)
    deleteError.value = ''
    toast('info', `${label} deletion requested for ${props.name}.`)
    props.ctx.navigate('', { replace: true })
  } catch (e) {
    if (!isStale(e)) deleteError.value = e instanceof Error ? e.message : 'Delete failed'
    deleting.value = false
  }
}

const actions = computed<ActionMenuItem[]>(() => [{
  id: 'delete',
  label: deleting.value ? `Deleting ${info.value.label} edge…` : `Delete ${info.value.label} edge`,
  tone: 'danger',
  disabled: !edge.value || refreshing.value || deleting.value,
  busy: deleting.value,
}])

// ─── Reaching the edge ───────────────────────────────────────────────
// shell says a terminal can be opened: a connected Linux host, or a
// connected Mac whose Remote Login is on.
const shell = computed(() => !!edge.value?.connected && offersSSH(edge.value))
function openTerminal() {
  props.ctx.openTerminal({ path: verbPath(info.value.resource, props.name, 'ssh'), title: props.name })
}

const permissionMode = computed<HarnessPermissionMode>(() =>
  edge.value?.object.spec?.harness?.permissionMode === 'bypassPermissions' ? 'bypassPermissions' : 'acceptEdits',
)
const showHarnessPermissions = computed(() =>
  isServer(props.kind) && !!edge.value && edge.value.object.spec?.harness?.mode !== 'none',
)
const permissionBusy = ref(false)
const permissionError = ref('')
async function setPermissionMode(next: HarnessPermissionMode) {
  const current = edge.value
  if (!current || deleting.value || permissionBusy.value || permissionMode.value === next) return
  if (next === 'bypassPermissions') {
    const confirmed = await confirmDialog({
      title: 'Allow auto-approved tool calls on this edge?',
      message: 'Agents in Auto mode on this machine will run shell commands and other tools without asking for approval (agents in Ask or Suggest mode still prompt). Only enable this on machines you treat as a sandbox. Running harness runners will restart to apply the change.',
      danger: true,
      confirmLabel: 'Allow auto-approve',
    })
    if (!confirmed || deleting.value || permissionBusy.value || edge.value?.uid !== current.uid) return
  }
  permissionBusy.value = true
  permissionError.value = ''
  try {
    await patchEdge(props.ctx, props.kind, props.name, {
      spec: {
        harness: {
          permissionMode: next,
        },
      },
    })
    toast(
      'info',
      next === 'bypassPermissions'
        ? 'Harness auto-approve ceiling enabled on this edge. Runners will restart.'
        : 'Harness approvals restored to default (acceptEdits) on this edge.',
    )
    await read.refresh()
  } catch (e) {
    if (!isStale(e)) permissionError.value = e instanceof Error ? e.message : 'Could not update harness permission mode.'
  } finally {
    permissionBusy.value = false
  }
}

const HOST_AUTH_HARNESSES = [
  { name: 'claude', label: 'Claude Code', icon: Asterisk },
  { name: 'codex', label: 'Codex', icon: Code2 },
  { name: 'antigravity', label: 'Antigravity', icon: Triangle },
] as const
const harnessClipboard = useClipboardFeedback(() => edge.value?.uid)
const revokeOpen = ref<Record<string, boolean>>({})
watch(() => edge.value?.uid, () => { revokeOpen.value = {} })
const hostAuthHarnesses = computed(() => {
  const harnessSpec = edge.value?.object.spec?.harness
  const mode = harnessSpec?.mode
  const explicitEnabled = harnessSpec?.enabled ?? []
  return HOST_AUTH_HARNESSES.map(entry => {
    const status = edge.value?.object.status?.harnesses?.find(h => h.name === entry.name)
    const enabled = (harnessSpec?.hostAuthHarnesses ?? []).includes(entry.name)
    const state = !enabled ? 'disabled' : status?.hostAuth === 'ready' ? 'ready' : 'login_required'
    const runnerState = status?.ready ? 'ready' : status?.detected || status?.enabled ? 'not_ready' : 'absent'
    const runnerLabel = runnerState === 'ready' ? 'Runner ready' : runnerState === 'not_ready' ? 'Runner not ready' : 'Not installed'
    const allowedByMode = mode === 'none'
      ? false
      : mode === 'explicit'
        ? explicitEnabled.includes(entry.name)
        : true
    const show = isServer(props.kind) && !!edge.value && (enabled || (allowedByMode && (!!status?.detected || !!status?.enabled)))
    return {
      ...entry,
      status,
      enabled,
      state,
      runnerState,
      runnerLabel,
      version: status?.version ?? '',
      reason: runnerState !== 'ready' ? (status?.reasons?.[0] ?? '') : '',
      show,
    }
  }).filter(entry => entry.show)
})
const harnessSummary = computed(() => {
  const list = hostAuthHarnesses.value
  if (!list.length) return ''
  const needsLogin = list.filter(h => h.state === 'login_required').length
  if (needsLogin > 0) {
    const signedIn = list.filter(h => h.state === 'ready').length
    return `${signedIn} signed in · ${needsLogin} awaiting login`
  }
  const ready = list.filter(h => h.runnerState === 'ready').length
  return `${ready} of ${list.length} ready`
})
const hostAuthBusy = ref<Record<string, boolean>>({})
const anyHostAuthBusy = computed(() => Object.values(hostAuthBusy.value).some(Boolean))
const hostAuthError = ref('')
async function copyHarnessCommand(field: string, command: string, label: string) {
  await harnessClipboard.copy(command, field, `Could not copy the ${label}. Select the command and copy it by hand.`)
}
function toggleRevoke(harnessName: string) {
  revokeOpen.value = { ...revokeOpen.value, [harnessName]: !revokeOpen.value[harnessName] }
}
async function toggleHostAuth(harnessName: string, label: string) {
  const current = edge.value
  if (!current || deleting.value || anyHostAuthBusy.value) return
  hostAuthBusy.value = { ...hostAuthBusy.value, [harnessName]: true }
  hostAuthError.value = ''
  const existing = current.object.spec?.harness?.hostAuthHarnesses ?? []
  const enabling = !existing.includes(harnessName)
  const next = enabling ? [...existing, harnessName] : existing.filter(name => name !== harnessName)
  if (!enabling && revokeOpen.value[harnessName]) {
    const updated = { ...revokeOpen.value }
    delete updated[harnessName]
    revokeOpen.value = updated
  }
  try {
    await patchEdge(props.ctx, props.kind, props.name, {
      spec: {
        harness: {
          hostAuthHarnesses: next.length ? next : null,
        },
      },
    })
    toast('info', enabling ? `${label} host login enabled on this edge.` : `${label} host login disabled on this edge.`)
    await read.refresh()
  } catch (e) {
    if (!isStale(e)) hostAuthError.value = e instanceof Error ? e.message : `Could not update ${label} host login setting.`
  } finally {
    hostAuthBusy.value = { ...hostAuthBusy.value, [harnessName]: false }
  }
}

const kubeconfigBusy = ref(false)
const kubeconfigError = ref('')
const kubeconfigFile = computed(() => `${props.name}.kubeconfig`)
async function downloadKubeconfig() {
  if (kubeconfigBusy.value) return
  kubeconfigBusy.value = true
  kubeconfigError.value = ''
  try {
    await props.ctx.downloadKubeconfig({ path: verbPath(info.value.resource, props.name, 'k8s'), name: props.name })
    toast('ok', `Kubeconfig downloaded. Use it with: kubectl --kubeconfig ${kubeconfigFile.value} get nodes`)
  } catch (e) {
    if (!isStale(e)) kubeconfigError.value = e instanceof Error ? e.message : 'Could not write the kubeconfig.'
  } finally {
    kubeconfigBusy.value = false
  }
}

// The agent credential is read only when the person opens the command, and
// forgotten when they close it or leave the edge.
const installOpen = ref(false)
const installLoading = ref(false)
const k8sInstallMethod = ref<'helm' | 'binary'>('helm')
const credential = ref('')
const release = ref('')
const credentialError = ref('')
let credentialReq = 0

function resetInstallCommand() {
  credentialReq++
  installOpen.value = false
  installLoading.value = false
  credential.value = ''
  release.value = ''
  credentialError.value = ''
}

watch(() => [edge.value?.uid, edge.value?.connected], () => {
  resetInstallCommand()
})

async function toggleInstallCommand() {
  if (installOpen.value) {
    resetInstallCommand()
    return
  }
  const req = ++credentialReq
  installOpen.value = true
  installLoading.value = true
  credential.value = ''
  release.value = ''
  credentialError.value = ''
  try {
    const issued = await agentCredential(props.ctx, info.value.resource, props.name)
    if (req !== credentialReq || !installOpen.value) return
    if (issued) {
      credential.value = issued.credential
      release.value = issued.release
    } else {
      credentialError.value = 'This edge has no agent credential yet. Close and open this again in a moment.'
    }
  } catch (e) {
    if (req !== credentialReq || !installOpen.value) return
    if (!isStale(e)) credentialError.value = e instanceof Error ? e.message : 'Could not read the agent credential.'
  } finally {
    if (req === credentialReq) installLoading.value = false
  }
}
onUnmounted(() => { resetInstallCommand() })

const connectClipboard = useClipboardFeedback(() => [edge.value?.uid, k8sInstallMethod.value, release.value])
async function copyConnectCommand(field: string, command: string, label: string) {
  await connectClipboard.copy(command, field, `Could not copy the ${label}. Select the command and copy it by hand.`)
}

const sshUser = computed(() => edge.value?.object.status?.sshCredentials?.username || '')
const sshPort = computed(() => edge.value?.object.spec?.sshPort ?? 22)
const sshMeta = computed(() => (sshUser.value ? `${sshUser.value} · port ${sshPort.value}` : `port ${sshPort.value}`))

const joinShown = computed(() => {
  const base = agentCommand(MASKED, release.value, props.kind)
  return props.kind === 'kubernetes' ? `${base} [--kubeconfig <path>]` : base
})
const joinCopied = computed(() => agentCommand(credential.value, release.value, props.kind))
const helmShown = computed(() => helmCommand(MASKED, release.value))
const helmCopied = computed(() => helmCommand(credential.value, release.value))
const activeInstallShown = computed(() =>
  props.kind === 'kubernetes' && k8sInstallMethod.value === 'helm' ? helmShown.value : joinShown.value,
)
const activeInstallCopied = computed(() =>
  props.kind === 'kubernetes' && k8sInstallMethod.value === 'helm' ? helmCopied.value : joinCopied.value,
)
const activeInstallField = computed(() =>
  props.kind === 'kubernetes' ? `install-${k8sInstallMethod.value}` : 'install-host',
)
const activeInstallLabel = computed(() =>
  props.kind === 'kubernetes' && k8sInstallMethod.value === 'helm' ? 'Helm install command' : 'agent command',
)
const kubectlCommand = computed(() => `kubectl --kubeconfig ${kubeconfigFile.value} get nodes`)

// ─── What the page shows ─────────────────────────────────────────────
const stats = computed<ResourceStatCard[]>(() => [
  { id: 'connection', label: 'Connection', value: status.value, icon: Cable, tone: tone.value === 'muted' ? 'default' : tone.value },
  { id: 'addon', label: 'Add-on', value: 'Edges', icon: Cloud },
  { id: 'type', label: 'Type', value: info.value.label, icon: KIND_ICONS[props.kind] },
  { id: 'hostname', label: 'Hostname', value: edge.value?.hostname || '—', icon: Globe2, mono: true },
  { id: 'agent', label: 'Agent version', value: edge.value?.agentVersion || '—', icon: Cpu, mono: true },
])

const technical = ref(false)
// harnesses is what a server's agent reports it offers: each enabled harness,
// with its version and whether its runner is ready.
function harnesses(statuses: HarnessStatus[] | undefined): string {
  const offered = (statuses ?? []).filter((h) => h.enabled)
  if (!offered.length) return statuses ? 'None offered' : 'Not reported yet'
  return offered.map((h) => {
    const base = `${h.name}${h.version ? ` ${h.version}` : ''} (${h.ready ? 'ready' : h.detected ? 'not ready' : 'not installed'})`
    return h.hostAuth ? `${base} [host auth: ${h.hostAuth}]` : base
  }).join(', ')
}
const configuration = computed(() => {
  const object = edge.value?.object
  if (!object) return []
  if (isServer(props.kind)) {
    return [
      { label: 'SSH port', value: object.spec?.sshPort ?? 22, mono: true },
      { label: 'SSH user mapping', value: object.spec?.sshUserMapping || 'inherited', mono: false },
      { label: 'SSH user', value: object.status?.sshCredentials?.username || '—', mono: true },
      { label: 'SSH credentials', value: object.spec?.sshCredentialsRef?.name || (object.status?.sshCredentials ? 'Agent-managed' : 'Not reported yet'), mono: false },
      { label: 'Host key', value: object.spec?.sshHostKey ? 'Pinned in the spec' : object.status?.sshHostKey ? 'Reported by the agent' : `Unknown (policy: ${object.spec?.sshHostKeyPolicy || 'strict'})`, mono: false },
      { label: 'Harness mode', value: object.spec?.harness?.mode || 'auto', mono: false },
      { label: 'Harness permission mode', value: object.spec?.harness?.permissionMode || 'acceptEdits', mono: true },
      ...(object.spec?.harness?.allowedTools?.length
        ? [{ label: 'Allowed tools', value: object.spec.harness.allowedTools.join(', '), mono: true }]
        : []),
      { label: 'Coding harnesses', value: harnesses(object.status?.harnesses), mono: false },
    ]
  }
  return [{ label: 'Cluster access', value: edge.value?.connected ? 'Tunnel available' : 'Waiting for agent', mono: false }]
})
const metadata = computed(() => {
  const object = edge.value?.object
  return [
    { label: 'Resource name', value: object?.metadata.name || props.name, mono: true },
    { label: 'Kind', value: object?.kind || info.value.kind, mono: false },
    { label: 'API version', value: object?.apiVersion || 'edges.railgrid.ai/v1alpha1', mono: true },
    { label: 'Workspace', value: object?.status?.workspacePath || props.ctx.cluster, mono: true },
    { label: 'UID', value: object?.metadata.uid || '—', mono: true },
    { label: 'Resource version', value: object?.metadata.resourceVersion || '—', mono: true },
    { label: 'Generation', value: object?.metadata.generation ?? '—', mono: true },
    { label: 'Created', value: object?.metadata.creationTimestamp || '', mono: false },
  ]
})
const labels = computed(() => Object.entries(edge.value?.object.metadata.labels ?? {}).sort(([a], [b]) => a.localeCompare(b)))
// The snapshot leaves out the server's bookkeeping, which is not the object.
const yaml = computed(() => {
  const object = edge.value?.object
  if (!object) return ''
  const { managedFields: _managed, ...meta } = object.metadata
  return toYaml({ apiVersion: object.apiVersion, kind: object.kind, metadata: meta, spec: object.spec, status: object.status })
})
</script>

<template>
  <div class="edge-detail">
    <ResourceBackLink class="edge-detail__back" :href="href(ctx, '')" @back="ctx.navigate('')">Edges</ResourceBackLink>

    <div class="edge-detail__resource">
      <div class="edge-detail__provider-mark" role="img" :aria-label="`${info.label} icon`">
        <component :is="KIND_ICONS[kind]" :size="20" :stroke-width="1.75" aria-hidden="true" />
      </div>

      <ResourcePage
        :title="name"
        :kind="info.label"
        :loaded="read.loaded.value && !gone"
        :loading="read.loading.value"
        :refresh-mode="read.foreground.value ? 'foreground' : 'background'"
        :error="error"
        :stale="Boolean(edge && read.error.value)"
        retryable
        @retry="read.refresh()"
      >
        <template #meta>
          <span>Edges</span>
          <template v-if="edge?.hostname">
            <span class="edge-header__separator" aria-hidden="true">·</span>
            <span class="mono">{{ edge.hostname }}</span>
          </template>
        </template>
        <template #status>
          <StatusBadge :status="status" :tone="tone" :connected="edge?.connected ?? null" />
        </template>

        <template #actions>
          <div class="edge-detail__actions" role="group" aria-label="Edge actions">
            <button v-if="shell" class="k-btn k-btn--primary" type="button" :disabled="deleting" @click="openTerminal">
              <TerminalSquare :size="14" aria-hidden="true" /> Open terminal
            </button>
            <button
              v-if="kind === 'kubernetes' && edge?.connected"
              class="k-btn k-btn--primary"
              type="button"
              :disabled="deleting || kubeconfigBusy"
              @click="downloadKubeconfig"
            >
              <component :is="kubeconfigBusy ? Loader2 : Download" :size="14" :class="{ 'k-spin': kubeconfigBusy }" aria-hidden="true" /> Edge kubeconfig
            </button>
            <button
              type="button"
              class="k-btn k-btn--ghost"
              aria-label="Refresh edge"
              :disabled="deleting"
              :aria-disabled="refreshing || undefined"
              :aria-busy="refreshing || undefined"
              @click="refreshing || read.refresh()"
            >
              <RefreshCw :size="14" :class="{ 'k-spin': refreshing }" aria-hidden="true" />
              {{ refreshing ? 'Refreshing…' : 'Refresh' }}
            </button>
            <ActionMenu
              label="More edge actions"
              :busy="deleting"
              busy-label="Deleting edge…"
              :items="actions"
              :disabled="!edge || deleting || refreshing"
              @select="action => action === 'delete' && remove()"
            />
          </div>
        </template>

        <template #summary>
          <ResourceStatCards :cards="stats" aria-label="Edge summary" />
        </template>

        <template #body>
          <ResourceDeleteFailure v-if="deleteError" :title="`Could not delete edge ${name}`" :message="deleteError" retry-hint="Use Delete to try again." @dismiss="deleteError = ''" />
          <div v-if="deleting" class="waiting" role="status">Requesting deletion of this edge…</div>

          <div class="edge-detail__sections">
            <ResourceSectionCard
              id="edge-connectivity"
              title="Connectivity"
              :description="kind === 'kubernetes' ? 'Agent connection and cluster access for this edge.' : 'Agent connection and remote access for this host.'"
            >
              <template #actions>
                <span v-if="edge?.connected" class="edge-harnesses__summary">
                  Outbound tunnel<template v-if="edge.lastHeartbeat"> · Heartbeat <ResourceTimestamp :value="edge.lastHeartbeat" label="Last heartbeat" :mono="false" :interactive="false" /></template>
                </span>
                <span v-else-if="edge" class="edge-harnesses__summary edge-conn__summary--warn">Waiting for agent</span>
              </template>

              <template v-if="edge">
                <!-- Disconnected: lazy credential fetch behind an explicit primary action. -->
                <template v-if="!edge.connected">
                  <div class="edge-conn-row">
                    <div class="edge-conn-row__ident">
                      <div class="edge-conn-row__icon edge-conn-row__icon--warn" aria-hidden="true">
                        <Plug :size="14" :stroke-width="1.75" />
                      </div>
                      <div class="edge-conn-row__copy">
                        <div class="edge-conn-row__title-line">
                          <span class="edge-conn-row__title">Install &amp; connect agent</span>
                        </div>
                        <p class="edge-conn-row__desc">Run on the target {{ info.target }}. The credential is fetched only when opened and masked on screen.</p>
                      </div>
                    </div>
                    <div class="edge-conn-row__action">
                      <button
                        type="button"
                        class="k-btn k-btn--sm"
                        :class="installOpen ? 'k-btn--ghost' : 'k-btn--primary'"
                        :aria-expanded="installOpen"
                        @click="toggleInstallCommand"
                      >
                        {{ installOpen ? 'Hide command' : 'Show install command' }}
                      </button>
                    </div>
                  </div>

                  <div v-if="installOpen" class="edge-install-panel">
                    <div v-if="installLoading" class="edge-install-panel__loading" role="status">
                      <Loader2 :size="13" class="k-spin" aria-hidden="true" />
                      <span>Reading agent credential…</span>
                    </div>
                    <InlineNotification v-else-if="credentialError" tone="warning" announce="polite" :message="credentialError" />
                    <template v-else>
                      <div class="edge-install-panel__bar">
                        <div v-if="kind === 'kubernetes'" class="edge-segmented edge-segmented--raised" role="group" aria-label="Install method">
                          <button
                            type="button"
                            class="edge-segmented__btn"
                            :aria-pressed="k8sInstallMethod === 'helm'"
                            @click="k8sInstallMethod = 'helm'"
                          >Helm (in-cluster)</button>
                          <button
                            type="button"
                            class="edge-segmented__btn"
                            :aria-pressed="k8sInstallMethod === 'binary'"
                            @click="k8sInstallMethod = 'binary'"
                          >Binary (outside cluster)</button>
                        </div>
                        <span v-else class="edge-install-panel__label">Run on {{ info.target }}</span>
                        <button
                          type="button"
                          class="k-btn k-btn--ghost k-btn--sm edge-harness-cmd__btn"
                          :aria-busy="connectClipboard.pendingField.value === activeInstallField || undefined"
                          @click="copyConnectCommand(activeInstallField, activeInstallCopied, activeInstallLabel)"
                        >
                          <Check v-if="connectClipboard.copiedField.value === activeInstallField" :size="12" class="edge-harness-cmd__ok" aria-hidden="true" />
                          <Copy v-else :size="12" aria-hidden="true" />
                          {{ connectClipboard.copiedField.value === activeInstallField ? 'Copied' : 'Copy command' }}
                        </button>
                      </div>
                      <pre class="edge-install-panel__pre mono">{{ activeInstallShown }}</pre>
                      <p v-if="connectClipboard.errors.value[activeInstallField]" class="edge-copy-feedback edge-copy-feedback--error" role="status" aria-live="polite" style="margin: 0;">
                        {{ connectClipboard.errors.value[activeInstallField] }}
                      </p>
                      <p class="edge-install-panel__note">
                        <template v-if="kind === 'kubernetes' && k8sInstallMethod === 'helm'">The agent acts in the cluster as <code>cluster-admin</code>; set <code>rbac.clusterRole</code> to bind less. </template>Credential is masked on screen, included when copied, and revoked when this edge is deleted.
                      </p>
                    </template>
                  </div>
                </template>

                <!-- Kubernetes connected: kubeconfig download + flush kubectl verify strip. -->
                <template v-else-if="kind === 'kubernetes'">
                  <div class="edge-conn-row">
                    <div class="edge-conn-row__ident">
                      <div class="edge-conn-row__icon" aria-hidden="true">
                        <Boxes :size="14" :stroke-width="1.75" />
                      </div>
                      <div class="edge-conn-row__copy">
                        <div class="edge-conn-row__title-line">
                          <span class="edge-conn-row__title">Edge kubeconfig</span>
                          <span class="edge-conn-row__meta mono">{{ kubeconfigFile }}</span>
                        </div>
                        <p class="edge-conn-row__desc">Signs in as you and routes kubectl through this edge’s tunnel.</p>
                      </div>
                    </div>
                    <div class="edge-conn-row__action">
                      <button type="button" class="k-btn k-btn--ghost k-btn--sm" :disabled="kubeconfigBusy || deleting" @click="downloadKubeconfig">
                        <component :is="kubeconfigBusy ? Loader2 : Download" :size="14" :class="{ 'k-spin': kubeconfigBusy }" aria-hidden="true" />
                        {{ kubeconfigBusy ? 'Preparing…' : 'Download kubeconfig' }}
                      </button>
                    </div>
                  </div>
                  <div v-if="kubeconfigError" class="edge-conn-alerts">
                    <InlineNotification tone="error" title="Could not write the kubeconfig" :message="kubeconfigError" />
                  </div>
                  <div class="edge-harness-cmd">
                    <div class="edge-harness-cmd__left">
                      <span class="edge-harness-cmd__hint">Verify access:</span>
                      <code class="edge-harness-cmd__code mono">{{ kubectlCommand }}</code>
                    </div>
                    <div class="edge-harness-cmd__actions">
                      <button
                        type="button"
                        class="k-btn k-btn--ghost k-btn--sm edge-harness-cmd__btn"
                        :aria-busy="connectClipboard.pendingField.value === 'kubectl' || undefined"
                        @click="copyConnectCommand('kubectl', kubectlCommand, 'kubectl command')"
                      >
                        <Check v-if="connectClipboard.copiedField.value === 'kubectl'" :size="12" class="edge-harness-cmd__ok" aria-hidden="true" />
                        <Copy v-else :size="12" aria-hidden="true" />
                        {{ connectClipboard.copiedField.value === 'kubectl' ? 'Copied' : 'Copy' }}
                      </button>
                    </div>
                    <p v-if="connectClipboard.errors.value.kubectl" class="edge-copy-feedback edge-copy-feedback--error edge-harness-cmd__error" role="status" aria-live="polite">
                      {{ connectClipboard.errors.value.kubectl }}
                    </p>
                  </div>
                </template>

                <!-- Linux or macOS connected with SSH: flat single row. -->
                <div v-else-if="shell" class="edge-conn-row">
                  <div class="edge-conn-row__ident">
                    <div class="edge-conn-row__icon" aria-hidden="true">
                      <TerminalSquare :size="14" :stroke-width="1.75" />
                    </div>
                    <div class="edge-conn-row__copy">
                      <div class="edge-conn-row__title-line">
                        <span class="edge-conn-row__title">SSH terminal</span>
                        <span class="edge-conn-row__meta mono">{{ sshMeta }}</span>
                      </div>
                      <p class="edge-conn-row__desc">Interactive shell over this edge’s tunnel. Stays open in the browser dock as you navigate.</p>
                    </div>
                  </div>
                  <div class="edge-conn-row__action">
                    <button type="button" class="k-btn k-btn--ghost k-btn--sm" :disabled="deleting" @click="openTerminal">
                      <TerminalSquare :size="14" aria-hidden="true" /> Open terminal
                    </button>
                  </div>
                </div>

                <!-- macOS connected without Remote Login: structured guidance row. -->
                <div v-else-if="kind === 'mac'" class="edge-conn-row">
                  <div class="edge-conn-row__ident">
                    <div class="edge-conn-row__icon" aria-hidden="true">
                      <TerminalSquare :size="14" :stroke-width="1.75" />
                    </div>
                    <div class="edge-conn-row__copy">
                      <div class="edge-conn-row__title-line">
                        <span class="edge-conn-row__title">SSH terminal</span>
                        <StatusBadge status="Remote Login off" tone="muted" />
                      </div>
                      <p class="edge-conn-row__desc">Enable Remote Login in macOS System Settings → General → Sharing to open a browser shell.</p>
                    </div>
                  </div>
                </div>
              </template>
            </ResourceSectionCard>

            <ResourceSectionCard
              v-if="edge && (showHarnessPermissions || hostAuthHarnesses.length)"
              id="edge-harnesses"
              title="Coding harnesses"
              description="Manage host logins and tool approval limits on this machine."
            >
              <template v-if="harnessSummary" #actions>
                <span class="edge-harnesses__summary">{{ harnessSummary }}</span>
              </template>

              <div v-if="hostAuthError || permissionError" class="edge-harnesses__alerts">
                <InlineNotification v-if="hostAuthError" tone="error" :message="hostAuthError" />
                <InlineNotification v-if="permissionError" tone="error" :message="permissionError" />
              </div>

              <!-- Zone 1: Flat hairline-divided harness roster -->
              <template v-if="hostAuthHarnesses.length">
                <div class="edge-harnesses__head" aria-hidden="true">
                  <span>Harness</span>
                  <span>Host login</span>
                  <span>Actions</span>
                  <span>Enabled</span>
                </div>

                <div class="edge-harnesses__list">
                  <div v-for="item in hostAuthHarnesses" :key="item.name" class="edge-harness-row">
                    <div class="edge-harness-row__main">
                      <div class="edge-harness-ident">
                        <div class="edge-harness-ident__icon" aria-hidden="true">
                          <component :is="item.icon" :size="14" :stroke-width="1.75" />
                        </div>
                        <div class="edge-harness-ident__text">
                          <div class="edge-harness-ident__name-line">
                            <span class="edge-harness-ident__name">{{ item.label }}</span>
                            <span v-if="item.version" class="edge-harness-ident__ver mono">{{ item.version }}</span>
                          </div>
                          <div class="edge-harness-ident__runner">
                            <span class="edge-harness-dot" :class="`edge-harness-dot--${item.runnerState}`" aria-hidden="true" />
                            <span>{{ item.runnerLabel }}</span>
                            <span v-if="item.reason" class="edge-harness-ident__reason" :title="item.reason">· {{ item.reason }}</span>
                          </div>
                        </div>
                      </div>

                      <div class="edge-harness-status">
                        <StatusBadge
                          :status="item.state === 'ready' ? 'Signed in' : item.state === 'login_required' ? 'Login required' : 'Off'"
                          :tone="item.state === 'ready' ? 'success' : item.state === 'login_required' ? 'warning' : 'muted'"
                        />
                      </div>

                      <div class="edge-harness-actions">
                        <button
                          v-if="item.enabled && item.state === 'ready'"
                          type="button"
                          class="k-btn k-btn--text k-btn--sm edge-harness-revoke"
                          :aria-expanded="Boolean(revokeOpen[item.name])"
                          @click="toggleRevoke(item.name)"
                        >
                          {{ revokeOpen[item.name] ? 'Close' : 'Revoke' }}
                        </button>
                      </div>

                      <div class="edge-harness-toggle">
                        <Loader2 v-if="hostAuthBusy[item.name]" :size="14" class="k-spin edge-harness-busy" aria-hidden="true" />
                        <button
                          type="button"
                          role="switch"
                          class="k-toggle"
                          :aria-checked="item.enabled ? 'true' : 'false'"
                          :aria-label="`Enable host login for ${item.label}`"
                          :aria-busy="hostAuthBusy[item.name] ? 'true' : undefined"
                          :disabled="deleting || anyHostAuthBusy"
                          @click="toggleHostAuth(item.name, item.label)"
                        >
                          <span class="k-toggle__knob" />
                        </button>
                      </div>
                    </div>

                    <!-- Progressive-disclosure CLI strip: auto-shown when login is required -->
                    <div v-if="item.enabled && item.state !== 'ready'" class="edge-harness-cmd edge-harness-cmd--warn">
                      <div class="edge-harness-cmd__left">
                        <span class="edge-harness-cmd__hint">Run on host:</span>
                        <code class="edge-harness-cmd__code mono">railgrid-agent harness login {{ item.name }}</code>
                      </div>
                      <div class="edge-harness-cmd__actions">
                        <button
                          type="button"
                          class="k-btn k-btn--ghost k-btn--sm edge-harness-cmd__btn"
                          :aria-busy="harnessClipboard.pendingField.value === `login-${item.name}` || undefined"
                          @click="copyHarnessCommand(`login-${item.name}`, `railgrid-agent harness login ${item.name}`, `${item.label} host login command`)"
                        >
                          <Check v-if="harnessClipboard.copiedField.value === `login-${item.name}`" :size="12" class="edge-harness-cmd__ok" aria-hidden="true" />
                          <Copy v-else :size="12" aria-hidden="true" />
                          {{ harnessClipboard.copiedField.value === `login-${item.name}` ? 'Copied' : 'Copy' }}
                        </button>
                        <button
                          v-if="shell"
                          type="button"
                          class="k-btn k-btn--ghost k-btn--sm edge-harness-cmd__btn"
                          :disabled="deleting"
                          @click="openTerminal"
                        >
                          <TerminalSquare :size="12" aria-hidden="true" /> Open terminal
                        </button>
                      </div>
                      <p v-if="harnessClipboard.errors.value[`login-${item.name}`]" class="edge-copy-feedback edge-copy-feedback--error edge-harness-cmd__error" role="status" aria-live="polite">
                        {{ harnessClipboard.errors.value[`login-${item.name}`] }}
                      </p>
                    </div>

                    <!-- Progressive-disclosure CLI strip: shown on demand via Revoke -->
                    <div v-else-if="item.enabled && item.state === 'ready' && revokeOpen[item.name]" class="edge-harness-cmd">
                      <div class="edge-harness-cmd__left">
                        <span class="edge-harness-cmd__hint">Clear cached CLI session:</span>
                        <code class="edge-harness-cmd__code mono">railgrid-agent harness logout {{ item.name }}</code>
                      </div>
                      <div class="edge-harness-cmd__actions">
                        <button
                          type="button"
                          class="k-btn k-btn--ghost k-btn--sm edge-harness-cmd__btn"
                          :aria-busy="harnessClipboard.pendingField.value === `logout-${item.name}` || undefined"
                          @click="copyHarnessCommand(`logout-${item.name}`, `railgrid-agent harness logout ${item.name}`, `${item.label} host logout command`)"
                        >
                          <Check v-if="harnessClipboard.copiedField.value === `logout-${item.name}`" :size="12" class="edge-harness-cmd__ok" aria-hidden="true" />
                          <Copy v-else :size="12" aria-hidden="true" />
                          {{ harnessClipboard.copiedField.value === `logout-${item.name}` ? 'Copied' : 'Copy' }}
                        </button>
                        <button
                          v-if="shell"
                          type="button"
                          class="k-btn k-btn--ghost k-btn--sm edge-harness-cmd__btn"
                          :disabled="deleting"
                          @click="openTerminal"
                        >
                          <TerminalSquare :size="12" aria-hidden="true" /> Open terminal
                        </button>
                      </div>
                      <p v-if="harnessClipboard.errors.value[`logout-${item.name}`]" class="edge-copy-feedback edge-copy-feedback--error edge-harness-cmd__error" role="status" aria-live="polite">
                        {{ harnessClipboard.errors.value[`logout-${item.name}`] }}
                      </p>
                    </div>
                  </div>
                </div>

                <p class="edge-harnesses__footnote">Host login uses this machine’s cached CLI session and subscription quota.</p>
              </template>
              <p v-else class="edge-harnesses__empty">No coding harnesses detected on this machine yet.</p>

              <!-- Zone 2: Tool approval ceiling (compact row separated by hairline divider) -->
              <div v-if="showHarnessPermissions" class="edge-policy-row" :aria-busy="permissionBusy ? 'true' : undefined">
                <div class="edge-policy-row__copy">
                  <div class="edge-policy-row__label">Tool approval ceiling</div>
                  <p class="edge-policy-row__help">File edits run automatically. Choose whether shell commands prompt or auto-approve for Auto-mode agents.</p>
                  <p v-if="permissionBusy" class="edge-policy-row__status">
                    <Loader2 :size="13" class="k-spin" aria-hidden="true" /> Updating approval ceiling…
                  </p>
                  <p v-else-if="permissionMode === 'bypassPermissions'" class="edge-policy-row__caution">
                    <AlertTriangle :size="13" aria-hidden="true" />
                    <span>Auto-mode agents run tools without prompting. Changing this restarts active runners.</span>
                  </p>
                </div>
                <div class="edge-segmented" role="group" aria-label="Tool approval ceiling">
                  <button
                    type="button"
                    class="edge-segmented__btn"
                    :aria-pressed="permissionMode === 'acceptEdits'"
                    :disabled="deleting || permissionBusy"
                    @click="setPermissionMode('acceptEdits')"
                  >Ask before commands</button>
                  <button
                    type="button"
                    class="edge-segmented__btn edge-segmented__btn--warn"
                    :aria-pressed="permissionMode === 'bypassPermissions'"
                    :disabled="deleting || permissionBusy"
                    @click="setPermissionMode('bypassPermissions')"
                  >Allow auto-approve</button>
                </div>
              </div>
            </ResourceSectionCard>

            <ResourceSectionCard id="edge-technical" title="Technical details" description="Configuration, health, metadata, and the read-only object snapshot.">
              <template #actions>
                <button
                  type="button"
                  class="k-btn k-btn--ghost"
                  :disabled="!edge"
                  :aria-expanded="technical"
                  aria-controls="edges-technical-content"
                  @click="technical = !technical"
                >
                  {{ technical ? 'Hide technical details' : 'Show technical details' }}
                  <component :is="technical ? ChevronUp : ChevronDown" :size="14" aria-hidden="true" />
                </button>
              </template>

              <div v-if="edge && technical" id="edges-technical-content" class="edge-technical">
                <div class="k-resource-technical__body">
                  <section class="k-resource-technical__section">
                    <h3 class="k-resource-technical__section-title">Configuration</h3>
                    <div class="k-resource-technical__content">
                      <dl class="k-resource-technical__definition">
                        <div v-for="row in configuration" :key="row.label">
                          <dt>{{ row.label }}</dt>
                          <dd :class="{ mono: row.mono }">{{ row.value }}</dd>
                        </div>
                      </dl>
                    </div>
                  </section>

                  <section class="k-resource-technical__section">
                    <h3 class="k-resource-technical__section-title">Health data</h3>
                    <div class="k-resource-technical__content">
                      <ConditionsPanel :conditions="edge.conditions" empty-text="No health conditions reported yet." />
                      <dl class="k-resource-technical__definition" style="margin-top: 12px;">
                        <div><dt>Last heartbeat</dt><dd><ResourceTimestamp :value="edge.lastHeartbeat" label="Last heartbeat" /></dd></div>
                        <div><dt>Edge address</dt><dd class="mono">{{ edge.url || '—' }}</dd></div>
                      </dl>
                    </div>
                  </section>

                  <section class="k-resource-technical__section">
                    <h3 class="k-resource-technical__section-title">Metadata</h3>
                    <div class="k-resource-technical__content">
                      <dl class="k-resource-technical__definition">
                        <div v-for="row in metadata" :key="row.label">
                          <dt>{{ row.label }}</dt>
                          <dd :class="{ mono: row.mono }">
                            <ResourceTimestamp v-if="row.label === 'Created'" :value="String(row.value || '')" label="Edge created" />
                            <template v-else>{{ row.value }}</template>
                          </dd>
                        </div>
                      </dl>
                      <template v-if="labels.length">
                        <p class="k-resource-technical__section-title" style="margin-top: 14px;">Labels</p>
                        <dl class="k-resource-technical__definition k-resource-technical__labels">
                          <template v-for="([key, value]) in labels" :key="key">
                            <dt>{{ key }}</dt>
                            <dd class="mono">{{ value }}</dd>
                          </template>
                        </dl>
                      </template>
                    </div>
                  </section>

                  <section class="k-resource-technical__section">
                    <h3 class="k-resource-technical__section-title">YAML / read-only object</h3>
                    <div class="k-resource-technical__content">
                      <p class="muted">Read-only snapshot from the latest successful object read.</p>
                      <pre class="k-resource-technical__pre">{{ yaml || 'No object snapshot available.' }}</pre>
                    </div>
                  </section>
                </div>
              </div>
            </ResourceSectionCard>
          </div>
        </template>
      </ResourcePage>
    </div>
  </div>
</template>
