<script setup lang="ts">
// Channels: where agents message you, and where you message them — v1's
// channel connections (views/Connections.vue), now the agents add-on's
// Channel kind. One component, three surfaces: the collection (channels),
// the type-driven create flow (create/channel[/<type>]) and the detail page
// (channels/<name>) with the settings, the credential rotation, the status
// and the test / inbound / OAuth actions. A Slack channel connected with
// OAuth opens the sign-in (the authorize verb) and follows the Channel's
// conditions until the callback has written its token; a Discord bot
// channel shows its GatewayConnected condition; a channel people write on
// lists the chat's slash commands.
//
// A Channel's credential is a Secret in namespace default that the signed-in
// user writes here (labelled for the add-on, api.writeCredential); the
// Channel names it in spec.secretRef. The tool connections v1 listed beside
// channels (GitHub, MCP, web search, HTTP) are the ai add-on's
// ToolConnections and are managed on its pages.
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import { sameDeleteTarget, useTableDeletionFeedback } from '../vue/tableDeletion'
import { AlertCircle, ArrowLeft, ArrowRight, ExternalLink, Link, Megaphone, Plug, Plus, Send, Shuffle, Trash2 } from 'lucide-vue-next'
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { aiPageHref, channelSecretName, followAddonLink, CREDENTIAL_LABEL, CREDENTIAL_NAMESPACE, isNotFound, R, type ApiClient } from '../api'
import { trackAddon } from '@portal/portalkit/telemetry'
import SecretHandoff from '../components/SecretHandoff.vue'
import {
  CHAT_COMMANDS,
  CHANNEL_DEFS,
  channelReceives,
  SLACK_SIGNING_SECRET_FIELD,
  channelInbound,
  connShape,
  endpoint,
  endpointLabel,
  isOAuthChannel,
  isSecretBearingWebhook,
  type ConnField,
  type ConnTypeDef,
} from '../channel-defs'
import { mutate } from '../mutate'
import { confirmDialog } from '@portal/portalkit/confirm'
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableActionButton from '@portal/portalkit/ResourceTableActionButton.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@portal/portalkit/ResourceTableEditButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { TableFilterDefinition } from '@portal/portalkit/table'
import { toast } from '@portal/portalkit/toast'
import type { Route } from '../routes'
import type { AppStore } from '../store'
import type { Channel, Condition } from '../types'
import { useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import { isDeleting, routeHref } from './hrefs'

const COLLECTION_TITLE = 'Channels'

const props = withDefaults(defineProps<{
  store: AppStore; api: ApiClient; createRoute?: boolean; createType?: string; editName?: string
}>(), { createRoute: false, createType: '', editName: '' })
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const hashFor = (route: Route): string => routeHref(props.api, route)
const editRoute = computed(() => !!props.editName)
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const deleteFeedback = useTableDeletionFeedback(() => props.store)
const collectionHeading = ref<HTMLElement | null>(null)
const connMode = ref('')
const reviewing = ref(false)
const choosingType = ref(false)
const stepHeading = ref<HTMLElement | null>(null)
function focusStep(): void { void nextTick(() => stepHeading.value?.focus()) }
function backStep(): void {
  if (reviewing.value) reviewing.value = false
  else choosingType.value = true
  focusStep()
}
function continueCreate(def: ConnTypeDef): void {
  if (createBusy.value) return
  if (reviewing.value) { void create(def); return }
  const missing = requiredMissing(def)
  if (missing) { toast('error', `${missing.label} is required.`); return }
  if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test((createValues.value.name || '').trim())) {
    toast('error', 'Name: use lowercase letters, numbers, and hyphens; start and end with a letter or number.')
    return
  }
  reviewing.value = true
  focusStep()
}
const createBusy = ref(false)
const editBusy = ref(false)
const actionBusy = ref('')
const deletePendingName = ref('')
const deletingName = ref('')
const createValues = ref<Record<string, string>>({})
const editValues = ref<Record<string, string>>({})
const editValuesFor = ref('')
const slackRequestURL = ref('')

const channels = computed(() => { revision.value; return { ...props.store.channels } })
const currentEdit = computed(() => channels.value.data.find(item => item.metadata.name === props.editName))
const editTitle = computed(() => currentEdit.value?.spec.displayName || currentEdit.value?.metadata.name || props.editName)
const editReadError = computed(() => {
  if (!channels.value.error) return null
  return channels.value.hasSnapshot
    ? channels.value.error
    : `Could not load this channel. ${channels.value.error}`
})
const createDef = computed(() => CHANNEL_DEFS.find(def => def.id === props.createType))
const showFirstRun = computed(() => channels.value.loaded && channels.value.data.length === 0 && (!channels.value.error || channels.value.hasSnapshot))
const filters: TableFilterDefinition[] = [
  { key: 'type', label: 'Type', allLabel: 'All types' },
]
const toolConnectionsHref = computed(() => aiPageHref(props.api.ctx, 'tools'))

function ready(item: Channel): Condition | undefined {
  return item.status?.conditions?.find(c => c.type === 'Ready')
}
// problem is the first condition that is False: what keeps the channel from
// working, shown on its row.
function problem(item: Channel): Condition | undefined {
  return (item.status?.conditions ?? []).find(c => c.status === 'False' && c.type !== 'Ready') ?? (ready(item)?.status === 'False' ? ready(item) : undefined)
}
// usedBy is the agent talking on the channel: status.agentRef, else an agent
// whose spec names it (before the reconciler has caught up).
function usedBy(item: Channel): string {
  revision.value
  if (item.status?.agentRef) return item.status.agentRef
  return props.store.agents.data.find(agent => (agent.spec.channels ?? []).some(c => c.channelRef.name === item.metadata.name))?.metadata.name ?? ''
}

