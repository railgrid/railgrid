<!-- Unified two-column provider & model setup workbench: configure and verify
     provider credentials on the left, review live summary & configure selected
     models on the right. -->
<script setup lang="ts">
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowLeft, Eye, EyeOff, Loader2, Server, Star, X } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { api, errorMessage, type ProviderDraft } from '../api'
import ModelPickerList from '../components/ModelPickerList.vue'
import ModelSettingsFields from '../components/ModelSettingsFields.vue'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { ANTIGRAVITY_CREDENTIAL_OPTIONS, CLAUDE_CODE_KEYS, CODEX_CREDENTIAL_OPTIONS, PROVIDER_PRESETS, harnessAuthCommandTarget, providerPreset, type ProviderFamily } from '../conn-defs'
import { endpointInputError, isValidEndpoint } from '../endpoint'
import { addonHref } from '../links'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import { brandForPreset, defaultEndpointForPreset, planModelCreations, recommendedModelsFor } from '../model-picker'
import { emptyDraft, settingsOf, type DraftErrors, type ModelSettingsDraft } from '../model-settings'
import { uniqueName } from '../reasoning'
import type { ProbeResult } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ family: ProviderFamily }>()
const emit = defineEmits<{ cancel: []; saved: [providerName: string, modelNames: string[]]; navigate: [subPath: string] }>()

const NAME = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/

const existing = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const existingModels = useRead(() => api.listModels(), undefined, ['models'])

const presets = computed(() => PROVIDER_PRESETS.filter(item => item.family === props.family))
const preset = ref(presets.value[0].id)
watch(() => props.family, () => {
  preset.value = presets.value[0].id
})

const current = computed(() => providerPreset(preset.value))
const harness = computed(() => current.value.family === 'harness')
const standardEndpoint = computed(() => defaultEndpointForPreset(current.value))

const baseURL = ref(current.value.baseURL)
const credential = ref('')
const showKey = ref(false)
const secretKey = ref<string>(CLAUDE_CODE_KEYS[0].value)
const codexCredential = ref<string>(CODEX_CREDENTIAL_OPTIONS[0].value)
const antigravityCredential = ref<string>(ANTIGRAVITY_CREDENTIAL_OPTIONS[0].value)
const name = ref('')
const nameTouched = ref(false)
const connAdvancedOpen = ref(false)

const busy = ref(false)
const discovering = ref(false)
const result = ref<ProbeResult | null>(null)
const verifiedFingerprint = ref('')
const createdProviderName = ref<string | null>(null)
const createdModelNames = ref<string[]>([])
const createdDefault = ref(false)
const fieldError = ref('')
const fieldErrorTarget = ref<'endpoint' | 'key' | 'name' | null>(null)
const saveError = ref('')

// Model selection (chat only, unlocked inline upon verification).
const selectedModels = ref<string[]>([])
const defaultModelID = ref('')
const makeDefault = ref(false)
const defaultTouched = ref(false)
const settings = ref<ModelSettingsDraft>(emptyDraft(''))
const settingsErrors = ref<DraftErrors>({})

const suggestedName = computed(() => uniqueName(current.value.id === 'custom' ? 'gateway' : current.value.id, (existing.value.value ?? []).map(p => p.name)))
watch(suggestedName, value => { if (!nameTouched.value) name.value = value }, { immediate: true })
watch(preset, () => {
  credential.value = ''
  showKey.value = false
  secretKey.value = CLAUDE_CODE_KEYS[0].value
  codexCredential.value = CODEX_CREDENTIAL_OPTIONS[0].value
  antigravityCredential.value = ANTIGRAVITY_CREDENTIAL_OPTIONS[0].value
  baseURL.value = current.value.baseURL
  result.value = null
  verifiedFingerprint.value = ''
  selectedModels.value = []
  defaultModelID.value = ''
  createdProviderName.value = null
  createdModelNames.value = []
  createdDefault.value = false
  fieldError.value = ''
  fieldErrorTarget.value = null
  saveError.value = ''
  settingsErrors.value = {}
  settings.value = emptyDraft('')
})
watch(baseURL, () => {
  credential.value = ''
  selectedModels.value = []
})
onBeforeUnmount(() => { credential.value = '' })

