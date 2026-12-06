<!-- Ported from v1's ProviderConnectionEditor.vue (standalone "Connect
     provider") and ModelConnectionEditor.vue's harness identity form: pick the
     provider, give its endpoint and key, verify access by listing its models
     with the test verb, then save. The key is written to a Secret labelled
     for the add-on and owned by the provider. -->
<script setup lang="ts">
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowLeft, Check, Loader2, RefreshCw } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { api, errorMessage, type ProviderDraft } from '../api'
import { CLAUDE_CODE_KEYS, PROVIDER_PRESETS, providerPreset, type ProviderFamily } from '../conn-defs'
import { endpointInputError, isValidEndpoint } from '../endpoint'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { uniqueName } from '../reasoning'
import type { ProbeResult } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ family: ProviderFamily }>()
const emit = defineEmits<{ cancel: []; saved: [name: string, continueToModel: boolean] }>()

const NAME = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const existing = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const presets = computed(() => PROVIDER_PRESETS.filter(item => item.family === props.family))
const preset = ref(presets.value[0].id)
const current = computed(() => providerPreset(preset.value))
const harness = computed(() => current.value.family === 'harness')
const baseURL = ref(current.value.baseURL)
const credential = ref('')
const secretKey = ref<string>(CLAUDE_CODE_KEYS[0].value)
const name = ref('')
const nameTouched = ref(false)
const busy = ref(false)
const discovering = ref(false)
const result = ref<ProbeResult | null>(null)
const verifiedFingerprint = ref('')
const fieldError = ref('')
const fieldErrorTarget = ref<'endpoint' | 'key' | 'name' | null>(null)
const saveError = ref('')

const suggestedName = computed(() => uniqueName(current.value.id === 'custom' ? 'gateway' : current.value.id, (existing.value.value ?? []).map(p => p.name)))
watch(suggestedName, value => { if (!nameTouched.value) name.value = value }, { immediate: true })
watch(preset, () => { credential.value = ''; baseURL.value = current.value.baseURL; result.value = null })
watch(baseURL, () => { credential.value = '' })
onBeforeUnmount(() => { credential.value = '' })

const endpointError = computed(() => current.value.editableURL ? endpointInputError(baseURL.value) : '')
const draft = computed<ProviderDraft>(() => ({
  type: current.value.type,
  baseURL: harness.value ? undefined : baseURL.value.trim() || undefined,
  secretKey: current.value.type === 'claude-code' ? secretKey.value : undefined,
  credential: credential.value.trim(),
}))
const fingerprint = computed(() => JSON.stringify([draft.value.type, draft.value.baseURL, draft.value.secretKey, draft.value.credential]))
const verified = computed(() => verifiedFingerprint.value === fingerprint.value && !!result.value?.ok)
watch(fingerprint, () => { if (verifiedFingerprint.value !== fingerprint.value) { fieldError.value = ''; fieldErrorTarget.value = null } })
const locked = computed(() => busy.value || discovering.value)
const credentialLabel = computed(() => {
  if (current.value.type === 'codex') return 'auth.json'
  if (current.value.type === 'claude-code') return secretKey.value === 'apiKey' ? 'Anthropic API key' : 'Claude Code token'
  return 'API key'
})

function valid(): boolean {
  fieldError.value = ''
  fieldErrorTarget.value = null
  if (!harness.value && current.value.editableURL) {
    if (endpointError.value || !isValidEndpoint(baseURL.value.trim())) {
      fieldErrorTarget.value = 'endpoint'
      fieldError.value = endpointError.value || 'Enter a valid HTTP or HTTPS API endpoint.'
      return false
    }
  }
  const value = credential.value.trim()
  if (!value) {
    fieldErrorTarget.value = 'key'
    fieldError.value = current.value.type === 'codex' ? 'Paste the contents of the auth.json file created by codex login.' : `Enter the ${credentialLabel.value}.`
    return false
  }
  if (current.value.type === 'codex') {
    try {
      const parsed = JSON.parse(value)
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error()
    } catch {
      fieldErrorTarget.value = 'key'
      fieldError.value = 'This is not a JSON object. Paste the contents of the auth.json file created by codex login.'
      return false
    }
  } else if (/\s/.test(value)) {
    fieldErrorTarget.value = 'key'
    fieldError.value = 'Paste only the key, without spaces or line breaks.'
    return false
  }
  return true
}

function validName(): boolean {
  if (NAME.test(name.value) && name.value.length <= 253) {
    if ((existing.value.value ?? []).some(p => p.name === name.value)) {
      fieldErrorTarget.value = 'name'
      fieldError.value = 'A provider connection with this name already exists. Choose another name.'
      return false
    }
    return true
  }
  fieldErrorTarget.value = 'name'
  fieldError.value = 'Use lowercase letters and numbers separated by hyphens for the name.'
  return false
}