const rows = computed<Array<Record<string, unknown>>>(() => {
  revision.value
  return channels.value.data.map(item => ({
    id: item.metadata.name,
    name: `${item.spec.displayName || item.metadata.name} ${item.spec.displayName ? item.metadata.name : ''}`,
    type: connShape(item).typeLabel, endpoint: endpoint(item), agent: usedBy(item), item,
  }))
})
const asChannel = (row: Record<string, unknown>): Channel => row.item as Channel

watch(() => props.createType, () => { createValues.value = {}; connMode.value = ''; reviewing.value = false; choosingType.value = false })
watch([() => props.editName, () => revision.value, () => channels.value.hasSnapshot], () => {
  if (!props.editName || editValuesFor.value === props.editName) return
  if (channels.value.loading || channels.value.error) return
  const item = props.store.channels.data.find(channel => channel.metadata.name === props.editName)
  if (!item) return
  hydrateEdit(item)
}, { immediate: true })

function selectType(def: ConnTypeDef): void {
  choosingType.value = false
  reviewing.value = false
  focusStep()
  emit('navigate', { kind: 'create', resource: 'channel', type: def.id })
}
function setCreateValue(key: string, value: string): void { createValues.value = { ...createValues.value, [key]: value } }
function activeMode(def: ConnTypeDef) { return def.modes?.find(mode => mode.id === (def.modes?.some(item => item.id === connMode.value) ? connMode.value : def.modes?.[0]?.id || '')) }
function fieldsFor(def: ConnTypeDef): ConnField[] {
  return def.modes ? activeMode(def)?.fields || [] : def.fields || []
}
function advancedFor(def: ConnTypeDef): ConnField[] { return [...(def.advanced || []), ...(activeMode(def)?.advanced || [])] }
function requiredMissing(def: ConnTypeDef): ConnField | undefined {
  return [...fieldsFor(def), ...advancedFor(def)].find(field => field.required && !(createValues.value[field.key] || '').trim())
}

// writeSecret adds keys to a channel's Secret without touching the others
// (a rotated token keeps the signing secret), creating the Secret when there
// is none yet. It is written as the signed-in user, with the label the
// add-on's export may read.
async function writeSecret(api: ApiClient, name: string, values: Record<string, string>): Promise<void> {
  if (!Object.keys(values).length) return
  try {
    await api.kube.patch(R.secrets, name, { metadata: { labels: { ...CREDENTIAL_LABEL } }, stringData: values }, { namespace: CREDENTIAL_NAMESPACE, type: 'merge' })
  } catch (e) {
    if (!isNotFound(e)) throw e
    await api.writeCredential(name, values)
  }
}

async function create(def: ConnTypeDef): Promise<void> {
  if (createBusy.value) return
  const authority = captureAuthority()
  const values = Object.fromEntries(Object.entries(createValues.value).map(([key, value]) => [key, value.trim()]))
  const name = values.name
  const mode = activeMode(def)?.id || ''
  const body = def.build(values, mode)
  const needsSecret = Object.keys(body.secret).length > 0 || !!body.oauth
  const secretName = channelSecretName(name)
  createBusy.value = true
  try {
    const result = await mutate(authority.store, {
      run: async () => {
        // The Secret first, so the Channel resolves its credential on its
        // first reconcile.
        if (needsSecret) await authority.api.writeCredential(secretName, body.secret)
        return authority.api.createChannel({
          metadata: { name },
          spec: {
            type: body.type,
            displayName: values.displayName || undefined,
            target: body.target || undefined,
            config: body.config && Object.keys(body.config).length ? body.config : undefined,
            secretRef: needsSecret ? { name: secretName } : undefined,
          },
        })
      },
      success: 'Channel created.',
      failure: 'Create failed',
      reload: ['channels'],
    })
    if (!result || !authorityIsCurrent(authority)) return
    trackAddon(authority.api.ctx, 'channel_connected', { channel: body.type })
    createValues.value = {}
    emit('navigate', { kind: 'edit', resource: 'channel', name }, 'replace')
    if (body.oauth) void oauth(name)
  } finally { createBusy.value = false }
}

