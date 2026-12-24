<!-- One provider connection or harness identity: v1's "Edit provider
     connection" (endpoint, rotate the key, verify access), the models it
     serves with a way to add each, and its health. -->
<script setup lang="ts">
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { isKubeNotFound } from '@portal/portalkit/kube'
import { formatFullTimestamp } from '@portal/portalkit/timestamp'
import { useReactiveTimestampNow } from '@portal/portalkit/timestampClock'
import { Check, Loader2, Play, Plus, RefreshCw, Trash2 } from 'lucide-vue-next'
import { computed, ref, shallowRef, watch } from 'vue'
import { api, errorMessage } from '../api'
import { ANTIGRAVITY_CREDENTIAL_OPTIONS, CLAUDE_CODE_KEYS, CODEX_CREDENTIAL_OPTIONS, harnessNativeLoginCommand, presetFor } from '../conn-defs'
import { endpointInputError, isValidEndpoint } from '../endpoint'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import { mayReportUsage, presentProviderUsage } from '../provider-usage'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { addonHref } from '../links'
import { isHarness, PROVIDER_TYPE_LABELS, type ModelProvider, type ProbeResult, type ProviderAuthMode, type ProviderUsage } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ name: string }>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean] }>()

const provider = useRead(() => api.getProvider(props.name), p => p.ready === undefined, ['modelproviders'])
const models = useRead(() => api.listModels(), undefined, ['models'])
const edgeHarnessModels = useRead(
  () => api.listEdgeHarnessModels(),
  catalog => {
    const type = p.value?.type ?? ''
    return harness.value && (catalog.models[type]?.length ?? 0) === 0 && catalog.settlingProviders.includes(type)
  },
)
const p = computed(() => provider.value.value)
const harness = computed(() => isHarness(p.value?.type))
const notFound = computed(() => !!provider.error.value && /not found/i.test(provider.error.value))

const testing = ref(false)
const tested = ref<ProbeResult | null>(null)
let testCall = 0
const deleting = ref(false)
const saving = ref(false)
const saveError = ref('')
const baseURL = ref('')
const credential = ref('')
const secretKey = ref('')
const harnessMode = ref<string>(ANTIGRAVITY_CREDENTIAL_OPTIONS[0].value)
const hydratedFor = ref('')
function savedHarnessMode(value: ModelProvider): string {
  if (value.authMode === 'host') return 'host'
  if (value.type === 'codex') return 'auth.json'
  if (value.type === 'claude-code') return value.secretKey || 'oauthToken'
  return value.secretKey || 'apiKey'
}
watch(p, value => {
  if (!value || hydratedFor.value === (value.uid ?? value.name)) return
  hydratedFor.value = value.uid ?? value.name
  baseURL.value = value.baseURL ?? ''
  secretKey.value = value.secretKey
  if (isHarness(value.type)) harnessMode.value = savedHarnessMode(value)
}, { immediate: true })

const editableURL = computed(() => !harness.value && (p.value?.type === 'openai-compatible' || !!p.value?.baseURL))
const endpointError = computed(() => editableURL.value ? endpointInputError(baseURL.value) : '')
const isHostAuth = computed(() => harness.value && harnessMode.value === 'host')
const needsNewCredential = computed(() => {
  const value = p.value
  if (!value || !isHarness(value.type) || isHostAuth.value) return false
  return value.authMode === 'host' || !value.secretName || harnessMode.value !== value.secretKey
})
const hostAuthCommand = computed(() => harnessNativeLoginCommand(p.value?.type))
const changed = computed(() => {
  const value = p.value
  if (!value) return false
  if (credential.value.trim() !== '') return true
  if (isHarness(value.type)) return harnessMode.value !== savedHarnessMode(value)
  return baseURL.value.trim() !== (value.baseURL ?? '') || secretKey.value !== value.secretKey
})