const endpointError = computed(() => current.value.editableURL ? endpointInputError(baseURL.value) : '')
const isHostAuth = computed(() =>
  (current.value.type === 'claude-code' && secretKey.value === 'host') ||
  (current.value.type === 'codex' && codexCredential.value === 'host') ||
  (current.value.type === 'antigravity' && antigravityCredential.value === 'host'),
)
const hostAuthCommand = computed(() => `railgrid-agent harness login ${harnessAuthCommandTarget(current.value.type)}`)
const draft = computed<ProviderDraft>(() => ({
  type: current.value.type,
  authMode: harness.value ? (isHostAuth.value ? 'host' : 'secret') : undefined,
  baseURL: harness.value ? undefined : baseURL.value.trim() || undefined,
  secretKey: isHostAuth.value
    ? undefined
    : current.value.type === 'claude-code'
      ? secretKey.value
      : current.value.type === 'antigravity'
        ? antigravityCredential.value
        : undefined,
  credential: isHostAuth.value ? undefined : credential.value.trim(),
}))
const fingerprint = computed(() => JSON.stringify([draft.value.type, draft.value.authMode, draft.value.baseURL, draft.value.secretKey, draft.value.credential]))
const verified = computed(() => verifiedFingerprint.value === fingerprint.value && !!result.value?.ok)
watch(fingerprint, () => {
  createdProviderName.value = null
  createdModelNames.value = []
  createdDefault.value = false
  if (verifiedFingerprint.value !== fingerprint.value) {
    result.value = null
    verifiedFingerprint.value = ''
    saveError.value = ''
    fieldError.value = ''
    fieldErrorTarget.value = null
    selectedModels.value = []
  }
})
watch(name, () => {
  createdProviderName.value = null
  createdModelNames.value = []
  createdDefault.value = false
})

const noDefaultYet = computed(() => existingModels.loaded.value && !(existingModels.value.value ?? []).some(m => m.markedDefault))
watch(noDefaultYet, value => {
  if (value && !defaultTouched.value) makeDefault.value = true
}, { immediate: true })

watch(selectedModels, ids => {
  if (!ids.includes(defaultModelID.value)) defaultModelID.value = ids[0] ?? ''
  if (ids.length === 1) {
    settings.value = { ...settings.value, displayName: ids[0] }
  } else {
    settings.value = { ...settings.value, displayName: '' }
  }
})

const locked = computed(() => busy.value || discovering.value)
const credentialLabel = computed(() => {
  if (isHostAuth.value) return 'Host login (edge-managed)'
  if (current.value.type === 'codex') return 'auth.json'
  if (current.value.type === 'claude-code') return secretKey.value === 'apiKey' ? 'Anthropic API key' : 'Claude Code token'
  if (current.value.type === 'antigravity') {
    return antigravityCredential.value === 'adc.json' ? 'GCP ADC JSON' : 'Gemini API key'
  }
  return 'API key'
})
const credentialPlaceholder = computed(() => {
  if (current.value.type === 'codex') return '{"tokens": …}'
  if (current.value.type === 'claude-code' && secretKey.value === 'oauthToken') return 'Paste token from claude setup-token'
  if (current.value.type === 'antigravity' && antigravityCredential.value === 'adc.json') return '{"type": "authorized_user", …}'
  return 'Paste your API key'
})

const effectiveSecretKey = computed(() => {
  if (isHostAuth.value) return ''
  if (current.value.type === 'claude-code') return secretKey.value
  if (current.value.type === 'codex') return 'auth.json'
  if (current.value.type === 'antigravity') return antigravityCredential.value
  return 'apiKey'
})

const summaryEndpoint = computed(() => {
  if (harness.value) return 'Edge machine'
  return current.value.editableURL ? (baseURL.value.trim() || 'Not set') : standardEndpoint.value
})
const resolvedName = computed(() => name.value.trim() || (nameTouched.value ? '' : suggestedName.value))
const summaryName = computed(() => resolvedName.value || 'Not set')