function hydrateEdit(item: Channel): void {
  editValuesFor.value = item.metadata.name
  const config = item.spec.config ?? {}
  editValues.value = {
    displayName: item.spec.displayName || '',
    endpoint: isSecretBearingWebhook(item) ? '' : item.spec.target || '',
    host: config.host || '', port: config.port || '', from: config.from || '', username: config.username || '', subject: config.subject || '',
    secret: '', signingSecret: '',
  }
}
// Slack signs Events API requests with the app signing secret and the
// add-on refuses inbound events it cannot verify, so an existing Slack chat
// channel must be able to add or rotate it here. Incoming-webhook Slack
// channels are send-only and never receive events.
function takesSigningSecret(item: Channel): boolean {
  return item.spec.type === 'slack' && !isSecretBearingWebhook(item)
}
// takesSecret: a webhook URL needs no credential, and an OAuth channel's
// token is written by the sign-in.
function takesSecret(item: Channel): boolean {
  return !connShape(item).discordWebhook && !isSecretBearingWebhook(item) && !isOAuthChannel(item)
}
async function saveEdit(item: Channel): Promise<void> {
  if (editBusy.value) return
  const authority = captureAuthority()
  const get = (key: string) => (editValues.value[key] || '').trim()
  const spec: Channel['spec'] = { ...item.spec, displayName: get('displayName') || undefined }
  if (get('endpoint')) spec.target = get('endpoint')
  else if (!isSecretBearingWebhook(item)) spec.target = undefined
  if (item.spec.type === 'smtp') {
    const config: Record<string, string> = { ...(item.spec.config ?? {}) }
    for (const key of ['host', 'port', 'from', 'username', 'subject']) {
      if (get(key)) config[key] = get(key)
      else delete config[key]
    }
    spec.config = Object.keys(config).length ? config : undefined
  }
  const secret: Record<string, string> = {}
  if (takesSecret(item) && get('secret')) secret.token = get('secret')
  if (takesSigningSecret(item) && get('signingSecret')) secret.signing_secret = get('signingSecret')
  const secretName = item.spec.secretRef?.name || channelSecretName(item.metadata.name)
  if (Object.keys(secret).length) spec.secretRef = { name: secretName }
  editBusy.value = true
  try {
    const result = await mutate(authority.store, {
      run: async () => {
        await writeSecret(authority.api, secretName, secret)
        return authority.api.updateChannel({ metadata: item.metadata, spec })
      },
      success: 'Channel updated.',
      failure: 'Update failed',
      reload: ['channels'],
    })
    if (!result || !authorityIsCurrent(authority)) return
    editValuesFor.value = ''; editValues.value = {}
  } finally { editBusy.value = false }
}
async function remove(name: string, fromDetail = false): Promise<void> {
  if (actionBusy.value || deletePendingName.value || deletingName.value) return
  const authority = captureAuthority()
  const lookup = () => authority.store.channels.data.find(item => item.metadata.name === name)
  const target = lookup()
  if (!target || isDeleting(target)) return
  deletePendingName.value = name
  const agent = usedBy(target)
  const ok = await confirmDialog({
    title: `Delete channel “${name}”?`,
    message: agent ? `Agent ${agent} talks on this channel; it will no longer reach you here. The credential Secret is kept.` : 'Agents using this channel will no longer reach you through it. The credential Secret is kept.',
    danger: true,
    confirmLabel: 'Delete',
  })
  deletePendingName.value = ''
  if (!ok || !authorityIsCurrent(authority) || actionBusy.value || deletingName.value) return
  const current = lookup()
  if (!sameDeleteTarget(target, current, item => item.metadata.uid) || !current || isDeleting(current)) return
  deletingName.value = name
  try {
    const done = await mutate(authority.store, {
      run: async () => {
        await authority.api.deleteChannel(name, target.metadata.uid)
        return true
      },
      success: 'Channel deletion requested.',
      failure: 'Delete failed',
      onFailure: () => !authorityIsCurrent(authority) || deleteFeedback.fail(name, 'channel', name, 'The request failed.'),
      reload: ['channels'],
      awaitReload: !fromDetail,
    })
    if (done && authorityIsCurrent(authority)) deleteFeedback.clear(name)
    if (done && fromDetail && authorityIsCurrent(authority)) emit('navigate', { kind: 'menu', menu: 'channels' })
  } finally {
    deletingName.value = ''
  }
}
async function test(name: string): Promise<void> {
  if (actionBusy.value || deletePendingName.value || deletingName.value) return
  const authority = captureAuthority()
  const operation = `test:${name}`
  actionBusy.value = operation
  try {
    const result = await mutate(authority.store, { run: () => authority.api.testChannel(name), failure: `Test of “${name}” failed` })
    if (result && authorityIsCurrent(authority)) {
      if (result.ok) toast('ok', result.message || `Test message sent via ${name}. Check the channel.`)
      else toast('error', `Test of “${name}” failed: ${result.message}`)
    }
  } finally {
    if (actionBusy.value === operation) actionBusy.value = ''
  }
}
async function enableInbound(name: string): Promise<void> {
  if (actionBusy.value || deletePendingName.value || deletingName.value) return
  const authority = captureAuthority()
  const operation = `inbound:${name}`
  actionBusy.value = operation
  try {
    const result = await mutate(authority.store, { run: () => authority.api.enableInbound(name), failure: 'Enable inbound failed', reload: ['channels'] })
    if (result && authorityIsCurrent(authority)) {
      const channel = channels.value.data.find(item => item.metadata.name === name)
      if (channel?.spec.type === 'slack' && result.webhookURL) slackRequestURL.value = result.webhookURL
      toast(result.registered ? 'ok' : 'info', result.note)
    }
  } finally {
    if (actionBusy.value === operation) actionBusy.value = ''
  }
}
watch(() => [props.store, props.api], () => { slackRequestURL.value = '' })
onBeforeUnmount(() => { slackRequestURL.value = '' })
// oauthPending is the channel whose Slack sign-in is open in another tab.
// When the person comes back, the channels are read again until its
// credential resolves (the callback wrote the token), for at most a while.
const oauthPending = ref('')
let oauthDeadline = 0
let oauthTimer = 0
const OAUTH_FOLLOW_MS = 15 * 60_000
function credentialResolved(name: string): boolean {
  const item = props.store.channels.data.find(channel => channel.metadata.name === name)
  return item?.status?.conditions?.find(c => c.type === 'CredentialResolved')?.status === 'True'
}
function refreshForOAuth(): void {
  if (!oauthPending.value) return
  if (Date.now() > oauthDeadline) { stopOAuthFollow(); return }
  void props.store.refresh('channels')
}
function stopOAuthFollow(): void {
  oauthPending.value = ''
  if (oauthTimer) window.clearInterval(oauthTimer)
  oauthTimer = 0
  window.removeEventListener('focus', refreshForOAuth)
}
watch(() => { revision.value; return oauthPending.value && credentialResolved(oauthPending.value) }, resolved => {
  if (!resolved) return
  toast('ok', `Slack connected for ${oauthPending.value}.`)
  stopOAuthFollow()
})
async function oauth(name: string): Promise<void> {
  if (actionBusy.value || deletePendingName.value || deletingName.value) return
  const authority = captureAuthority()
  const operation = `oauth:${name}`
  actionBusy.value = operation
  try {
    const result = await mutate(authority.store, { run: () => authority.api.authorizeChannel(name), failure: 'OAuth connect failed' })
    if (!result || !authorityIsCurrent(authority)) return
    window.open(result.authorizeURL, '_blank', 'noopener')
    toast('info', 'Sign in to Slack in the opened tab. This page shows the channel’s status when it is connected.')
    stopOAuthFollow()
    oauthPending.value = name
    oauthDeadline = Date.now() + OAUTH_FOLLOW_MS
    window.addEventListener('focus', refreshForOAuth)
    oauthTimer = window.setInterval(refreshForOAuth, 10_000)
  } finally {
    if (actionBusy.value === operation) actionBusy.value = ''
  }
}
onBeforeUnmount(stopOAuthFollow)
function gateway(item: Channel): Condition | undefined {
  return item.status?.conditions?.find(c => c.type === 'GatewayConnected')
}
function followLink(event: MouseEvent, navigate: () => void): void {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  navigate()
}
function openCreate(): void { emit('navigate', { kind: 'create', resource: 'channel' }) }
function openEdit(item: Channel): void {
  emit('navigate', { kind: 'edit', resource: 'channel', name: item.metadata.name })
}
function openAgent(name: string): void {
  emit('navigate', { kind: 'agent', name, tab: 'config' })
}
function cancelCreate(): void {
  if (createBusy.value) return
  createValues.value = {}
  emit('navigate', { kind: 'menu', menu: 'channels' })
}
function cancelEdit(): void {
  if (editBusy.value) return
  editValuesFor.value = ''; editValues.value = {}
  emit('navigate', { kind: 'menu', menu: 'channels' })
}
const busyRow = (item: Channel) => !!actionBusy.value || !!deletePendingName.value || !!deletingName.value || isDeleting(item)
</script>