const discoveredModels = computed(() => {
  const value = p.value
  if (!value) return [] as string[]
  const base = value.models ?? []
  if (!harness.value) return base
  const fromEdges = (edgeHarnessModels.value.value?.models[value.type] ?? []).map(m => m.id)
  return Array.from(new Set([...base, ...fromEdges]))
})
const modelRows = computed(() => {
  const added = new Map<string, string>()
  for (const m of models.value.value ?? []) if (m.provider === props.name) added.set(m.model, m.displayName || m.name)
  return discoveredModels.value.map(id => ({ id, model: id, added: added.get(id) ?? '' }))
})
const statusLabel = computed(() => {
  const value = p.value
  if (!value) return ''
  if (value.ready === true) {
    if (value.authMode === 'host') return 'Host login configured'
    return harness.value ? 'Credential checked' : 'Ready'
  }
  if (value.ready === false) return value.reason === 'SecretUnresolved' || value.reason === 'SecretIncomplete' ? 'Needs credential' : harness.value ? 'Needs attention' : 'Not reachable'
  return 'Checking…'
})
const statusTone = computed(() => p.value?.ready === true ? 'success' : p.value?.ready === false ? 'danger' : 'muted')

// Usage is what the provider says is left on the key. It is asked when the
// page opens and after the key was tested or saved, never on a timer; the
// strings that count down move on a local clock. undefined is "asking", null
// is "no answer" (an add-on without the verb, say), which shows nothing. A
// type that cannot report usage is not asked: it reads as unsupported at once.
const usage = shallowRef<ProviderUsage | null | undefined>(undefined)
const usageLoading = ref(false)
let usageCall = 0
const usageAsked = computed(() => {
  const value = p.value
  if (!value || harness.value) return false
  return !(value.ready === false && (value.reason === 'SecretUnresolved' || value.reason === 'SecretIncomplete'))
})
// loadUsage keeps what is shown while it asks again, and through an answer
// that did not come; fresh starts over, for a key that may have changed.
async function loadUsage(fresh = false) {
  if (!usageAsked.value) return
  const id = ++usageCall
  if (!mayReportUsage(p.value?.type)) {
    usageLoading.value = false
    usage.value = { supported: false, source: '' }
    return
  }
  if (fresh) usage.value = undefined
  usageLoading.value = true
  const next = await api.providerUsage(props.name)
  if (id !== usageCall) return
  usageLoading.value = false
  if (next !== null || !usage.value) usage.value = next
}
watch([() => props.name, usageAsked], ([, asked]) => {
  usageCall++
  usage.value = undefined
  usageLoading.value = false
  if (asked) void loadUsage(true)
}, { immediate: true })
const clock = useReactiveTimestampNow()
const now = computed(() => Math.floor(clock.value / 30_000) * 30_000)
const usageView = computed(() => usage.value ? presentProviderUsage(usage.value, now.value) : null)
const usageConsole = computed(() => presetFor(p.value ?? undefined).usageURL ?? '')
const countsQuotaUnits = computed(() => usage.value?.source === 'switchboard' && (usage.value.windows ?? []).some(w => w.unit === 'tokens'))

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  emit('navigate', subPath)
}

async function test() {
  if (saving.value) return
  const call = ++testCall
  testing.value = true
  tested.value = null
  try {
    const result = await api.testProvider(props.name)
    if (call !== testCall) return
    tested.value = presentModelProbeResult(result, 'test')
    if (result.ok) {
      toast('info', `${props.name}: ${result.message}`)
      void loadUsage()
    }
  } catch (e) {
    if (call !== testCall) return
    tested.value = presentModelProbeResult(failedProbe(e), 'test')
  } finally {
    if (call === testCall) testing.value = false
  }
}