// discover lists the provider's models with the key entered, through the
// test verb: provider access is verified without saving anything.
async function discover(): Promise<boolean> {
  if (locked.value || !valid()) return false
  const snapshot = fingerprint.value
  discovering.value = true
  result.value = null
  try {
    const answer = await api.testProvider(NAME.test(name.value) ? name.value : 'draft', draft.value)
    if (snapshot !== fingerprint.value) return false
    result.value = presentModelProbeResult(answer, 'discover')
    if (answer.ok) verifiedFingerprint.value = snapshot
    return answer.ok
  } catch (e) {
    if (snapshot === fingerprint.value) result.value = presentModelProbeResult(failedProbe(e), 'discover')
    return false
  } finally {
    discovering.value = false
  }
}

async function save(skipVerification = false) {
  if (locked.value) return
  if (!valid() || !validName()) return
  if (!skipVerification && !verified.value && !(await discover())) return
  busy.value = true
  saveError.value = ''
  try {
    await api.createProvider(name.value, draft.value)
    credential.value = ''
    toast('info', harness.value ? 'Harness identity added.' : 'Provider connected.')
    emit('saved', name.value, !harness.value && (result.value?.models.length ?? 0) > 0)
  } catch (e) {
    saveError.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}

async function cancel() {
  if (busy.value) return
  if (discovering.value) return
  if (credential.value && !(await confirmDialog({ title: 'Discard connection changes?', message: 'Your unsaved changes will be lost.', confirmLabel: 'Discard changes' }))) return
  emit('cancel')
}
</script>

<template>
  <div class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="busy" @click="cancel"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Provider connections</button>
    <header class="k-create-header">
      <h1 class="k-create-title">{{ harness ? 'Add harness identity' : 'Connect provider' }}</h1>
      <p class="k-create-description">{{ harness ? 'The login a coding harness on an edge runs as.' : 'Connect a provider once, then add models using its saved key.' }}</p>
    </header>
    <form class="k-create-surface k-create-surface--wide k-create-surface--guided k-model-form ai-provider-connect" aria-label="Provider connection form" novalidate :aria-busy="locked" @submit.prevent="save()">
      <div class="k-create-body k-create-body--guided">
        <div class="k-create-fields ai-provider-connect__fields">
          <section class="ai-provider-connect__section" aria-labelledby="provider-connect-heading">
            <h2 id="provider-connect-heading" class="k-model-form-heading">{{ harness ? 'Harness identity' : 'Provider connection' }}</h2>
            <label class="k-model-form-field"><span id="ai-model-provider-label">Provider</span>
              <FormSelect id="model-provider" v-model="preset" labelledby="ai-model-provider-label" describedby="ai-model-provider-hint" :options="presets.map(item => ({ value: item.id, label: item.label }))" :disabled="locked" />
              <span id="ai-model-provider-hint" class="k-model-form-hint">{{ current.guidance }}</span>
            </label>
            <template v-if="!harness">
              <label v-if="current.editableURL" class="k-model-form-field"><span id="ai-provider-url-label">API endpoint (required)</span>
                <input id="model-base-url" v-model="baseURL" class="k-input ai-mono" name="baseURL" type="url" required aria-required="true" placeholder="https://your-provider.example/v1" :disabled="locked" aria-labelledby="ai-provider-url-label" :aria-invalid="Boolean(endpointError || fieldErrorTarget === 'endpoint')" aria-describedby="provider-url-help">
                <span id="provider-url-help" class="k-model-form-hint">Use an OpenAI-compatible API endpoint; the add-on asks it GET /models.</span>
                <span v-if="endpointError && fieldErrorTarget !== 'endpoint'" class="k-model-form-hint" role="alert">{{ endpointError }}</span>
              </label>
              <details v-else class="ai-provider-connect__details"><summary>Connection details</summary><p class="k-model-form-hint">API endpoint: <span class="ai-mono">{{ current.baseURL || (current.type === 'openai' ? 'https://api.openai.com/v1' : current.type === 'anthropic' ? 'https://api.anthropic.com/v1' : 'https://generativelanguage.googleapis.com') }}</span></p></details>
            </template>
            <p v-else-if="current.origin" class="k-model-form-hint">{{ current.origin }}</p>
          </section>

          <section class="k-model-form-section" aria-labelledby="provider-key-heading">
            <h2 id="provider-key-heading" class="k-model-form-heading">{{ harness ? 'Credential' : 'API key' }}</h2>
            <label v-if="current.type === 'claude-code'" class="k-model-form-field"><span id="ai-harness-key-label">Credential type</span>
              <FormSelect id="ai-harness-key" v-model="secretKey" labelledby="ai-harness-key-label" :options="CLAUDE_CODE_KEYS.map(k => ({ value: k.value, label: k.label }))" :disabled="locked" @update:model-value="credential = ''" />
            </label>
            <label for="model-credential" class="ai-sr-only">{{ credentialLabel }}</label>
            <textarea v-if="current.type === 'codex'" id="model-credential" v-model="credential" class="k-input ai-mono" rows="6" spellcheck="false" placeholder="{&quot;tokens&quot;: …}" :disabled="locked" :aria-invalid="fieldErrorTarget === 'key'" aria-describedby="provider-key-help" />
            <input v-else id="model-credential" v-model="credential" class="k-input" type="password" name="apiKey" autocomplete="new-password" :placeholder="`Paste your ${credentialLabel}`" :disabled="locked" aria-required="true" :aria-invalid="fieldErrorTarget === 'key'" aria-describedby="provider-key-help">
            <p id="provider-key-help" class="k-model-form-hint">Stored in this workspace as a Secret only the add-on reads, and never returned to the browser. Models on this connection reuse this key. Changing the provider or endpoint clears a typed key.</p>
          </section>

          <label for="provider-connection-name" class="k-model-form-field">Connection name
            <input id="provider-connection-name" v-model="name" class="k-input ai-mono" :placeholder="suggestedName" :disabled="locked" maxlength="253" autocomplete="off" aria-describedby="provider-connection-name-help" :aria-invalid="fieldErrorTarget === 'name'" @input="nameTouched = true">
            <span id="provider-connection-name-help" class="k-model-form-hint">The provider’s name in this workspace; models name it. Lowercase letters, numbers and hyphens.</span>
          </label>
          <InlineNotification v-if="fieldError" id="provider-connection-error" tone="error" :message="fieldError" />

          <section class="k-model-form-section" aria-labelledby="provider-verify-heading">
            <div class="k-model-form-row">
              <h2 id="provider-verify-heading" class="k-model-form-heading">Verify provider access</h2>
              <button type="button" class="k-btn k-btn--ghost" :disabled="locked || !credential.trim()" @click="discover">
                <Loader2 v-if="discovering" :size="14" class="k-spin" aria-hidden="true" /><RefreshCw v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
                {{ discovering ? 'Loading…' : harness ? 'Check credential' : 'Find models' }}
              </button>
            </div>
            <p class="k-model-form-hint">{{ harness ? 'The credential’s shape is checked; a coding harness cannot be asked which models it serves.' : 'Model discovery checks provider access without adding a model. Nothing is saved until you connect.' }}</p>
            <template v-if="result && !result.ok">
              <InlineNotification tone="warning" :message="result.error" />
              <TechnicalDetails compact :diagnostic="result.technicalDiagnostic" />
            </template>
            <template v-else-if="result && verified">
              <p class="k-model-form-hint ai-verified" role="status"><Check :size="14" aria-hidden="true" /> {{ harness ? 'Credential checked.' : `Provider access verified. ${result.models.length} model${result.models.length === 1 ? '' : 's'} available.` }}</p>
              <ul v-if="result.models.length" class="ai-chip-list" aria-label="Models the provider lists">
                <li v-for="model in result.models.slice(0, 24)" :key="model"><code>{{ model }}</code></li>
                <li v-if="result.models.length > 24" class="ai-muted">and {{ result.models.length - 24 }} more</li>
              </ul>
            </template>
          </section>
          <InlineNotification v-if="saveError" tone="error" :message="saveError" />
        </div>
        <CreateGuidance title="Before you connect" description="Railgrid stores the key in this workspace and does not show it after saving. Agents and apps use a provider only through the Models you add from it, and only where they are granted use of them." />
      </div>
      <footer class="k-create-actions ai-provider-connect__actions">
        <p class="k-model-form-hint ai-provider-connect__charge">{{ harness ? 'Checking a harness credential sends nothing anywhere.' : 'Provider discovery checks access without sending a model request. No model will be added.' }}</p>
        <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="cancel">{{ discovering ? 'Loading…' : 'Cancel' }}</button>
        <button v-if="result && !result.ok" type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="save(true)">Save without verifying</button>
        <button type="submit" class="k-btn k-btn--primary" :disabled="locked || !credential.trim()" :aria-busy="locked || undefined">
          <Loader2 v-if="locked" :size="14" class="k-spin" aria-hidden="true" />
          {{ busy ? 'Saving…' : discovering ? 'Checking provider…' : verified ? (harness ? 'Save harness identity' : 'Save provider connection') : result && !result.ok ? 'Retry provider check' : 'Verify & connect' }}
        </button>
      </footer>
    </form>
  </div>
</template>