<template>
  <div v-if="createRoute && (!createType || choosingType)" class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="createBusy" @click="cancelCreate"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Channels</button>
    <header class="k-create-header"><h1 ref="stepHeading" class="k-create-title" tabindex="-1">Create channel</h1><p class="k-create-description">Choose where your agents message you — and where you can message them.</p></header>
    <div class="k-create-surface k-create-surface--guided"><div class="agents-connection-primary"><ol class="k-wizard-steps k-wizard-steps--responsive" aria-label="Channel setup progress"><li :aria-current="!createType || choosingType ? 'step' : undefined">Type</li><li :aria-current="createType && !choosingType && !reviewing ? 'step' : undefined">Configure</li><li :aria-current="reviewing ? 'step' : undefined">Review</li></ol><div class="k-create-body agents-connection-body"><div class="agents-conn-picker">
      <div class="agents-conn-group">
        <h2 class="agents-conn-grouphead"><Megaphone :stroke-width="1.75" aria-hidden="true" /> Channels <span class="muted">— Where agents message you — notify + inbound chat.</span></h2>
        <div class="agents-conn-types"><button v-for="definition in CHANNEL_DEFS" :key="definition.id" class="k-btn k-btn--ghost agents-conn-tile" @click="selectType(definition)"><span class="agents-conn-glyph" aria-hidden="true"><Plug :stroke-width="1.75" aria-hidden="true" /></span><span class="agents-conn-name">{{ definition.label }}</span><span class="muted">{{ definition.desc }}</span></button></div>
      </div>
      <p class="agents-hint">Tools agents call during a run — GitHub, MCP servers, web search, HTTP APIs — are tool connections of the AI add-on. <a class="k-dashboard-action" :href="toolConnectionsHref" @click="followAddonLink(api.ctx, 'ai', 'tools', $event)">Manage tool connections <ExternalLink :size="12" :stroke-width="1.75" aria-hidden="true" /></a></p>
    </div></div></div></div>
  </div>
  <div v-else-if="createRoute && !createDef" class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="createBusy" @click="cancelCreate"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Channels</button>
    <header class="k-create-header"><h1 class="k-create-title">Channel type unavailable</h1><p class="k-create-description">That channel type is not available in this version of the Agents add-on.</p></header>
  </div>
  <div v-else-if="createRoute && createDef" class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="createBusy" @click="cancelCreate"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Channels</button>
    <header class="k-create-header"><h1 class="k-create-title">Connect {{ createDef.label }}</h1><p class="k-create-description">{{ createDef.desc }}</p></header>
    <form class="agents-conn-form agents-guided-form k-create-surface k-create-surface--guided" :aria-busy="createBusy" @submit.prevent="continueCreate(createDef)">
      <div class="agents-connection-workbench"><div class="agents-connection-primary">
      <ol class="k-wizard-steps k-wizard-steps--responsive" aria-label="Channel setup progress"><li :aria-current="!createType || choosingType ? 'step' : undefined">Type</li><li :aria-current="createType && !choosingType && !reviewing ? 'step' : undefined">Configure</li><li :aria-current="reviewing ? 'step' : undefined">Review</li></ol>
      <div class="k-create-body agents-connection-body"><div class="k-create-fields agents-resource-fields">
        <h2 ref="stepHeading" class="agents-form-step-title" tabindex="-1">{{ reviewing ? 'Review channel' : 'Configure channel' }}</h2>
        <div v-show="!reviewing" class="agents-connection-fields">

        <details v-if="createDef.setup" class="agents-setup" open><summary>Before you start — setup steps</summary><ol><li v-for="step in createDef.setup" :key="step" v-html="step" /></ol></details>
        <label><span class="agents-field-label">Name *</span><input class="k-input" name="name" aria-label="Name" aria-describedby="agents-channel-create-name-hint" required pattern="[a-z0-9]([a-z0-9-]*[a-z0-9])?" :placeholder="`my-${createDef.id}`" autocomplete="off" :value="createValues.name || ''" :disabled="createBusy" @input="setCreateValue('name', ($event.target as HTMLInputElement).value)" /><span id="agents-channel-create-name-hint" class="agents-hint">A short id you'll reference from agents.</span></label>
        <label><span class="agents-field-label">Display name</span><input class="k-input" name="displayName" aria-label="Display name" placeholder="optional" autocomplete="off" :value="createValues.displayName || ''" :disabled="createBusy" @input="setCreateValue('displayName', ($event.target as HTMLInputElement).value)" /></label>
        <fieldset v-if="createDef.modes" class="agents-cap-fs agents-resource-fieldset"><legend>Authentication mode</legend><div class="agents-modeseg"><button v-for="mode in createDef.modes" :key="mode.id" type="button" :class="['k-btn k-btn--ghost agents-modebtn', { sel: mode.id === activeMode(createDef)?.id }]" :disabled="createBusy" :aria-pressed="mode.id === activeMode(createDef)?.id" @click="connMode = mode.id">{{ mode.label }}</button></div></fieldset>
        <label v-for="field in fieldsFor(createDef)" :key="field.key"><span class="agents-field-label">{{ field.label }}{{ field.required ? ' *' : '' }}</span><input class="k-input" :name="field.key" :aria-label="field.label" :aria-describedby="field.hint ? `agents-channel-create-${field.key}-hint` : undefined" :type="field.password ? 'password' : 'text'" :placeholder="field.placeholder || ''" :required="field.required" autocomplete="off" :value="createValues[field.key] || ''" :disabled="createBusy" @input="setCreateValue(field.key, ($event.target as HTMLInputElement).value)" /><span v-if="field.hint" :id="`agents-channel-create-${field.key}-hint`" class="agents-hint">{{ field.hint }}</span></label>
        <details v-if="advancedFor(createDef).length" class="agents-adv"><summary>Advanced</summary><label v-for="field in advancedFor(createDef)" :key="field.key"><span class="agents-field-label">{{ field.label }}{{ field.required ? ' *' : '' }}</span><input class="k-input" :name="field.key" :aria-label="field.label" :aria-describedby="field.hint ? `agents-channel-create-${field.key}-hint` : undefined" :type="field.password ? 'password' : 'text'" :placeholder="field.placeholder || ''" :required="field.required" autocomplete="off" :value="createValues[field.key] || ''" :disabled="createBusy" @input="setCreateValue(field.key, ($event.target as HTMLInputElement).value)" /><span v-if="field.hint" :id="`agents-channel-create-${field.key}-hint`" class="agents-hint">{{ field.hint }}</span></label></details>
        </div>
        <dl v-if="reviewing" class="agents-connection-review">
          <div><dt>Name</dt><dd><code>{{ createValues.name }}</code></dd></div>
          <div><dt>Type</dt><dd>{{ createDef.label }}</dd></div>
          <div v-if="activeMode(createDef)"><dt>Authentication</dt><dd>{{ activeMode(createDef)?.label }}</dd></div>
          <div><dt>Configuration</dt><dd>Details entered. Credentials and endpoint values are hidden here.</dd></div>
          <div><dt>Credential</dt><dd>Stored in Secret <code>{{ channelSecretName(createValues.name || '') }}</code> in this workspace.</dd></div>
        </dl>
        <p v-if="reviewing" class="agents-hint">Create the channel, then bind it to an agent under Channels in the agent's Config. OAuth channels open the sign-in after creation.</p>
      </div></div>
      <div class="k-create-actions agents-connection-actions"><button type="button" class="k-btn k-btn--text agents-step-back" :disabled="createBusy" @click="backStep"><ArrowLeft :size="14" aria-hidden="true" /> Back</button><button type="button" class="k-btn k-btn--ghost secondary" :disabled="createBusy" @click="cancelCreate">Cancel</button><button class="k-btn k-btn--primary" type="submit" :disabled="createBusy">{{ createBusy ? 'Creating…' : reviewing ? 'Create channel' : 'Continue' }}</button></div>
      </div>
      <aside class="agents-connection-guidance"><CreateGuidance title="Before you create" description="Credentials are stored as a Secret in this workspace and are not shown after creation. An agent talks on this channel once you add it to the agent's channels." /></aside>
      </div>
    </form>
  </div>
  <div v-else-if="editRoute" class="agents-detail">
    <ResourceBackLink :href="hashFor({ kind: 'menu', menu: 'channels' })" :disabled="editBusy" @back="cancelEdit">Channels</ResourceBackLink>
    <ResourcePage
      :title="editTitle"
      kind="Channel"
      subtitle="Update this channel without exposing its stored credential."
      :loaded="channels.hasSnapshot && (editValuesFor === editName || (!channels.loading && !channels.error))"
      :loading="channels.loading"
      :error="editReadError"
      :stale="channels.hasSnapshot && !!channels.error"
      retryable
      @retry="store.refresh('channels')"
    >
      <template v-if="currentEdit && editTitle !== currentEdit.metadata.name" #meta><code>{{ currentEdit.metadata.name }}</code></template>
      <template v-if="currentEdit" #status><span class="muted">{{ connShape(currentEdit).typeLabel }}</span></template>
      <template v-if="currentEdit" #actions>
        <button type="button" class="k-btn k-btn--ghost secondary" :aria-disabled="!!deletingName || editBusy || isDeleting(currentEdit) || undefined" :aria-busy="!!deletingName || isDeleting(currentEdit) || undefined" @click="remove(currentEdit.metadata.name, true)"><Trash2 :stroke-width="1.75" aria-hidden="true" /> {{ deletingName === currentEdit.metadata.name ? 'Deleting…' : 'Delete' }}</button>
      </template>
      <template #body>
        <div v-if="!currentEdit" class="k-card agents-state agents-state-empty" role="status">
          Channel “{{ editName }}” was not found in {{ channels.error ? 'the last loaded workspace snapshot' : 'this workspace' }}.
        </div>
        <template v-else>
          <ResourceDeleteFailure
            v-if="editName && deleteFeedback.failures.value[editName]"
            v-bind="deleteFeedback.failures.value[editName]"
            retry-hint="Use Delete to try again."
            @dismiss="deleteFeedback.clear(editName)"
          />
          <SecretHandoff v-if="slackRequestURL" :value="slackRequestURL" label="Slack request URL" copy-label="Copy Slack request URL" @cleared="slackRequestURL = ''" />
          <ResourceSectionCard title="Status" description="Whether the channel can deliver, who talks on it, and where chat comes in.">
            <dl class="agents-delivery-meta">
              <dt>Agent</dt>
              <dd><a v-if="usedBy(currentEdit)" class="k-dashboard-action" :href="hashFor({ kind: 'agent', name: usedBy(currentEdit), tab: 'config' })" @click="followLink($event, () => openAgent(usedBy(currentEdit!)))">{{ usedBy(currentEdit) }}</a><span v-else class="muted">Not bound to an agent yet</span></dd>
              <dt>Inbound</dt>
              <dd>{{ channelInbound(currentEdit).note }}</dd>
              <template v-if="connShape(currentEdit).discordBot">
                <dt>Gateway</dt>
                <dd>
                  <StatusBadge v-if="gateway(currentEdit)" :status="gateway(currentEdit)!.status === 'True' ? 'Connected' : (gateway(currentEdit)!.reason || 'Not connected')" :tone="gateway(currentEdit)!.status === 'True' ? 'success' : 'warning'" />
                  <span v-else class="muted">Not reported yet: the gateway opens once the channel has a bot token and an agent talks on it.</span>
                  <span v-if="gateway(currentEdit)?.message" class="agents-hint"> {{ gateway(currentEdit)!.message }}</span>
                </dd>
              </template>
              <template v-if="isOAuthChannel(currentEdit)">
                <dt>Slack sign-in</dt>
                <dd>
                  <template v-if="oauthPending === currentEdit.metadata.name">Waiting for the sign-in to finish in the other tab…</template>
                  <template v-else-if="credentialResolved(currentEdit.metadata.name)">Connected: the bot token is stored.</template>
                  <template v-else>Not connected yet. Use <strong>Connect with Slack</strong>.</template>
                </dd>
              </template>
            </dl>
            <ConditionsPanel :conditions="currentEdit.status?.conditions ?? []" :generation="currentEdit.metadata.generation" :observed-generation="currentEdit.status?.observedGeneration" empty-text="The add-on has not reported on this channel yet." :show-title="false" />
            <div class="agents-form-actions">
              <button type="button" class="k-btn k-btn--ghost secondary" :disabled="busyRow(currentEdit)" :aria-busy="actionBusy === `test:${currentEdit.metadata.name}` || undefined" @click="test(currentEdit.metadata.name)"><Send :stroke-width="1.75" aria-hidden="true" /> {{ actionBusy === `test:${currentEdit.metadata.name}` ? 'Sending…' : 'Send a test message' }}</button>
              <button v-if="channelInbound(currentEdit).canEnable" type="button" class="k-btn k-btn--ghost secondary" :disabled="busyRow(currentEdit)" :aria-busy="actionBusy === `inbound:${currentEdit.metadata.name}` || undefined" @click="enableInbound(currentEdit.metadata.name)"><Shuffle :stroke-width="1.75" aria-hidden="true" /> {{ actionBusy === `inbound:${currentEdit.metadata.name}` ? 'Enabling…' : 'Enable inbound chat' }}</button>
              <button v-if="isOAuthChannel(currentEdit)" type="button" class="k-btn k-btn--ghost secondary" :disabled="busyRow(currentEdit)" :aria-busy="actionBusy === `oauth:${currentEdit.metadata.name}` || undefined" @click="oauth(currentEdit.metadata.name)"><Link :stroke-width="1.75" aria-hidden="true" /> {{ actionBusy === `oauth:${currentEdit.metadata.name}` ? 'Connecting…' : 'Connect with Slack' }}</button>
            </div>
          </ResourceSectionCard>
          <ResourceSectionCard v-if="channelReceives(currentEdit)" title="Chat commands" description="Write these on the channel; the agent answers at once, without the model.">
            <dl class="agents-chat-commands">
              <template v-for="item in CHAT_COMMANDS" :key="item.command">
                <dt><code>{{ item.command }}</code></dt>
                <dd>{{ item.description }}</dd>
              </template>
            </dl>
            <p class="agents-hint">An answer given here is recorded as resolved by the channel and its sender.</p>
          </ResourceSectionCard>
          <ResourceSectionCard title="Channel settings" description="Change the destination or display name, or rotate the stored credential.">
            <form class="agents-conn-form agents-resource-edit-form" :aria-busy="editBusy" @submit.prevent="saveEdit(currentEdit)">
              <div class="k-create-body k-create-fields agents-resource-fields">
                <label><span class="agents-field-label">Display name</span><input v-model="editValues.displayName" class="k-input" name="displayName" :placeholder="currentEdit.metadata.name" :disabled="editBusy" /></label>
                <label><span class="agents-field-label">{{ isSecretBearingWebhook(currentEdit) ? 'Replacement webhook URL' : endpointLabel(currentEdit) }}</span><input v-model="editValues.endpoint" class="k-input" name="endpoint" :aria-label="isSecretBearingWebhook(currentEdit) ? 'Replacement webhook URL' : endpointLabel(currentEdit)" :aria-describedby="isSecretBearingWebhook(currentEdit) ? 'agents-channel-edit-endpoint-hint' : undefined" :placeholder="isSecretBearingWebhook(currentEdit) ? 'Configured — leave blank to keep it' : ''" :disabled="editBusy" /><span v-if="isSecretBearingWebhook(currentEdit)" id="agents-channel-edit-endpoint-hint" class="agents-hint">Configured; leave blank to keep the current destination.</span></label>
                <template v-if="currentEdit.spec.type === 'smtp'">
                  <div class="agents-grid2">
                    <label><span class="agents-field-label">SMTP host</span><input v-model="editValues.host" class="k-input" name="host" placeholder="smtp.gmail.com" :disabled="editBusy" /></label>
                    <label><span class="agents-field-label">Port</span><input v-model="editValues.port" class="k-input" name="port" placeholder="587" :disabled="editBusy" /></label>
                    <label><span class="agents-field-label">From address</span><input v-model="editValues.from" class="k-input" name="from" placeholder="agent@example.com" :disabled="editBusy" /></label>
                    <label><span class="agents-field-label">Username</span><input v-model="editValues.username" class="k-input" name="username" placeholder="(defaults to the From address)" :disabled="editBusy" /></label>
                  </div>
                  <label><span class="agents-field-label">Subject</span><input v-model="editValues.subject" class="k-input" name="subject" placeholder="Message from your agent" :disabled="editBusy" /></label>
                </template>
                <p v-if="isOAuthChannel(currentEdit)" class="agents-hint">This is an OAuth channel — use <strong>Connect with Slack</strong> above to re-authorize. Client credentials aren't edited here.</p>
                <label v-else-if="takesSecret(currentEdit)"><span class="agents-field-label">New {{ connShape(currentEdit).discordBot ? 'bot token' : currentEdit.spec.type === 'smtp' ? 'password' : 'token' }}</span><input v-model="editValues.secret" class="k-input" name="secret" :aria-label="connShape(currentEdit).discordBot ? 'New bot token' : 'New secret / token'" aria-describedby="agents-channel-edit-secret-hint" type="password" placeholder="leave blank to keep the current one" autocomplete="off" :disabled="editBusy" /><span id="agents-channel-edit-secret-hint" class="agents-hint">Only set this to rotate the credential. It is written to Secret <code>{{ currentEdit.spec.secretRef?.name || channelSecretName(currentEdit.metadata.name) }}</code>.</span></label>
                <label v-if="takesSigningSecret(currentEdit)"><span class="agents-field-label">{{ SLACK_SIGNING_SECRET_FIELD.label }}</span><input v-model="editValues.signingSecret" class="k-input" name="signingSecret" :aria-label="SLACK_SIGNING_SECRET_FIELD.label" aria-describedby="agents-channel-edit-signing-secret-hint" type="password" placeholder="leave blank to keep the current one" autocomplete="off" :disabled="editBusy" /><span id="agents-channel-edit-signing-secret-hint" class="agents-hint">{{ SLACK_SIGNING_SECRET_FIELD.hint }}</span></label>
              </div>
              <div class="k-create-actions"><button type="button" class="k-btn k-btn--ghost secondary" :disabled="editBusy" @click="cancelEdit">Cancel</button><button class="k-btn k-btn--primary" type="submit" :disabled="editBusy">{{ editBusy ? 'Saving…' : 'Save changes' }}</button></div>
            </form>
          </ResourceSectionCard>
        </template>
      </template>
    </ResourcePage>
  </div>
  <div v-else class="agents-menu">
    <ResourcePage :title="COLLECTION_TITLE" variant="collection" :aria-label="COLLECTION_TITLE">
      <template #header>
        <div class="k-resource-page__heading">
          <h1 class="k-resource-page__title" ref="collectionHeading" tabindex="-1" data-channels-heading>{{ COLLECTION_TITLE }}</h1>
          <p class="k-resource-page__subtitle">Channels are where agents message you — Telegram, Slack, Discord or email — and where you can chat with them.</p>
        </div>
        <div v-if="!showFirstRun" class="k-resource-page__header-side">
          <div class="k-resource-page__actions">
            <a class="k-btn k-btn--primary" :href="hashFor({ kind: 'create', resource: 'channel' })" @click="followLink($event, openCreate)"><Plus :stroke-width="1.75" aria-hidden="true" /> New channel</a>
          </div>
        </div>
      </template>
      <div class="agents-panel">
        <SecretHandoff v-if="slackRequestURL" :value="slackRequestURL" label="Slack request URL" copy-label="Copy Slack request URL" @cleared="slackRequestURL = ''" />
        <ResourceDeleteFailure
          v-for="(failure, key) in deleteFeedback.failures.value"
          :key="key"
          v-bind="failure"
          :return-focus="collectionHeading"
          @dismiss="deleteFeedback.clear(String(key))"
        />
        <template v-if="showFirstRun">
          <div v-if="channels.error" class="agents-stale" role="status">
            <AlertCircle aria-hidden="true" /> Showing the last loaded channels. {{ channels.error }}
            <button class="k-btn k-btn--ghost" type="button" :disabled="channels.loading" @click="store.refresh('channels')">{{ channels.loading ? 'Retrying…' : 'Retry' }}</button>
          </div>
          <FirstRunGuide title="Connect a channel" description="Add a Telegram, Slack, Discord or email channel once, then let an agent talk on it." primary-label="Create channel" :steps="[]"><template #icon><Megaphone :stroke-width="1.75" aria-hidden="true" /></template><template #actions><a class="k-btn k-btn--primary" :href="hashFor({ kind: 'create', resource: 'channel' })" @click="followLink($event, openCreate)">Create channel <ArrowRight :stroke-width="1.75" aria-hidden="true" /></a></template></FirstRunGuide>
        </template>
        <ResourceTable v-else :columns="[{ key: 'name', label: 'Name', primary: true }, { key: 'type', label: 'Type' }, { key: 'endpoint', label: 'Destination' }, { key: 'agent', label: 'Agent' }, { key: 'actions', label: '', ariaLabel: 'Actions' }]" :rows="rows" row-key="id" aria-label="Channels" :loaded="channels.hasSnapshot" :loading="channels.loading" :error="channels.error" :stale="channels.hasSnapshot && !!channels.error" retryable searchable search-placeholder="Search channels…" :search-keys="['name', 'type', 'endpoint', 'agent']" :filters="filters" paginated :interactive="false" @retry="store.refresh('channels')">
          <template #name="{ row }"><a v-if="!busyRow(asChannel(row))" class="k-btn k-btn--ghost k-table-resource-link" :href="hashFor({ kind: 'edit', resource: 'channel', name: asChannel(row).metadata.name })" :title="asChannel(row).metadata.name" @click="followLink($event, () => openEdit(asChannel(row)))">{{ asChannel(row).spec.displayName || asChannel(row).metadata.name }}</a><span v-else class="agents-resource-name" :title="asChannel(row).metadata.name">{{ asChannel(row).spec.displayName || asChannel(row).metadata.name }}</span><code v-if="asChannel(row).spec.displayName" class="agents-resource-id">{{ asChannel(row).metadata.name }}</code><StatusBadge v-if="deletingName === asChannel(row).metadata.name || isDeleting(asChannel(row))" status="Deleting" tone="warning" /><StatusBadge v-else-if="problem(asChannel(row))" class="agents-badge" :status="problem(asChannel(row))?.reason || 'Not ready'" tone="warning" :title="problem(asChannel(row))?.message" /></template>
          <template #type="{ row }"><span class="k-badge k-badge--muted k-badge--label agents-badge">{{ connShape(asChannel(row)).typeLabel }}</span></template>
          <template #endpoint="{ row }"><span class="agents-resource-endpoint" :title="endpoint(asChannel(row))">{{ endpoint(asChannel(row)) || '—' }}</span></template>
          <template #agent="{ row }"><a v-if="row.agent" class="k-dashboard-action" :href="hashFor({ kind: 'agent', name: String(row.agent), tab: 'config' })" @click="followLink($event, () => openAgent(String(row.agent)))">{{ row.agent }}</a><StatusBadge v-else class="agents-badge" status="not bound to an agent" tone="muted" /></template>
          <template #actions="{ row }"><ResourceTableEditButton :label="`Edit channel ${asChannel(row).metadata.name}`" :disabled="busyRow(asChannel(row))" @click="openEdit(asChannel(row))" /><ResourceTableActionButton :icon="Send" tone="accent" :label="`Send a test message via ${asChannel(row).metadata.name}`" :busy-label="`Sending a test message via ${asChannel(row).metadata.name}…`" :busy="actionBusy === `test:${asChannel(row).metadata.name}`" :disabled="busyRow(asChannel(row))" @click="test(asChannel(row).metadata.name)" /><ResourceTableActionButton v-if="channelInbound(asChannel(row)).canEnable" :icon="Shuffle" :label="`Enable inbound chat for ${asChannel(row).metadata.name}`" :busy-label="`Enabling inbound chat for ${asChannel(row).metadata.name}…`" :busy="actionBusy === `inbound:${asChannel(row).metadata.name}`" :disabled="busyRow(asChannel(row))" @click="enableInbound(asChannel(row).metadata.name)" /><ResourceTableActionButton v-if="isOAuthChannel(asChannel(row))" :icon="Link" tone="accent" :label="`Connect OAuth for ${asChannel(row).metadata.name}`" :busy-label="`Connecting OAuth for ${asChannel(row).metadata.name}…`" :busy="actionBusy === `oauth:${asChannel(row).metadata.name}`" :disabled="busyRow(asChannel(row))" @click="oauth(asChannel(row).metadata.name)" /><ResourceTableDeleteButton :label="`Delete channel ${asChannel(row).metadata.name}`" :busy-label="`Deleting channel ${asChannel(row).metadata.name}…`" :busy="deletingName === asChannel(row).metadata.name || isDeleting(asChannel(row))" :disabled="!!actionBusy || (!!deletePendingName && deletePendingName !== asChannel(row).metadata.name) || !!deletingName" @click="remove(asChannel(row).metadata.name)" /></template>
        </ResourceTable>
        <p class="agents-hint">Looking for GitHub, HTTP APIs, MCP or web search? Those are tool connections of the AI add-on. <a class="k-dashboard-action" :href="toolConnectionsHref" @click="followAddonLink(api.ctx, 'ai', 'tools', $event)">Manage tool connections <ExternalLink :size="12" :stroke-width="1.75" aria-hidden="true" /></a></p>
      </div>
    </ResourcePage>
  </div>
</template>
