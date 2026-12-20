<!--
  One edge: where it stands, how to reach it, and what it reports.

  Reaching it is the console's to do, as the signed-in user: the terminal for
  a Linux host or a Mac and the kubeconfig for a Kubernetes cluster are both asked of
  the console (ctx.openTerminal, ctx.downloadKubeconfig), pointed at a verb of
  this edge. The page never holds the user's token.
-->
<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { Cable, ChevronDown, ChevronUp, Cloud, Cpu, Download, Globe2, Loader2, RefreshCw, TerminalSquare } from 'lucide-vue-next'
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
import { deleteEdge, edgeWatch, getEdge, isStale, patchEdge } from './api'
import { MASKED, agentCommand, agentCredential, helmCommand, verbPath } from './config'
import { href } from './links'
import Snippet from './Snippet.vue'
import { EDGE_DELETE_MESSAGE, KINDS, KIND_ICONS, edgeStatus, isServer, offersSSH, statusTone, type EdgeFolderMode, type EdgeFolderSetSpec, type EdgeFolderSpec, type EdgeKind, type EdgesContext, type HarnessPermissionMode, type HarnessStatus } from './types'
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
  { name: 'claude', label: 'Claude Code' },
  { name: 'codex', label: 'Codex' },
  { name: 'antigravity', label: 'Antigravity' },
] as const
const hostAuthHarnesses = computed(() => {
  const harnessSpec = edge.value?.object.spec?.harness
  const mode = harnessSpec?.mode
  const explicitEnabled = harnessSpec?.enabled ?? []
  return HOST_AUTH_HARNESSES.map(entry => {
    const status = edge.value?.object.status?.harnesses?.find(h => h.name === entry.name)
    const enabled = (harnessSpec?.hostAuthHarnesses ?? []).includes(entry.name)
    const state = !enabled ? 'disabled' : status?.hostAuth === 'ready' ? 'ready' : 'login_required'
    const allowedByMode = mode === 'none'
      ? false
      : mode === 'explicit'
        ? explicitEnabled.includes(entry.name)
        : true
    const show = isServer(props.kind) && !!edge.value && (enabled || (allowedByMode && (!!status?.detected || !!status?.enabled)))
    return { ...entry, status, enabled, state, show }
  }).filter(entry => entry.show)
})
const anyHostAuthEnabled = computed(() => hostAuthHarnesses.value.some(h => h.enabled))
const hostAuthBusy = ref<Record<string, boolean>>({})
const anyHostAuthBusy = computed(() => Object.values(hostAuthBusy.value).some(Boolean))
const hostAuthError = ref('')
async function toggleHostAuth(harnessName: string, label: string) {
  const current = edge.value
  if (!current || deleting.value || anyHostAuthBusy.value) return
  hostAuthBusy.value = { ...hostAuthBusy.value, [harnessName]: true }
  hostAuthError.value = ''
  const existing = current.object.spec?.harness?.hostAuthHarnesses ?? []
  const enabling = !existing.includes(harnessName)
  const next = enabling ? [...existing, harnessName] : existing.filter(name => name !== harnessName)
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

// ─── Workspace folders & folder sets ─────────────────────────────────
const showWorkspaceFolders = computed(() => isServer(props.kind) && !!edge.value && edge.value.object.spec?.harness?.mode !== 'none')
const allowedFolderRootsConfigured = computed(() => !!edge.value?.object.status?.allowedFolderRootsConfigured)
const folderRows = computed(() => {
  const specs = edge.value?.object.spec?.folders ?? []
  const statuses = edge.value?.object.status?.folders ?? []
  const statusByID = new Map(statuses.map(s => [s.id, s]))
  return specs.map(spec => ({ spec, status: statusByID.get(spec.id) }))
})
const folderSets = computed(() => edge.value?.object.spec?.folderSets ?? [])
const folderBusy = ref(false)
const folderError = ref('')
const folderFormOpen = ref(false)
const editingFolderID = ref<string | null>(null)
const folderDraft = ref<{ id: string; displayName: string; path: string; defaultMode: EdgeFolderMode; allowDirect: boolean; description: string }>({
  id: '',
  displayName: '',
  path: '',
  defaultMode: 'worktree',
  allowDirect: false,
  description: '',
})
function openAddFolder() {
  editingFolderID.value = null
  folderDraft.value = { id: '', displayName: '', path: '', defaultMode: 'worktree', allowDirect: false, description: '' }
  folderError.value = ''
  folderFormOpen.value = true
}
function openEditFolder(spec: EdgeFolderSpec) {
  editingFolderID.value = spec.id
  folderDraft.value = {
    id: spec.id,
    displayName: spec.displayName ?? '',
    path: spec.path,
    defaultMode: spec.defaultMode === 'direct' ? 'direct' : 'worktree',
    allowDirect: !!spec.allowDirect,
    description: spec.description ?? '',
  }
  folderError.value = ''
  folderFormOpen.value = true
}
async function saveFolder() {
  const current = edge.value
  if (!current || deleting.value || folderBusy.value) return
  const id = folderDraft.value.id.trim()
  const path = folderDraft.value.path.trim()
  if (!/^[a-z0-9][a-z0-9._-]{0,62}$/.test(id)) {
    folderError.value = 'Folder ID must start with a lowercase letter or digit and contain only a-z, 0-9, ., _, or -.'
    return
  }
  if (!path.startsWith('/')) {
    folderError.value = 'Folder path must be an absolute path on the edge host.'
    return
  }
  if (folderDraft.value.defaultMode === 'direct' && !folderDraft.value.allowDirect) {
    folderError.value = 'Enable "Allow direct in-place editing" when default mode is direct.'
    return
  }
  const existing = [...(current.object.spec?.folders ?? [])]
  if (!editingFolderID.value && existing.some(f => f.id === id)) {
    folderError.value = `A folder with ID "${id}" already exists.`
    return
  }
  const entry: EdgeFolderSpec = {
    id,
    path,
    defaultMode: folderDraft.value.defaultMode,
    allowDirect: folderDraft.value.allowDirect,
    ...(folderDraft.value.displayName.trim() ? { displayName: folderDraft.value.displayName.trim() } : {}),
    ...(folderDraft.value.description.trim() ? { description: folderDraft.value.description.trim() } : {}),
  }
  const next = editingFolderID.value
    ? existing.map(f => (f.id === editingFolderID.value ? entry : f))
    : [...existing, entry]
  folderBusy.value = true
  folderError.value = ''
  try {
    await patchEdge(props.ctx, props.kind, props.name, { spec: { folders: next } })
    folderFormOpen.value = false
    editingFolderID.value = null
    toast('info', `Folder "${id}" saved. Edge agent will validate it shortly.`)
    await read.refresh()
  } catch (e) {
    if (!isStale(e)) folderError.value = e instanceof Error ? e.message : 'Could not save folder.'
  } finally {
    folderBusy.value = false
  }
}
async function removeFolder(spec: EdgeFolderSpec) {
  const current = edge.value
  if (!current || deleting.value || folderBusy.value) return
  const ok = await confirmDialog({
    title: `Remove folder "${spec.id}"?`,
    message: 'Unenrolls this folder from the edge. Nothing on the host filesystem is deleted.',
    danger: true,
    confirmLabel: 'Remove folder',
  })
  if (!ok || deleting.value || folderBusy.value) return
  const nextFolders = (current.object.spec?.folders ?? []).filter(f => f.id !== spec.id)
  const nextSets = (current.object.spec?.folderSets ?? [])
    .filter(s => s.primaryFolderId !== spec.id)
    .map(s => ({ ...s, additionalFolderIds: (s.additionalFolderIds ?? []).filter(id => id !== spec.id) }))
  folderBusy.value = true
  folderError.value = ''
  try {
    await patchEdge(props.ctx, props.kind, props.name, {
      spec: {
        folders: nextFolders.length ? nextFolders : null,
        folderSets: nextSets.length ? nextSets : null,
      },
    })
    toast('info', `Folder "${spec.id}" removed.`)
    await read.refresh()
  } catch (e) {
    if (!isStale(e)) folderError.value = e instanceof Error ? e.message : 'Could not remove folder.'
  } finally {
    folderBusy.value = false
  }
}

const folderSetFormOpen = ref(false)
const folderSetDraft = ref<{ id: string; displayName: string; primaryFolderId: string; additionalFolderIds: string[] }>({
  id: '',
  displayName: '',
  primaryFolderId: '',
  additionalFolderIds: [],
})
function openAddFolderSet() {
  const firstID = folderRows.value[0]?.spec.id ?? ''
  folderSetDraft.value = { id: '', displayName: '', primaryFolderId: firstID, additionalFolderIds: [] }
  folderError.value = ''
  folderSetFormOpen.value = true
}
function toggleFolderSetSibling(id: string) {
  const cur = folderSetDraft.value.additionalFolderIds
  folderSetDraft.value.additionalFolderIds = cur.includes(id) ? cur.filter(x => x !== id) : [...cur, id]
}
async function saveFolderSet() {
  const current = edge.value
  if (!current || deleting.value || folderBusy.value) return
  const id = folderSetDraft.value.id.trim()
  const primary = folderSetDraft.value.primaryFolderId.trim()
  if (!/^[a-z0-9][a-z0-9._-]{0,62}$/.test(id)) {
    folderError.value = 'Folder set ID must start with a lowercase letter or digit and contain only a-z, 0-9, ., _, or -.'
    return
  }
  if (!primary) {
    folderError.value = 'Choose a primary folder for the set.'
    return
  }
  const siblings = folderSetDraft.value.additionalFolderIds.filter(x => x !== primary)
  const existing = [...(current.object.spec?.folderSets ?? [])]
  const entry: EdgeFolderSetSpec = {
    id,
    primaryFolderId: primary,
    ...(folderSetDraft.value.displayName.trim() ? { displayName: folderSetDraft.value.displayName.trim() } : {}),
    ...(siblings.length ? { additionalFolderIds: siblings } : {}),
  }
  const next = [...existing.filter(s => s.id !== id), entry]
  folderBusy.value = true
  folderError.value = ''
  try {
    await patchEdge(props.ctx, props.kind, props.name, { spec: { folderSets: next } })
    folderSetFormOpen.value = false
    toast('info', `Folder set "${id}" saved.`)
    await read.refresh()
  } catch (e) {
    if (!isStale(e)) folderError.value = e instanceof Error ? e.message : 'Could not save folder set.'
  } finally {
    folderBusy.value = false
  }
}
async function removeFolderSet(set: EdgeFolderSetSpec) {
  const current = edge.value
  if (!current || deleting.value || folderBusy.value) return
  const next = (current.object.spec?.folderSets ?? []).filter(s => s.id !== set.id)
  folderBusy.value = true
  folderError.value = ''
  try {
    await patchEdge(props.ctx, props.kind, props.name, { spec: { folderSets: next.length ? next : null } })
    toast('info', `Folder set "${set.id}" removed.`)
    await read.refresh()
  } catch (e) {
    if (!isStale(e)) folderError.value = e instanceof Error ? e.message : 'Could not remove folder set.'
  } finally {
    folderBusy.value = false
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
// forgotten when they close it.
const credential = ref('')
const release = ref('')
const credentialError = ref('')
async function toggleAgentCommand(event: Event) {
  const open = (event.target as HTMLDetailsElement).open
  credential.value = ''
  credentialError.value = ''
  if (!open) return
  try {
    const issued = await agentCredential(props.ctx, info.value.resource, props.name)
    if (issued) {
      credential.value = issued.credential
      release.value = issued.release
    }
    else credentialError.value = 'This edge has no agent credential yet. Close and open this again in a moment.'
  } catch (e) {
    if (!isStale(e)) credentialError.value = e instanceof Error ? e.message : 'Could not read the agent credential.'
  }
}
onUnmounted(() => { credential.value = '' })
const joinShown = computed(() => agentCommand(MASKED, release.value))
const joinCopied = computed(() => agentCommand(credential.value, release.value))
const helmShown = computed(() => helmCommand(MASKED, release.value))
const helmCopied = computed(() => helmCommand(credential.value, release.value))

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
            <ResourceSectionCard id="edge-connectivity" eyebrow="Access" title="Connectivity" description="Connect the agent and reach the edge.">
              <template #actions>
                <StatusBadge :status="status" :tone="tone" :connected="edge?.connected ?? null" />
              </template>

              <div v-if="edge" class="edge-connectivity-content">
                <!-- Collapsed, so the credential is not the default read. -->
                <details v-if="!edge.connected" class="k-resource-technical" @toggle="toggleAgentCommand">
                  <summary class="k-resource-technical__summary">
                    <span class="k-resource-technical__summary-copy">
                      <span class="k-resource-technical__summary-label">Connect the agent</span>
                      <span class="k-resource-technical__summary-context">Show agent command</span>
                    </span>
                    <ChevronDown class="k-resource-technical__chevron" :size="16" aria-hidden="true" />
                  </summary>
                  <div class="k-resource-technical__body edge-disclosure__body">
                    <p class="muted">This edge is waiting for its agent. Run on the target {{ info.target }}:</p>
                    <InlineNotification v-if="credentialError" tone="warning" announce="polite" :message="credentialError" />
                    <div v-else-if="!credential" class="muted"><Loader2 :size="14" class="k-spin" aria-hidden="true" /> Reading the agent credential…</div>
                    <template v-else-if="kind === 'kubernetes'">
                      <Snippet title="Helm: in the cluster" label="Helm install command" :text="helmShown" :copy-text="helmCopied" />
                      <p class="muted">The agent acts in the cluster as cluster-admin; set <code>rbac.clusterRole</code> to bind less.</p>
                      <Snippet title="railgrid-agent: outside the cluster" label="agent command" :text="`${joinShown} [--kubeconfig <path>]`" :copy-text="joinCopied" />
                      <p class="muted">The credential is shown masked and is in what you copy. It is this edge's own and stops working when the edge is deleted.</p>
                    </template>
                    <template v-else>
                      <Snippet title="railgrid-agent" label="agent command" :text="joinShown" :copy-text="joinCopied" />
                      <p class="muted">The credential is shown masked and is in what you copy. It is this edge's own and stops working when the edge is deleted.</p>
                    </template>
                  </div>
                </details>

                <!-- Kubernetes: a kubeconfig that reaches the cluster through the edge. -->
                <details v-if="kind === 'kubernetes' && edge.connected" class="k-resource-technical" open>
                  <summary class="k-resource-technical__summary">
                    <span class="k-resource-technical__summary-copy">
                      <span class="k-resource-technical__summary-label">Connect to this cluster</span>
                      <span class="k-resource-technical__summary-context">Edge kubeconfig and kubectl</span>
                    </span>
                    <ChevronDown class="k-resource-technical__chevron" :size="16" aria-hidden="true" />
                  </summary>
                  <div class="k-resource-technical__body edge-disclosure__body">
                    <p class="muted">
                      Download a kubeconfig for this edge and use kubectl through its tunnel. It signs in as you, the
                      way this workspace's kubeconfig does, and reaches the cluster as the edge's agent.
                    </p>
                    <div class="edge-connect-actions">
                      <button type="button" class="k-btn k-btn--ghost" :disabled="kubeconfigBusy || deleting" @click="downloadKubeconfig">
                        <component :is="kubeconfigBusy ? Loader2 : Download" :size="14" :class="{ 'k-spin': kubeconfigBusy }" aria-hidden="true" />
                        {{ kubeconfigBusy ? 'Preparing…' : `Download ${kubeconfigFile}` }}
                      </button>
                    </div>
                    <InlineNotification v-if="kubeconfigError" tone="error" title="Could not write the kubeconfig" :message="kubeconfigError" />
                    <Snippet title="kubectl" label="kubectl command" :text="`kubectl --kubeconfig ${kubeconfigFile} get nodes`" />
                  </div>
                </details>

                <!-- A Linux host, or a Mac with Remote Login on: a shell in the browser. -->
                <details v-if="shell" class="k-resource-technical" open>
                  <summary class="k-resource-technical__summary">
                    <span class="k-resource-technical__summary-copy">
                      <span class="k-resource-technical__summary-label">SSH access</span>
                      <span class="k-resource-technical__summary-context">Terminal in the browser</span>
                    </span>
                    <ChevronDown class="k-resource-technical__chevron" :size="16" aria-hidden="true" />
                  </summary>
                  <div class="k-resource-technical__body edge-disclosure__body">
                    <p class="muted">
                      Open an interactive shell on this host. The session runs through the edge's tunnel and stays open
                      in the dock at the bottom while you move around the console.
                    </p>
                    <div class="edge-connect-actions">
                      <button type="button" class="k-btn k-btn--ghost" :disabled="deleting" @click="openTerminal">
                        <TerminalSquare :size="14" aria-hidden="true" /> Open terminal
                      </button>
                    </div>
                  </div>
                </details>

                <p v-else-if="kind === 'mac' && edge.connected" class="muted" style="margin: 0;">
                  Connected over the outbound tunnel. Enable Remote Login on this Mac to open a terminal here.
                </p>
              </div>
            </ResourceSectionCard>

            <ResourceSectionCard
              v-if="edge && (showHarnessPermissions || hostAuthHarnesses.length)"
              id="edge-harnesses"
              eyebrow="Harnesses"
              title="Coding harnesses"
              description="Permission ceiling and host login for Claude Code, Codex, and Antigravity on this machine."
            >
              <template v-if="showHarnessPermissions" #actions>
                <StatusBadge
                  :status="permissionMode === 'bypassPermissions' ? 'Auto-approve allowed' : 'Ask before commands'"
                  :tone="permissionMode === 'bypassPermissions' ? 'warning' : 'success'"
                />
              </template>

              <div class="edge-connectivity-content">
                <!-- Harness permissions: always-visible machine-wide ceiling (acceptEdits vs bypassPermissions). -->
                <div v-if="showHarnessPermissions" class="edge-permission-section">
                  <fieldset class="types" :aria-busy="permissionBusy ? 'true' : undefined">
                    <legend class="lbl">Harness permission ceiling</legend>
                    <button
                      type="button"
                      class="type"
                      :class="{ sel: permissionMode === 'acceptEdits' }"
                      :aria-pressed="permissionMode === 'acceptEdits'"
                      :disabled="deleting || permissionBusy"
                      @click="setPermissionMode('acceptEdits')"
                    >
                      <span>
                        <b>Ask before commands (<span class="mono">acceptEdits</span>)</b>
                        <small>Default ceiling. File edits in the workspace run automatically; commands and other tools prompt, even for agents in Auto mode.</small>
                      </span>
                    </button>
                    <button
                      type="button"
                      class="type"
                      :class="{ sel: permissionMode === 'bypassPermissions' }"
                      :aria-pressed="permissionMode === 'bypassPermissions'"
                      :disabled="deleting || permissionBusy"
                      @click="setPermissionMode('bypassPermissions')"
                    >
                      <span>
                        <b>Allow auto-approve (<span class="mono">bypassPermissions</span>)</b>
                        <small>Raises the ceiling so agents in Auto mode run tools without prompting. Agents in Ask or Suggest mode still prompt.</small>
                      </span>
                    </button>
                  </fieldset>
                  <InlineNotification v-if="permissionError" tone="error" :message="permissionError" />
                  <InlineNotification
                    v-if="permissionMode === 'bypassPermissions'"
                    tone="warning"
                    title="Auto-approve ceiling enabled"
                    message="Agents in Auto mode on this edge can run commands and tools without prompting (Ask and Suggest agents still prompt). Only the runner account and working directory isolate turns."
                  />
                  <p class="muted edge-permission-hint">
                    <Loader2 v-if="permissionBusy" :size="14" class="k-spin" aria-hidden="true" />
                    <span v-if="permissionBusy">Updating permission ceiling…</span>
                    <span v-else>Changing the ceiling restarts active harness runners automatically.</span>
                  </p>
                </div>

                <!-- Harness host logins: opt-in per harness on this edge + CLI sign-in commands. -->
                <details v-if="hostAuthHarnesses.length" class="k-resource-technical" :open="anyHostAuthEnabled">
                  <summary class="k-resource-technical__summary">
                    <span class="k-resource-technical__summary-copy">
                      <span class="k-resource-technical__summary-label">Harness host logins</span>
                      <span class="k-resource-technical__summary-context">
                        {{ hostAuthHarnesses.filter(h => h.state === 'ready').length }} signed in · {{ hostAuthHarnesses.filter(h => h.enabled).length }} enabled (opt-in)
                      </span>
                    </span>
                    <ChevronDown class="k-resource-technical__chevron" :size="16" aria-hidden="true" />
                  </summary>
                  <div class="k-resource-technical__body edge-disclosure__body">
                    <InlineNotification v-if="hostAuthError" tone="error" :message="hostAuthError" />
                    <InlineNotification
                      tone="warning"
                      title="Explicit opt-in"
                      message="When enabled for a harness, agents using host login consume this host's cached CLI session in the runner's isolated home and its subscription or billing quota."
                    />
                    <div v-for="item in hostAuthHarnesses" :key="item.name" class="edge-disclosure__body">
                      <div class="edge-connect-actions">
                        <strong>{{ item.label }}</strong>
                        <StatusBadge
                          :status="item.state === 'ready' ? 'Ready' : item.state === 'login_required' ? 'Login required' : 'Disabled'"
                          :tone="item.state === 'ready' ? 'success' : item.state === 'login_required' ? 'warning' : 'muted'"
                        />
                        <button
                          type="button"
                          class="k-btn k-btn--ghost"
                          :disabled="deleting || anyHostAuthBusy"
                          @click="toggleHostAuth(item.name, item.label)"
                        >
                          <Loader2 v-if="hostAuthBusy[item.name]" :size="14" class="k-spin" aria-hidden="true" />
                          {{ item.enabled ? 'Disable host login' : 'Enable host login' }}
                        </button>
                        <button v-if="shell" type="button" class="k-btn k-btn--ghost" :disabled="deleting" @click="openTerminal">
                          <TerminalSquare :size="14" aria-hidden="true" /> Open terminal
                        </button>
                      </div>
                      <template v-if="item.enabled && item.state !== 'ready'">
                        <p class="muted">Sign in once on this host (over SSH or Open terminal above), then the runner reports ready:</p>
                        <Snippet :title="`${item.name} login`" :label="`${item.label} host login command`" :text="`railgrid-agent harness login ${item.name}`" />
                      </template>
                      <template v-else-if="item.enabled && item.state === 'ready'">
                        <p class="muted">{{ item.label }} host login is signed in on this edge. To revoke the cached session on the host:</p>
                        <Snippet :title="`${item.name} logout`" :label="`${item.label} host logout command`" :text="`railgrid-agent harness logout ${item.name}`" />
                      </template>
                    </div>
                  </div>
                </details>
              </div>
            </ResourceSectionCard>

            <ResourceSectionCard
              v-if="showWorkspaceFolders"
              id="edge-workspace-folders"
              eyebrow="Local repositories"
              title="Workspace folders"
              description="Enroll local folders or git repositories that ACP harness threads may work in (isolated git worktree by default, or opt-in direct editing)."
            >
              <template #actions>
                <div class="edge-connect-actions">
                  <button type="button" class="k-btn k-btn--ghost" :disabled="deleting || folderBusy" @click="openAddFolder">
                    Add folder
                  </button>
                  <button v-if="folderRows.length" type="button" class="k-btn k-btn--ghost" :disabled="deleting || folderBusy" @click="openAddFolderSet">
                    Add folder set
                  </button>
                </div>
              </template>

              <div class="edge-disclosure__body">
                <InlineNotification v-if="folderError" tone="error" :message="folderError" />
                <InlineNotification
                  v-if="!allowedFolderRootsConfigured"
                  tone="warning"
                  title="Local folders disabled on this agent"
                  message="Start railgrid-agent with --allowed-folder-roots=/path/to/repos to admit local folders (fail-closed when unset)."
                />

                <div v-if="folderRows.length" class="edge-disclosure__body">
                  <div v-for="row in folderRows" :key="row.spec.id" class="edge-folder-row">
                    <div class="edge-connect-actions">
                      <strong>{{ row.spec.displayName || row.spec.id }}</strong>
                      <span v-if="row.spec.displayName" class="muted mono">{{ row.spec.id }}</span>
                      <StatusBadge
                        :status="row.status?.ready ? 'Ready' : row.status ? 'Rejected' : 'Pending'"
                        :tone="row.status?.ready ? 'success' : row.status ? 'danger' : 'muted'"
                      />
                      <span class="muted">{{ row.spec.defaultMode === 'direct' ? 'direct default' : 'worktree default' }}</span>
                      <span v-if="row.spec.allowDirect" class="muted">· direct allowed</span>
                      <span v-if="row.status?.isGitRepo && row.status.currentBranch" class="muted mono">· {{ row.status.currentBranch }}</span>
                      <span v-else-if="row.status && !row.status.isGitRepo" class="muted">· non-git</span>
                      <button type="button" class="k-btn k-btn--ghost" :disabled="deleting || folderBusy" @click="openEditFolder(row.spec)">Edit</button>
                      <button type="button" class="k-btn k-btn--ghost" :disabled="deleting || folderBusy" @click="removeFolder(row.spec)">Remove</button>
                    </div>
                    <div class="muted mono">{{ row.status?.path || row.spec.path }}</div>
                    <div v-if="row.spec.description" class="muted">{{ row.spec.description }}</div>
                    <InlineNotification v-if="row.status && !row.status.ready && row.status.reason" tone="warning" :message="row.status.reason" />
                  </div>
                </div>
                <p v-else class="muted">No local folders enrolled yet. Threads will use Railgrid scratch workspaces or App Studio Projects.</p>

                <form v-if="folderFormOpen" class="edge-folder-form" @submit.prevent="saveFolder">
                  <div class="edge-folder-form__grid">
                    <label><span>ID</span><input v-model="folderDraft.id" class="k-input mono" :disabled="!!editingFolderID" placeholder="railgrid" required /></label>
                    <label><span>Display name</span><input v-model="folderDraft.displayName" class="k-input" placeholder="Railgrid" /></label>
                    <label><span>Host path</span><input v-model="folderDraft.path" class="k-input mono" placeholder="/home/user/repos/railgrid" required /></label>
                    <label>
                      <span>Default mode</span>
                      <select v-model="folderDraft.defaultMode" class="k-input">
                        <option value="worktree">worktree (isolated per thread)</option>
                        <option value="direct">direct (in-place)</option>
                      </select>
                    </label>
                    <label><span>Description</span><input v-model="folderDraft.description" class="k-input" placeholder="Optional hint for agents and picker" /></label>
                    <label class="edge-folder-form__check"><input v-model="folderDraft.allowDirect" type="checkbox" /> <span>Allow direct in-place editing</span></label>
                  </div>
                  <div class="edge-connect-actions">
                    <button type="submit" class="k-btn k-btn--primary" :disabled="folderBusy">{{ editingFolderID ? 'Update folder' : 'Save folder' }}</button>
                    <button type="button" class="k-btn k-btn--ghost" :disabled="folderBusy" @click="folderFormOpen = false">Cancel</button>
                  </div>
                </form>

                <div v-if="folderSets.length || folderSetFormOpen" class="edge-disclosure__body" style="margin-top: 12px;">
                  <strong>Folder sets</strong>
                  <div v-for="set in folderSets" :key="set.id" class="edge-connect-actions">
                    <strong>{{ set.displayName || set.id }}</strong>
                    <span class="muted mono">{{ set.primaryFolderId }}<template v-if="set.additionalFolderIds?.length"> + {{ set.additionalFolderIds.join(', ') }}</template></span>
                    <button type="button" class="k-btn k-btn--ghost" :disabled="deleting || folderBusy" @click="removeFolderSet(set)">Remove</button>
                  </div>
                  <form v-if="folderSetFormOpen" class="edge-folder-form" @submit.prevent="saveFolderSet">
                    <div class="edge-folder-form__grid">
                      <label><span>Set ID</span><input v-model="folderSetDraft.id" class="k-input mono" placeholder="railgrid-full" required /></label>
                      <label><span>Display name</span><input v-model="folderSetDraft.displayName" class="k-input" placeholder="Railgrid + Providers" /></label>
                      <label>
                        <span>Primary folder</span>
                        <select v-model="folderSetDraft.primaryFolderId" class="k-input">
                          <option v-for="row in folderRows" :key="row.spec.id" :value="row.spec.id">{{ row.spec.displayName || row.spec.id }}</option>
                        </select>
                      </label>
                    </div>
                    <div class="edge-connect-actions">
                      <span class="muted">Sibling folders:</span>
                      <label v-for="row in folderRows.filter(r => r.spec.id !== folderSetDraft.primaryFolderId)" :key="row.spec.id" class="edge-folder-form__check">
                        <input type="checkbox" :checked="folderSetDraft.additionalFolderIds.includes(row.spec.id)" @change="toggleFolderSetSibling(row.spec.id)" />
                        <span>{{ row.spec.displayName || row.spec.id }}</span>
                      </label>
                    </div>
                    <div class="edge-connect-actions">
                      <button type="submit" class="k-btn k-btn--primary" :disabled="folderBusy">Save folder set</button>
                      <button type="button" class="k-btn k-btn--ghost" :disabled="folderBusy" @click="folderSetFormOpen = false">Cancel</button>
                    </div>
                  </form>
                </div>
              </div>
            </ResourceSectionCard>

            <ResourceSectionCard id="edge-technical" eyebrow="Diagnostics" title="Technical details" description="Configuration, health, metadata, and the read-only object snapshot.">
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