// save verifies a new key or endpoint with the test verb before writing it,
// as v1's "Verify & save" did; an unchanged key is not sent again.
async function save() {
  const value = p.value
  if (!value || saving.value) return
  saveError.value = ''
  if (endpointError.value || (editableURL.value && baseURL.value.trim() && !isValidEndpoint(baseURL.value.trim()))) {
    saveError.value = endpointError.value || 'Enter a valid HTTP or HTTPS API endpoint.'
    return
  }
  if (value.type === 'openai-compatible' && !baseURL.value.trim()) {
    saveError.value = 'An OpenAI-compatible provider needs its API endpoint.'
    return
  }
  const enteredCredential = credential.value.trim()
  if (isHarness(value.type)) {
    const authMode: ProviderAuthMode = harnessMode.value === 'host' ? 'host' : 'secret'
    const targetSecretKey = authMode === 'host' ? undefined : harnessMode.value
    if (authMode === 'secret' && !enteredCredential && (value.authMode === 'host' || !value.secretName || targetSecretKey !== value.secretKey)) {
      saveError.value = 'Enter the new credential when switching authentication mode.'
      return
    }
    if (value.type === 'antigravity' && harnessMode.value === 'adc.json' && enteredCredential) {
      try {
        const parsed = JSON.parse(enteredCredential) as Record<string, unknown>
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed) || typeof parsed.type !== 'string' || !parsed.type.trim()) throw new Error()
      } catch {
        saveError.value = 'This is not a valid GCP ADC JSON object. Paste the contents of application_default_credentials.json (must include a "type" field).'
        return
      }
    }
    testCall++
    tested.value = null
    testing.value = false
    saving.value = true
    try {
      if (enteredCredential) {
        const result = await api.testProvider(props.name, { type: value.type, authMode, secretKey: targetSecretKey, credential: enteredCredential })
        if (!result.ok) {
          tested.value = presentModelProbeResult(result, 'test')
          saveError.value = 'The new credential did not pass verification; nothing was saved.'
          return
        }
      } else if (authMode === 'host') {
        const result = await api.testProvider(props.name, { type: value.type, authMode })
        if (!result.ok) {
          tested.value = presentModelProbeResult(result, 'test')
          saveError.value = 'The host login setting did not pass verification; nothing was saved.'
          return
        }
      }
      await api.updateProvider(value, { authMode, secretKey: targetSecretKey, credential: enteredCredential || undefined })
      credential.value = ''
      hydratedFor.value = ''
      toast('info', 'Provider connection updated.')
      await provider.reload()
    } catch (e) {
      saveError.value = errorMessage(e)
    } finally {
      saving.value = false
    }
    return
  }
  testCall++
  tested.value = null
  testing.value = false
  saving.value = true
  try {
    if (enteredCredential) {
      const result = await api.testProvider(props.name, { type: value.type, baseURL: baseURL.value.trim() || undefined, secretKey: value.type === 'claude-code' ? secretKey.value : undefined, credential: enteredCredential })
      if (!result.ok) {
        tested.value = presentModelProbeResult(result, 'test')
        saveError.value = 'The new key did not pass verification; nothing was saved.'
        return
      }
    }
    await api.updateProvider(value, { baseURL: baseURL.value.trim(), secretKey: secretKey.value, credential: enteredCredential || undefined })
    credential.value = ''
    hydratedFor.value = ''
    toast('info', 'Provider connection updated.')
    await provider.reload()
    void loadUsage(true)
  } catch (e) {
    saveError.value = errorMessage(e)
  } finally {
    saving.value = false
  }
}

