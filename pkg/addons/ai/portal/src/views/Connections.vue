<!-- Ported from v1's Connections.vue, the tool half: the list (kind, type,
     endpoint, readiness), creating one in v1's three steps (type, configure
     with the type's own fields from conn-defs.ts, review), and one
     connection's page: its settings, rotating its credential, who may use it
     and its health. v1's channels (Slack, Telegram, …) belong to the agents
     add-on, not here. -->
<script setup lang="ts">
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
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
import { ArrowLeft, ArrowRight, Check, Globe, Loader2, Plug, Plus, Search, Trash2, Wrench, type LucideIcon } from 'lucide-vue-next'
import { computed, nextTick, ref, watch } from 'vue'
import { api, errorMessage } from '../api'
import AccessSection from '../components/AccessSection.vue'
import { activeMode, advancedFor, CONN_DEFS, connDef, fieldsFor, missingFields, type ConnTypeDef } from '../conn-defs'
import { isValidEndpoint } from '../endpoint'
import { addonHref } from '../links'
import type { ToolConnection } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ view: 'list' | 'create' | 'detail'; name?: string; type?: string }>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean] }>()

const NAME = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const GLYPHS: Record<string, LucideIcon> = { github: Plug, mcp: Wrench, websearch: Search, http: Globe }

const connections = useRead(() => api.listToolConnections(), list => list.some(c => c.ready === undefined), ['toolconnections'])
const deleting = ref<string | null>(null)
const actionError = ref<string | null>(null)