const verificationBadge = computed<{ label: string; tone: 'success' | 'warning' | 'danger' | 'muted' }>(() => {
  if (discovering.value) return { label: 'Checking…', tone: 'warning' }
  if (verified.value && result.value) {
    return {
      label: isHostAuth.value ? 'Host login configured' : harness.value ? 'Credential checked' : `Verified · ${result.value.models.length} models`,
      tone: 'success',
    }
  }
  if (result.value && !result.value.ok) return { label: 'Check failed', tone: 'danger' }
  return { label: 'Not verified', tone: 'muted' }
})

function toggleDefaultFor(id: string) {
  defaultTouched.value = true
  if (makeDefault.value && defaultModelID.value === id) {
    makeDefault.value = false
  } else {
    makeDefault.value = true
    defaultModelID.value = id
  }
}

function removeSelected(id: string) {
  if (locked.value) return
  selectedModels.value = selectedModels.value.filter(item => item !== id)
}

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
  if (isHostAuth.value) return true
  const value = credential.value.trim()
  if (!value) {
    fieldErrorTarget.value = 'key'
    fieldError.value = current.value.type === 'codex'
      ? 'Paste the contents of the auth.json file created by codex login.'
      : current.value.type === 'antigravity' && antigravityCredential.value === 'adc.json'
        ? 'Paste the contents of your GCP application_default_credentials.json file.'
        : `Enter the ${credentialLabel.value}.`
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
  } else if (current.value.type === 'antigravity' && antigravityCredential.value === 'adc.json') {
    try {
      const parsed = JSON.parse(value) as Record<string, unknown>
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed) || typeof parsed.type !== 'string' || !parsed.type.trim()) throw new Error()
    } catch {
      fieldErrorTarget.value = 'key'
      fieldError.value = 'This is not a valid GCP ADC JSON object. Paste application_default_credentials.json (must include a "type" field).'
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
  if (createdProviderName.value && createdProviderName.value === name.value) return true
  if (NAME.test(name.value) && name.value.length <= 253) {
    if ((existing.value.value ?? []).some(p => p.name === name.value)) {
      fieldErrorTarget.value = 'name'
      fieldError.value = 'A provider connection with this name already exists. Choose another name.'
      connAdvancedOpen.value = true
      return false
    }
    return true
  }
  fieldErrorTarget.value = 'name'
  fieldError.value = 'Use lowercase letters and numbers separated by hyphens for the name.'
  connAdvancedOpen.value = true
  return false
}

async function discover(): Promise<boolean> {
  if (locked.value || !valid()) return false
  const snapshot = fingerprint.value
  discovering.value = true
  result.value = null
  try {
    const answer = await api.testProvider(NAME.test(name.value) ? name.value : 'draft', draft.value)
    if (snapshot !== fingerprint.value) return false
    result.value = presentModelProbeResult(answer, 'discover')
    if (answer.ok) {
      verifiedFingerprint.value = snapshot
      if (!harness.value && selectedModels.value.length === 0) {
        const firstRecommended = recommendedModelsFor(current.value.type, answer.models)[0]
        if (firstRecommended) {
          selectedModels.value = [firstRecommended]
          defaultModelID.value = firstRecommended
        }
      }
    }
    return answer.ok
  } catch (e) {
    if (snapshot === fingerprint.value) result.value = presentModelProbeResult(failedProbe(e), 'discover')
    return false
  } finally {
    discovering.value = false
  }
}