async function remove(value: ModelProvider) {
  const used = (models.value.value ?? []).filter(m => m.provider === value.name).length
  const ok = await confirmDialog({
    title: `Delete ${harness.value ? 'harness identity' : 'provider connection'} “${value.name}”?`,
    message: `${used ? `${used} model${used === 1 ? '' : 's'} on it stop working. ` : ''}Its key is deleted with it.`,
    confirmLabel: 'Delete',
    danger: true,
  })
  if (!ok) return
  deleting.value = true
  try {
    await api.deleteProvider(value.name)
    toast('info', 'Provider connection deletion requested.')
    emit('navigate', 'providers', true)
  } catch (e) {
    if (isKubeNotFound(e)) emit('navigate', 'providers', true)
    else saveError.value = errorMessage(e)
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <div class="ai-detail">
    <ResourceBackLink :href="addonHref('providers')" @back="emit('navigate', 'providers')">Provider connections</ResourceBackLink>
    <ResourcePage
      :title="name"
      :kind="harness ? `${PROVIDER_TYPE_LABELS[p?.type ?? 'codex']} identity` : 'Provider connection'"
      :loaded="!!p || notFound"
      :loading="provider.loading.value"
      :error="notFound ? null : provider.error.value"
      :stale="!!p && !!provider.error.value"
      retryable
      @retry="provider.reload"
    >
      <template v-if="p" #status><StatusBadge :status="statusLabel" :tone="statusTone" /></template>
      <template v-if="p" #actions>
        <button type="button" class="k-btn k-btn--ghost" :disabled="testing || saving" @click="test"><Loader2 v-if="testing" :size="14" class="k-spin" aria-hidden="true" /><Play v-else :size="14" :stroke-width="1.75" aria-hidden="true" /> {{ testing ? 'Testing…' : 'Test connection' }}</button>
        <a v-if="!harness" class="k-btn k-btn--primary" :href="addonHref(`create/model/${encodeURIComponent(name)}`)" @click="follow($event, `create/model/${encodeURIComponent(name)}`)"><Plus :size="14" :stroke-width="1.75" aria-hidden="true" /> Add model</a>
        <button type="button" class="k-icon-action ai-danger" :disabled="deleting" :aria-label="`Delete ${name}`" :title="`Delete ${name}`" @click="remove(p)"><Loader2 v-if="deleting" class="k-spin" aria-hidden="true" /><Trash2 v-else :stroke-width="1.75" aria-hidden="true" /></button>
      </template>
      <template #body>
        <div v-if="notFound" class="k-card ai-state" role="status">Provider connection “{{ name }}” was not found in this workspace.</div>
        <div v-else-if="p" class="ai-detail__sections">
          <InlineNotification v-if="p.ready === false" tone="warning" title="Needs attention" :message="p.message" />
          <template v-if="tested">
            <InlineNotification v-if="tested.ok" tone="success" title="Provider access verified" :message="tested.message" />
            <template v-else>
              <InlineNotification tone="error" :message="tested.error" />
              <TechnicalDetails :diagnostic="tested.technicalDiagnostic" />
            </template>
          </template>

          <ResourceSectionCard eyebrow="Configuration" title="Connection settings" :description="harness ? 'Replace the login the harness runs as. The stored value is never shown.' : 'Change the endpoint, or rotate the stored key. A new key is verified before it is saved.'">
            <form class="k-model-form ai-settings-form" novalidate :aria-busy="saving" @submit.prevent="save">
              <dl class="ai-facts">
                <div><dt>Provider</dt><dd>{{ presetFor(p).label }}</dd></div>
                <div v-if="!editableURL && !harness"><dt>API endpoint</dt><dd><code>{{ p.endpoint }}</code></dd></div>
                <div v-if="p.authMode === 'host'"><dt>Authentication</dt><dd>Host login (edge-managed, no workspace secret)</dd></div>
                <div v-else><dt>Secret</dt><dd><code>{{ p.secretName }}</code> · entry <code>{{ p.secretKey }}</code></dd></div>
                <div v-if="p.lastProbeTime"><dt>Last checked</dt><dd><ResourceTimestamp :value="p.lastProbeTime" /></dd></div>
              </dl>
              <label v-if="editableURL" class="k-model-form-field">API endpoint
                <input v-model="baseURL" class="k-input ai-mono" type="url" :disabled="saving" placeholder="https://your-provider.example/v1" :aria-invalid="Boolean(endpointError)">
                <span v-if="endpointError" class="k-model-form-hint" role="alert">{{ endpointError }}</span>
                <span v-else class="k-model-form-hint">Changing the endpoint needs the key again only if the key belongs to the old one.</span>
              </label>
              <label v-if="p.type === 'claude-code'" class="k-model-form-field"><span id="ai-detail-key-label">Authentication mode</span>
                <FormSelect id="ai-detail-key" v-model="harnessMode" labelledby="ai-detail-key-label" :options="CLAUDE_CODE_KEYS.map(k => ({ value: k.value, label: k.label }))" :disabled="saving" @update:model-value="credential = ''; saveError = ''" />
              </label>
              <label v-else-if="p.type === 'codex'" class="k-model-form-field"><span id="ai-detail-key-label">Authentication mode</span>
                <FormSelect id="ai-detail-key" v-model="harnessMode" labelledby="ai-detail-key-label" :options="CODEX_CREDENTIAL_OPTIONS.map(k => ({ value: k.value, label: k.label }))" :disabled="saving" @update:model-value="credential = ''; saveError = ''" />
              </label>
              <label v-else-if="p.type === 'antigravity'" class="k-model-form-field"><span id="ai-detail-key-label">Authentication mode</span>
                <FormSelect id="ai-detail-key" v-model="harnessMode" labelledby="ai-detail-key-label" :options="ANTIGRAVITY_CREDENTIAL_OPTIONS.map(k => ({ value: k.value, label: k.label }))" :disabled="saving" @update:model-value="credential = ''; saveError = ''" />
              </label>
              <p v-if="isHostAuth" class="k-model-form-hint">Uses the edge host account’s native CLI session (enabled by default). If not signed in, run <code>{{ hostAuthCommand }}</code> on the edge machine.</p>
              <label v-else class="k-model-form-field">{{ harness ? 'New credential' : 'New API key' }}
                <textarea v-if="p.type === 'codex' || (p.type === 'antigravity' && harnessMode === 'adc.json')" v-model="credential" class="k-input ai-mono" rows="5" spellcheck="false" :placeholder="needsNewCredential ? (p.type === 'antigravity' ? 'Paste application_default_credentials.json (required)' : 'Paste Codex auth.json (required)') : (p.type === 'antigravity' ? 'Leave blank to keep the current ADC JSON (or paste application_default_credentials.json)' : 'Leave blank to keep the current login')" :disabled="saving" />
                <input v-else v-model="credential" class="k-input" type="password" autocomplete="new-password" :placeholder="needsNewCredential ? 'Enter the new credential (required)' : 'Leave blank to keep the saved key'" :disabled="saving">
                <span class="k-model-form-hint">Stored in this workspace and never returned to the browser.</span>
              </label>
              <InlineNotification v-if="saveError" tone="error" :message="saveError" />
              <div class="ai-form-actions">
                <button type="submit" class="k-btn k-btn--primary" :disabled="saving || !changed"><Loader2 v-if="saving" :size="14" class="k-spin" aria-hidden="true" /><Check v-else :size="14" aria-hidden="true" /> {{ saving ? 'Saving…' : credential.trim() ? 'Verify & save' : 'Save changes' }}</button>
              </div>
            </form>
          </ResourceSectionCard>

          <ResourceSectionCard v-if="usageAsked && usage !== null" eyebrow="Allowance" title="Usage" description="What is left on this key, as the provider reports it.">
            <template v-if="usage?.supported" #actions>
              <button type="button" class="k-icon-action" aria-label="Refresh usage" title="Refresh usage" :disabled="usageLoading" :aria-busy="usageLoading || undefined" @click="loadUsage()"><Loader2 v-if="usageLoading" class="k-spin" aria-hidden="true" /><RefreshCw v-else :stroke-width="1.75" aria-hidden="true" /></button>
            </template>
            <p v-if="!usageView" class="ai-hint" role="status">Checking usage…</p>
            <p v-else-if="usageView.kind === 'unsupported'" class="ai-hint">This provider does not report usage.<template v-if="usageConsole"> <a class="ai-link" :href="usageConsole" target="_blank" rel="noopener noreferrer">Open the {{ presetFor(p).label }} usage console</a></template></p>
            <div v-else class="ai-usage">
              <p v-if="usageView.kind === 'unavailable'" class="ai-hint">{{ usageView.message }}</p>
              <template v-else>
                <div v-for="(w, index) in usageView.windows" :key="`${w.name}-${index}`" class="ai-usage__window">
                  <div class="ai-usage__head">
                    <span class="ai-usage__name">{{ w.label }}</span>
                    <span class="ai-usage__figures">
                      <span v-if="w.detail" class="ai-usage__amount">{{ w.detail }}</span>
                      <span class="ai-usage__headline" :class="{ 'ai-warning': w.tone === 'warning', 'ai-danger': w.tone === 'danger' }">{{ w.headline }}</span>
                    </span>
                  </div>
                  <div v-if="w.percent !== null" class="k-progress" role="progressbar" :aria-label="`${w.label} used`" aria-valuemin="0" aria-valuemax="100" :aria-valuenow="w.percent" :aria-valuetext="`${w.headline}, ${w.detail}`">
                    <div class="k-progress__bar" :class="w.tone === 'danger' ? 'k-progress__bar--danger' : w.tone === 'warning' ? 'k-progress__bar--warning' : 'k-progress__bar--accent'" :style="{ '--k-progress-value': w.percent / 100 }" />
                  </div>
                  <p v-if="w.renewal" class="ai-hint" :class="{ 'ai-danger': w.spent }" :title="w.resetTime ? formatFullTimestamp(w.resetTime) : undefined">{{ w.renewal }}</p>
                </div>
              </template>
              <p v-if="usageView.expiry || usage?.observedTime" class="ai-hint ai-usage__meta">
                <span v-if="usageView.expiry" :class="{ 'ai-danger': usageView.expiry.expired }" :title="formatFullTimestamp(usageView.expiry.time)">{{ usageView.expiry.text }}</span>
                <span v-if="usage?.observedTime">Reported <ResourceTimestamp :value="usage.observedTime" label="Usage reported" /></span>
              </p>
              <p v-if="countsQuotaUnits" class="ai-hint">Switchboard counts tokens in weighted quota units, so the percentage is the figure to go by.</p>
            </div>
          </ResourceSectionCard>

          <ResourceSectionCard v-if="!harness || discoveredModels.length" eyebrow="Models" :title="`Available models (${discoveredModels.length})`" :description="harness ? 'Models are discovered directly from connected edge runners and selected straight in chat. Select this provider under Authentication when configuring a harness agent.' : 'What the provider listed the last time it was asked. Add the ones agents and apps may use as Models.'">
            <ResourceTable
              :columns="harness ? [{ key: 'model', label: 'Model ID', primary: true }] : [{ key: 'model', label: 'Model ID', primary: true }, { key: 'added', label: 'In this workspace' }, { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' }]"
              :rows="modelRows"
              row-key="id"
              aria-label="Models the provider lists"
              :interactive="false"
              :loaded="true"
              searchable
              search-placeholder="Search models…"
              :search-keys="['model']"
              paginated
              :empty-text="p.ready === false ? 'None listed: the provider is not ready.' : 'None listed yet.'"
            >
              <template #model="{ row }"><code>{{ row.model }}</code></template>
              <template #added="{ row }"><span v-if="row.added">Added as {{ row.added }}</span><span v-else class="ai-muted">—</span></template>
              <template #actions="{ row }">
                <a v-if="!harness && !row.added" class="k-btn k-btn--ghost" :href="addonHref(`create/model/${encodeURIComponent(name)}/${encodeURIComponent(String(row.model))}`)" @click="follow($event, `create/model/${encodeURIComponent(name)}/${encodeURIComponent(String(row.model))}`)">Add</a>
              </template>
            </ResourceTable>
          </ResourceSectionCard>

          <ResourceSectionCard eyebrow="Diagnostics" title="Health" description="What the add-on found the last time it checked the key.">
            <ConditionsPanel :conditions="p.conditions" :generation="p.generation" :observed-generation="p.observedGeneration" :show-title="false" empty-text="The add-on has not checked this provider yet." />
          </ResourceSectionCard>
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