function statusOf(c: ToolConnection): { label: string; tone: 'success' | 'danger' | 'muted' } {
  if (c.ready === true) return { label: 'Ready', tone: 'success' }
  if (c.ready === false) return { label: c.reason === 'SecretUnresolved' || c.reason === 'SecretIncomplete' ? 'Needs credential' : 'Needs attention', tone: 'danger' }
  return { label: 'Checking…', tone: 'muted' }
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
  credential: c.secretName ? 'Stored' : 'None',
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
  const ok = await confirmDialog({ title: `Delete connection “${c.displayName || c.name}”?`, message: 'Agents and apps using this connection will lose access through it. Its stored credential is deleted with it.', danger: true, confirmLabel: 'Delete' })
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

// ---- create ---------------------------------------------------------------
const createDef = computed(() => connDef(props.type))
const connMode = ref('')
const reviewing = ref(false)
const createValues = ref<Record<string, string>>({})
const createBusy = ref(false)
const createError = ref('')
const stepHeading = ref<HTMLElement | null>(null)
watch(() => props.type, () => { createValues.value = {}; connMode.value = ''; reviewing.value = false; createError.value = '' })
function focusStep() { void nextTick(() => stepHeading.value?.focus()) }
function setCreateValue(key: string, value: string) { createValues.value = { ...createValues.value, [key]: value } }
function selectType(def: ConnTypeDef) { emit('navigate', `create/tool/${def.id}`) }

function validateCreate(def: ConnTypeDef): boolean {
  createError.value = ''
  const values = createValues.value
  const mode = activeMode(def, connMode.value)?.id ?? ''
  if (!NAME.test((values.name ?? '').trim())) { createError.value = 'Name: use lowercase letters, numbers and hyphens.'; return false }
  if ((connections.value.value ?? []).some(c => c.name === values.name.trim())) { createError.value = 'A connection with this name already exists. Choose another name.'; return false }
  const missing = missingFields(def, mode, values)
  if (missing.length) { createError.value = `Fill in ${missing.join(', ')}.`; return false }
  const url = (values.url ?? '').trim()
  if (url && !isValidEndpoint(url)) { createError.value = 'Enter a valid HTTP or HTTPS URL, without credentials, a query or a fragment.'; return false }
  return true
}

async function continueCreate(def: ConnTypeDef) {
  if (createBusy.value) return
  if (!reviewing.value) {
    if (!validateCreate(def)) return
    reviewing.value = true
    focusStep()
    return
  }
  const values = Object.fromEntries(Object.entries(createValues.value).map(([key, value]) => [key, value.trim()]))
  const body = def.build(values, activeMode(def, connMode.value)?.id ?? '')
  createBusy.value = true
  try {
    await api.createToolConnection(values.name, { ...body, displayName: values.displayName || undefined })
    toast('info', 'Connection created.')
    createValues.value = {}
    emit('navigate', `tools/${encodeURIComponent(values.name)}`, true)
  } catch (e) {
    createError.value = errorMessage(e)
    reviewing.value = false
  } finally {
    createBusy.value = false
  }
}
function backStep() {
  if (reviewing.value) { reviewing.value = false; focusStep() }
  else emit('navigate', 'create/tool')
}
function cancelCreate() {
  if (!createBusy.value) emit('navigate', 'tools', true)
}

// ---- detail ---------------------------------------------------------------
const detail = useRead(() => props.view === 'detail' && props.name ? api.getToolConnection(props.name) : Promise.resolve(null), c => !!c && c.ready === undefined, props.view === 'detail' ? ['toolconnections'] : [])
const current = computed(() => detail.value.value)
const notFound = computed(() => !!detail.error.value && /not found/i.test(detail.error.value))
const editValues = ref({ displayName: '', url: '', token: '' })
const hydratedFor = ref('')
const editBusy = ref(false)
const editError = ref('')
watch(current, c => {
  if (!c || hydratedFor.value === c.name) return
  hydratedFor.value = c.name
  editValues.value = { displayName: c.displayName ?? '', url: c.url ?? '', token: '' }
})
const editChanged = computed(() => !!current.value && (editValues.value.token.trim() !== '' || editValues.value.displayName.trim() !== (current.value.displayName ?? '') || editValues.value.url.trim() !== (current.value.url ?? '')))
const urlLabel = computed(() => {
  const c = current.value
  if (!c) return 'Endpoint URL'
  if (c.type === 'github') return 'MCP endpoint (GitHub Enterprise only)'
  if (c.type === 'websearch') return 'SearXNG URL (empty for the Brave API)'
  return c.type === 'mcp' ? 'Server endpoint' : 'Base URL'
})

async function saveEdit() {
  const c = current.value
  if (!c || editBusy.value) return
  editError.value = ''
  const url = editValues.value.url.trim()
  if ((c.type === 'mcp' || c.type === 'http') && !url) { editError.value = `${urlLabel.value} is required.`; return }
  if (url && !isValidEndpoint(url)) { editError.value = 'Enter a valid HTTP or HTTPS URL, without credentials, a query or a fragment.'; return }
  editBusy.value = true
  try {
    await api.updateToolConnection(c, { displayName: editValues.value.displayName.trim(), url, token: editValues.value.token.trim() || undefined })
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
  <!-- create: choose the type -->
  <div v-if="view === 'create' && !createDef" class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" @click="cancelCreate"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Tool connections</button>
    <header class="k-create-header"><h1 class="k-create-title" tabindex="-1">Create connection</h1><p class="k-create-description">Choose the tool or external service you want agents and apps to use.</p></header>
    <InlineNotification v-if="type" tone="warning" :message="`There is no connection type “${type}”. Choose one below.`" />
    <div class="k-create-surface k-create-surface--guided">
      <div class="ai-connection-primary">
        <ol class="ai-wizard-steps" aria-label="Connection setup progress"><li aria-current="step">Type</li><li>Configure</li><li>Review</li></ol>
        <div class="k-create-body">
          <div class="ai-conn-types">
            <button v-for="definition in CONN_DEFS" :key="definition.id" type="button" class="k-btn k-btn--ghost ai-conn-tile" @click="selectType(definition)">
              <span class="ai-conn-glyph" aria-hidden="true"><component :is="GLYPHS[definition.id] ?? Plug" :stroke-width="1.75" /></span>
              <span class="ai-conn-name">{{ definition.label }}</span>
              <span class="ai-muted">{{ definition.desc }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>

  <!-- create: configure, review -->
  <div v-else-if="view === 'create' && createDef" class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="createBusy" @click="cancelCreate"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Tool connections</button>
    <header class="k-create-header"><h1 class="k-create-title">Connect {{ createDef.label }}</h1><p class="k-create-description">{{ createDef.desc }}</p></header>
    <form class="k-create-surface k-create-surface--guided" :aria-busy="createBusy" novalidate @submit.prevent="continueCreate(createDef)">
      <div class="k-create-body k-create-body--guided">
        <div class="ai-connection-primary">
          <ol class="ai-wizard-steps" aria-label="Connection setup progress"><li>Type</li><li :aria-current="!reviewing ? 'step' : undefined">Configure</li><li :aria-current="reviewing ? 'step' : undefined">Review</li></ol>
          <div class="k-create-fields">
            <h2 ref="stepHeading" class="ai-step-title" tabindex="-1">{{ reviewing ? 'Review connection' : 'Configure connection' }}</h2>
            <div v-show="!reviewing" class="ai-connection-fields">
              <details v-if="createDef.setup" class="ai-setup" open><summary>Before you start — setup steps</summary><ol><li v-for="step in createDef.setup" :key="step">{{ step }}</li></ol></details>
              <label class="ai-field"><span>Name *</span><input class="k-input ai-mono" name="name" required :placeholder="`my-${createDef.id}`" autocomplete="off" :value="createValues.name || ''" :disabled="createBusy" aria-describedby="ai-conn-name-hint" @input="setCreateValue('name', ($event.target as HTMLInputElement).value)" /><span id="ai-conn-name-hint" class="ai-hint">A short id agents and apps reference.</span></label>
              <label class="ai-field"><span>Display name</span><input class="k-input" name="displayName" :placeholder="createDef.label" autocomplete="off" :value="createValues.displayName || ''" :disabled="createBusy" @input="setCreateValue('displayName', ($event.target as HTMLInputElement).value)" /></label>
              <fieldset v-if="createDef.modes" class="ai-fieldset"><legend>Mode</legend>
                <div class="ai-modeseg"><button v-for="mode in createDef.modes" :key="mode.id" type="button" class="k-btn k-btn--ghost ai-modebtn" :class="{ sel: mode.id === activeMode(createDef, connMode)?.id }" :disabled="createBusy" :aria-pressed="mode.id === activeMode(createDef, connMode)?.id" @click="connMode = mode.id">{{ mode.label }}</button></div>
              </fieldset>
              <label v-for="field in fieldsFor(createDef, connMode)" :key="field.key" class="ai-field"><span>{{ field.label }}{{ field.required ? ' *' : '' }}</span><input class="k-input" :class="{ 'ai-mono': !field.password }" :name="field.key" :type="field.password ? 'password' : 'text'" :placeholder="field.placeholder || ''" :required="field.required" autocomplete="off" :value="createValues[field.key] || ''" :disabled="createBusy" :aria-describedby="field.hint ? `ai-conn-${field.key}-hint` : undefined" @input="setCreateValue(field.key, ($event.target as HTMLInputElement).value)" /><span v-if="field.hint" :id="`ai-conn-${field.key}-hint`" class="ai-hint">{{ field.hint }}</span></label>
              <details v-if="advancedFor(createDef, connMode).length" class="ai-advanced"><summary>Advanced</summary>
                <label v-for="field in advancedFor(createDef, connMode)" :key="field.key" class="ai-field"><span>{{ field.label }}</span><input class="k-input ai-mono" :name="field.key" :type="field.password ? 'password' : 'text'" :placeholder="field.placeholder || ''" autocomplete="off" :value="createValues[field.key] || ''" :disabled="createBusy" @input="setCreateValue(field.key, ($event.target as HTMLInputElement).value)" /><span v-if="field.hint" class="ai-hint">{{ field.hint }}</span></label>
              </details>
            </div>
            <dl v-if="reviewing" class="ai-facts">
              <div><dt>Name</dt><dd><code>{{ createValues.name }}</code></dd></div>
              <div v-if="createValues.displayName"><dt>Display name</dt><dd>{{ createValues.displayName }}</dd></div>
              <div><dt>Type</dt><dd>{{ createDef.label }}</dd></div>
              <div v-if="activeMode(createDef, connMode)"><dt>Mode</dt><dd>{{ activeMode(createDef, connMode)?.label }}</dd></div>
              <div><dt>Configuration</dt><dd>Details entered. Credentials and endpoint values are hidden here.</dd></div>
            </dl>
            <p v-if="reviewing" class="ai-hint">Create the connection, then grant agents and apps use of it on its page.</p>
            <InlineNotification v-if="createError" tone="error" :message="createError" />
          </div>
        </div>
        <CreateGuidance title="Before you create" description="Railgrid stores secret values in this workspace and does not show them after creation. Agents and apps can use this connection only after you grant access." />
      </div>
      <div class="k-create-actions">
        <button type="button" class="k-btn k-btn--text" :disabled="createBusy" @click="backStep"><ArrowLeft :size="14" aria-hidden="true" /> Back</button>
        <button type="button" class="k-btn k-btn--ghost" :disabled="createBusy" @click="cancelCreate">Cancel</button>
        <button class="k-btn k-btn--primary" type="submit" :disabled="createBusy"><Loader2 v-if="createBusy" :size="14" class="k-spin" aria-hidden="true" /> {{ createBusy ? 'Creating…' : reviewing ? 'Create connection' : 'Continue' }}</button>
      </div>
    </form>
  </div>

  <!-- one connection -->
  <div v-else-if="view === 'detail'" class="ai-detail">
    <ResourceBackLink :href="addonHref('tools')" :disabled="editBusy" @back="emit('navigate', 'tools')">Tool connections</ResourceBackLink>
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
          <ResourceSectionCard eyebrow="Configuration" title="Connection settings" description="Change the endpoint or display name, or rotate the stored credential.">
            <form class="ai-settings-form" novalidate :aria-busy="editBusy" @submit.prevent="saveEdit">
              <dl class="ai-facts">
                <div><dt>Type</dt><dd>{{ connDef(current.type)?.label ?? current.type }}</dd></div>
                <div><dt>Credential</dt><dd><template v-if="current.secretName"><code>{{ current.secretName }}</code> · entry <code>{{ current.secretKey }}</code></template><template v-else>None</template></dd></div>
              </dl>
              <label class="ai-field"><span>Display name</span><input v-model="editValues.displayName" class="k-input" :placeholder="current.name" :disabled="editBusy" /></label>
              <label class="ai-field"><span>{{ urlLabel }}{{ current.type === 'mcp' || current.type === 'http' ? ' *' : '' }}</span><input v-model="editValues.url" class="k-input ai-mono" type="url" :disabled="editBusy" /></label>
              <label class="ai-field"><span>New {{ current.type === 'websearch' ? 'API key' : current.type === 'github' ? 'access token' : 'bearer token' }}</span><input v-model="editValues.token" class="k-input" type="password" placeholder="leave blank to keep the current one" autocomplete="new-password" :disabled="editBusy" aria-describedby="ai-conn-edit-secret-hint" /><span id="ai-conn-edit-secret-hint" class="ai-hint">Only set this to rotate the credential.</span></label>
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
    <ResourceTable v-else :columns="[{ key: 'name', label: 'Name', primary: true }, { key: 'type', label: 'Type' }, { key: 'endpoint', label: 'Endpoint' }, { key: 'credential', label: 'Credential' }, { key: 'status', label: 'Readiness' }, { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' }]"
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