async function save(options: { skipVerification?: boolean; skipModels?: boolean } = {}) {
  const { skipVerification = false, skipModels = false } = options
  if (locked.value) return
  if (!valid() || !validName()) return

  const addingModels = !harness.value && !skipModels && selectedModels.value.length > 0
  let modelValues = settingsOf(settings.value).settings
  if (addingModels) {
    const draftForSave = selectedModels.value.length > 1 ? { ...settings.value, displayName: '' } : settings.value
    const checked = settingsOf(draftForSave)
    settingsErrors.value = checked.errors
    if (!checked.settings) return
    modelValues = checked.settings
  }

  if (!skipVerification && !verified.value && !(await discover())) return

  busy.value = true
  saveError.value = ''
  try {
    let providerName = createdProviderName.value
    if (!providerName || providerName !== name.value) {
      await api.createProvider(name.value, draft.value)
      providerName = name.value
      createdProviderName.value = providerName
    }

    let plans: ReturnType<typeof planModelCreations> = []
    if (addingModels && modelValues) {
      const existingNames = [...(existingModels.value.value ?? []).map(m => m.name), ...createdModelNames.value]
      plans = planModelCreations(
        selectedModels.value,
        existingNames,
        { makeDefault: makeDefault.value && !createdDefault.value, defaultID: defaultModelID.value },
      )
      for (const plan of plans) {
        const created = await api.createModel(plan.name, providerName, plan.id, {
          ...modelValues,
          default: plan.isDefault,
        })
        createdModelNames.value.push(created.name)
        if (plan.isDefault) {
          createdDefault.value = true
          makeDefault.value = false
          defaultTouched.value = true
        }
        selectedModels.value = selectedModels.value.filter(id => id !== plan.id)
      }
    }

    if (createdDefault.value) {
      const others = (existingModels.value.value ?? []).filter(m => m.markedDefault && !createdModelNames.value.includes(m.name))
      if (others.length) {
        try {
          for (const other of others) await api.unsetDefault(other.name)
        } catch (e) {
          credential.value = ''
          const savedModels = [...createdModelNames.value]
          toast('info', savedModels.length
            ? `Connected ${providerName} and added ${savedModels.length} model${savedModels.length === 1 ? '' : 's'}, but could not clear the previous workspace default: ${errorMessage(e)}`
            : `Connected ${providerName}, but could not clear the previous workspace default: ${errorMessage(e)}`)
          emit('saved', providerName, savedModels)
          return
        }
      }
    }

    credential.value = ''
    const savedModels = [...createdModelNames.value]
    if (harness.value) {
      toast('info', 'Harness identity added.')
    } else if (savedModels.length) {
      toast('info', `Connected ${providerName} and added ${savedModels.length} model${savedModels.length === 1 ? '' : 's'}.`)
    } else {
      toast('info', 'Provider connected.')
    }
    emit('saved', providerName, savedModels)
  } catch (e) {
    const providerSaved = createdProviderName.value
    const createdCount = createdModelNames.value.length
    if (providerSaved && createdCount) {
      saveError.value = `Provider ${providerSaved} and ${createdCount} model${createdCount === 1 ? '' : 's'} saved before this error: ${errorMessage(e)}. Remaining models are still selected to retry.`
    } else if (providerSaved) {
      saveError.value = `Provider ${providerSaved} saved before adding models failed: ${errorMessage(e)}. Remaining models are still selected to retry.`
    } else {
      saveError.value = errorMessage(e)
    }
  } finally {
    busy.value = false
  }
}

async function onPrimarySubmit() {
  if (!harness.value && !verified.value) {
    await discover()
    return
  }
  await save()
}

function follow(event: MouseEvent, subPath: string) {
  if (locked.value) {
    event.preventDefault()
    return
  }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  if (credential.value) {
    void confirmDialog({ title: 'Discard connection changes?', message: 'Your unsaved changes will be lost.', confirmLabel: 'Discard changes' }).then(ok => {
      if (ok) emit('navigate', subPath)
    })
    return
  }
  emit('navigate', subPath)
}

async function cancel() {
  if (busy.value || discovering.value) return
  if (credential.value && !(await confirmDialog({ title: 'Discard connection changes?', message: 'Your unsaved changes will be lost.', confirmLabel: 'Discard changes' }))) return
  emit('cancel')
}

const primaryLabel = computed(() => {
  if (busy.value) return 'Saving…'
  if (discovering.value) return harness.value ? 'Checking credential…' : 'Checking provider…'
  if (harness.value) return verified.value ? 'Save harness identity' : 'Verify & add identity'
  if (verified.value) {
    const count = selectedModels.value.length
    return count ? `Connect & add ${count} model${count === 1 ? '' : 's'}` : 'Save provider connection'
  }
  return result.value && !result.value.ok ? 'Retry provider check' : 'Verify & continue'
})

const backTarget = computed(() => (harness.value ? 'providers' : 'models'))
const backLabel = computed(() => (harness.value ? 'Provider connections' : 'Models'))
</script>

<template>
  <div class="k-create-page ai-create-page">
    <a class="k-btn k-btn--ghost k-back-action" :href="addonHref(backTarget)" :aria-disabled="locked ? 'true' : undefined" @click="follow($event, backTarget)">
      <ArrowLeft :stroke-width="1.75" aria-hidden="true" /> {{ backLabel }}
    </a>
    <header class="k-create-header">
      <h2 class="k-create-title">{{ harness ? 'Add harness identity' : 'Connect a model provider' }}</h2>
      <p class="k-create-description">{{ harness ? 'Add a coding agent login stored in this workspace.' : 'Verify your API key, then pick and configure the models agents and apps in this workspace may use.' }}</p>
    </header>

    <form class="k-create-surface k-create-surface--guided ai-create-surface k-model-form" :aria-label="harness ? 'Harness identity form' : 'Provider connection form'" novalidate :aria-busy="locked" @submit.prevent="onPrimarySubmit">
      <div class="k-create-body k-create-body--guided">
        <div class="k-create-fields">
          <section class="k-model-form-section ai-section--first" aria-labelledby="provider-connection-heading">
            <div class="k-model-form-row">
              <h2 id="provider-connection-heading" class="k-model-form-heading">{{ harness ? 'Harness CLI' : 'Provider connection' }}</h2>
              <a
                class="ai-link"
                :href="addonHref(harness ? 'create/provider' : 'create/provider/harness')"
                :aria-disabled="locked ? 'true' : undefined"
                @click="follow($event, harness ? 'create/provider' : 'create/provider/harness')"
              >{{ harness ? 'Connect an API provider instead' : 'Use a CLI harness login instead' }}</a>
            </div>

            <div :class="harness ? 'ai-harness-tiles' : 'ai-provider-tiles'" role="group" :aria-label="harness ? 'Harness CLI' : 'Model provider'">
              <button
                v-for="item in presets"
                :key="item.id"
                type="button"
                class="ai-provider-tile"
                :aria-pressed="preset === item.id"
                :disabled="locked"
                @click="preset = item.id"
              >
                <span class="ai-provider-tile__top">
                  <AIProviderBrandIcon v-if="brandForPreset(item.id)" :brand="brandForPreset(item.id)" :size="18" />
                  <Server v-else :size="18" :stroke-width="1.75" class="ai-provider-tile__icon" aria-hidden="true" />
                  <span v-if="preset === item.id" class="ai-active-dot" aria-hidden="true" />
                </span>
                <span class="ai-provider-tile__label">{{ item.id === 'claude-code' ? 'Claude Code' : item.id === 'codex' ? 'Codex' : item.id === 'antigravity' ? 'Antigravity' : item.label }}</span>
                <span v-if="harness && item.origin" class="k-model-form-hint">{{ item.id === 'claude-code' ? 'Host login, OAuth token, or API key' : item.id === 'codex' ? 'Host login or auth.json' : 'Host login, Gemini API key, or GCP ADC' }}</span>
              </button>
            </div>

            <template v-if="!harness">
              <label v-if="current.editableURL" class="k-model-form-field"><span id="ai-provider-url-label">API endpoint (required)</span>
                <input id="model-base-url" v-model="baseURL" class="k-input ai-mono" name="baseURL" type="url" required aria-required="true" placeholder="https://your-provider.example/v1" :disabled="locked" aria-labelledby="ai-provider-url-label" :aria-invalid="Boolean(endpointError || fieldErrorTarget === 'endpoint')" aria-describedby="provider-url-help">
                <span id="provider-url-help" class="k-model-form-hint">Must be OpenAI-compatible; the add-on checks <code>GET /models</code>.</span>
                <span v-if="endpointError && fieldErrorTarget !== 'endpoint'" class="k-model-form-hint" role="alert">{{ endpointError }}</span>
              </label>
              <p v-else class="k-model-form-hint">Standard endpoint: <code>{{ standardEndpoint }}</code></p>
            </template>
            <p v-else-if="current.origin" class="k-model-form-hint">{{ current.origin }}</p>
          </section>

          <section class="k-model-form-section" aria-labelledby="provider-key-heading">
            <div class="k-model-form-row">
              <h2 id="provider-key-heading" class="k-model-form-heading">{{ harness ? 'Credential' : 'API key' }}</h2>
              <span class="k-model-form-hint">{{ isHostAuth ? 'Edge-managed host session · no workspace Secret' : 'Stored as a workspace Secret · never returned to the browser' }}</span>
            </div>

            <div v-if="current.type === 'claude-code'" class="ai-choice-list" role="group" aria-label="Authentication mode">
              <button
                v-for="opt in CLAUDE_CODE_KEYS"
                :key="opt.value"
                type="button"
                class="ai-choice-pill"
                :aria-pressed="secretKey === opt.value"
                :disabled="locked"
                @click="secretKey = opt.value; credential = ''"
              >{{ opt.label }}</button>
            </div>
            <div v-else-if="current.type === 'codex'" class="ai-choice-list" role="group" aria-label="Authentication mode">
              <button
                v-for="opt in CODEX_CREDENTIAL_OPTIONS"
                :key="opt.value"
                type="button"
                class="ai-choice-pill"
                :aria-pressed="codexCredential === opt.value"
                :disabled="locked"
                @click="codexCredential = opt.value; credential = ''"
              >{{ opt.label }}</button>
            </div>
            <div v-else-if="current.type === 'antigravity'" class="ai-choice-list" role="group" aria-label="Authentication mode">
              <button
                v-for="opt in ANTIGRAVITY_CREDENTIAL_OPTIONS"
                :key="opt.value"
                type="button"
                class="ai-choice-pill"
                :aria-pressed="antigravityCredential === opt.value"
                :disabled="locked"
                @click="antigravityCredential = opt.value; credential = ''"
              >{{ opt.label }}</button>
            </div>

            <div v-if="isHostAuth" class="k-model-form-field">
              <p class="k-model-form-hint">No secret is stored in the workspace. Opt each Linux or macOS edge into host login on its Edges page and sign in once with <code>{{ hostAuthCommand }}</code>.</p>
              <div class="ai-form-actions ai-self-start">
                <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="discover">
                  <Loader2 v-if="discovering" :size="14" class="k-spin" aria-hidden="true" />
                  {{ discovering ? 'Checking…' : verified ? 'Re-check' : 'Check configuration' }}
                </button>
              </div>
            </div>
            <label v-else :for="'model-credential'" class="k-model-form-field">
              <span>{{ credentialLabel }}</span>
              <template v-if="current.type === 'codex' || (current.type === 'antigravity' && antigravityCredential === 'adc.json')">
                <textarea id="model-credential" v-model="credential" class="k-input ai-mono" rows="5" spellcheck="false" :placeholder="credentialPlaceholder" :disabled="locked" :aria-invalid="fieldErrorTarget === 'key'" />
                <div class="ai-form-actions ai-self-start">
                  <button type="button" class="k-btn k-btn--ghost" :disabled="locked || !credential.trim()" @click="discover">
                    <Loader2 v-if="discovering" :size="14" class="k-spin" aria-hidden="true" />
                    {{ discovering ? 'Checking…' : verified ? 'Re-check' : 'Check credential' }}
                  </button>
                </div>
              </template>
              <div v-else class="ai-credential-row">
                <div class="ai-password-wrap">
                  <input
                    id="model-credential"
                    v-model="credential"
                    class="k-input k-input--eye"
                    :class="{ 'ai-mono': showKey }"
                    :type="showKey ? 'text' : 'password'"
                    name="apiKey"
                    autocomplete="new-password"
                    :placeholder="credentialPlaceholder"
                    :disabled="locked"
                    aria-required="true"
                    :aria-invalid="fieldErrorTarget === 'key'"
                  >
                  <button
                    type="button"
                    class="ai-eye-btn"
                    :aria-label="showKey ? 'Hide key' : 'Show key'"
                    :title="showKey ? 'Hide key' : 'Show key'"
                    :disabled="locked"
                    @click="showKey = !showKey"
                  >
                    <EyeOff v-if="showKey" :size="15" :stroke-width="1.75" aria-hidden="true" />
                    <Eye v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </div>
                <button type="button" class="k-btn k-btn--ghost" :disabled="locked || !credential.trim()" @click="discover">
                  <Loader2 v-if="discovering" :size="14" class="k-spin" aria-hidden="true" />
                  {{ discovering ? 'Checking…' : verified ? 'Re-check' : harness ? 'Check credential' : 'Verify key' }}
                </button>
              </div>
            </label>

            <InlineNotification v-if="fieldError" id="provider-connection-error" tone="error" :message="fieldError" />

            <InlineNotification
              v-if="verified && result"
              tone="success"
              :title="isHostAuth ? 'Host login configured' : harness ? 'Credential checked' : 'Provider access verified'"
              :message="isHostAuth ? (result.message || 'Host login is configured for this harness.') : harness ? 'The login format passed validation.' : `${result.models.length} model${result.models.length === 1 ? '' : 's'} listed by ${current.label}.`"
            />
            <template v-else-if="result && !result.ok">
              <InlineNotification tone="error" :message="result.error" />
              <TechnicalDetails compact :diagnostic="result.technicalDiagnostic" />
            </template>

            <details class="ai-advanced" :open="connAdvancedOpen" @toggle="connAdvancedOpen = ($event.target as HTMLDetailsElement).open">
              <summary>{{ harness ? 'Identity settings' : 'Connection settings' }} <span class="ai-muted">· Saved as <code>{{ summaryName }}</code></span></summary>
              <label for="provider-connection-name" class="k-model-form-field">{{ harness ? 'Identity name' : 'Connection name' }}
                <input id="provider-connection-name" v-model="name" class="k-input ai-mono" :placeholder="suggestedName" :disabled="locked" maxlength="253" autocomplete="off" :aria-invalid="fieldErrorTarget === 'name'" @input="nameTouched = true">
                <span class="k-model-form-hint">Workspace resource name. Lowercase letters, numbers, and hyphens.</span>
              </label>
            </details>
          </section>

          <section v-if="!harness && verified" class="k-model-form-section" aria-labelledby="provider-models-heading">
            <div class="k-model-form-row">
              <h2 id="provider-models-heading" class="k-model-form-heading">Models to add</h2>
              <span class="k-model-form-hint">{{ result?.models.length ?? 0 }} available</span>
            </div>

            <ModelPickerList v-model="selectedModels" :models="result?.models ?? []" :provider-type="current.type" :disabled="locked" />
          </section>
        </div>

        <CreateGuidance
          v-if="harness || !verified"
          title="Connection summary"
          :description="harness
            ? 'Verify the credential format before saving this identity for coding agents running on edge machines.'
            : 'Verify your key to inspect available models and add them to this workspace in the same step.'"
          values-heading="Connection details"
          :values="[
            { label: 'Provider', value: current.label },
            { label: harness ? 'Target' : 'Endpoint', value: summaryEndpoint, technical: true },
            { label: 'Resource name', value: summaryName, technical: true },
            {
              label: isHostAuth ? 'Authentication' : 'Secret',
              value: isHostAuth
                ? 'Host login (edge-managed, no workspace secret)'
                : (resolvedName ? `${resolvedName}-key · ${effectiveSecretKey}` : 'Not set'),
              technical: !isHostAuth,
            },
          ]"
        />
        <aside v-else class="k-create-guidance" aria-labelledby="connection-summary-heading">
          <div class="k-model-form-row">
            <h2 id="connection-summary-heading" class="k-model-form-heading">Connection summary</h2>
            <StatusBadge :status="verificationBadge.label" :tone="verificationBadge.tone" />
          </div>

          <dl class="ai-summary-dl">
            <div><dt>Provider</dt><dd>{{ current.label }}</dd></div>
            <div>
              <dt>{{ harness ? 'Target' : 'Endpoint' }}</dt>
              <dd><code>{{ summaryEndpoint }}</code></dd>
            </div>
            <div><dt>Resource name</dt><dd><code>{{ summaryName }}</code></dd></div>
            <div>
              <dt>{{ isHostAuth ? 'Authentication' : 'Secret' }}</dt>
              <dd v-if="isHostAuth">Host login (edge-managed, no workspace secret)</dd>
              <dd v-else><code>{{ resolvedName ? `${resolvedName}-key · ${effectiveSecretKey}` : 'Not set' }}</code></dd>
            </div>
          </dl>

          <div class="ai-aside-section">
            <div class="k-model-form-row">
              <h3 class="k-model-form-heading">Selected models</h3>
              <span class="k-model-form-hint">{{ selectedModels.length }} selected</span>
            </div>

            <div v-if="!selectedModels.length" class="ai-aside-empty">
              <p class="ai-aside-empty__title">No models selected</p>
              <p class="k-model-form-hint">Select models from the catalog on the left to enable them right away, or choose <strong>Save provider only</strong> below.</p>
            </div>

            <template v-else>
              <ul class="ai-selection-list" aria-label="Models staged to add">
                <li v-for="id in selectedModels" :key="id" class="ai-selection-item">
                  <code class="ai-selection-id" :title="id">{{ id }}</code>
                  <div class="ai-selection-actions">
                    <button
                      type="button"
                      class="ai-selection-default"
                      :class="{ 'is-default': makeDefault && defaultModelID === id }"
                      :aria-pressed="makeDefault && defaultModelID === id"
                      :title="makeDefault && defaultModelID === id ? 'Workspace default model (click to unset)' : `Make ${id} workspace default`"
                      :disabled="locked"
                      @click="toggleDefaultFor(id)"
                    >
                      <Star :size="13" :stroke-width="1.8" aria-hidden="true" />
                      <span>{{ makeDefault && defaultModelID === id ? 'Default' : 'Set default' }}</span>
                    </button>
                    <button
                      type="button"
                      class="ai-selection-remove"
                      :aria-label="`Remove ${id}`"
                      :title="`Remove ${id}`"
                      :disabled="locked"
                      @click="removeSelected(id)"
                    >
                      <X :size="14" :stroke-width="1.8" aria-hidden="true" />
                    </button>
                  </div>
                </li>
              </ul>

              <div class="ai-aside-settings">
                <ModelSettingsFields v-model="settings" :provider-type="current.type" :disabled="locked" :errors="settingsErrors" :hide-display-name="selectedModels.length > 1" />
              </div>
            </template>
          </div>
        </aside>
      </div>

      <footer class="k-create-actions k-create-actions--split">
        <InlineNotification v-if="saveError" tone="error" :message="saveError" />
        <div class="ai-create-actions__left">
          <button v-if="!harness && verified" type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="save({ skipModels: true })">Save provider only</button>
          <button v-else-if="result && !result.ok" type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="save({ skipVerification: true, skipModels: true })">Save without verifying</button>
        </div>
        <div class="ai-create-actions__right">
          <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="cancel">Cancel</button>
          <button type="submit" class="k-btn k-btn--primary" :disabled="locked || (!isHostAuth && !credential.trim())" :aria-busy="locked || undefined">
            <Loader2 v-if="locked" :size="14" class="k-spin" aria-hidden="true" />
            {{ primaryLabel }}
          </button>
        </div>
      </footer>
    </form>
  </div>
</template>
