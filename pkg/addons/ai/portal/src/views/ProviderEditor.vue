<!-- Unified full-width provider connection & Edge CLI login flow (Screens 7, 8,
     and 13): single auth-method switch, clean horizontal form rows, compact
     verified summary bar, and stripped selected-models queue. -->
<script setup lang="ts">
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import Tabs from '@portal/portalkit/Tabs.vue'
import { copyTextToClipboard } from '@portal/portalkit/clipboard'
import { confirmDialog } from '@portal/portalkit/confirm'
import { failureReason } from '@portal/portalkit/telemetry'
import { toast } from '@portal/portalkit/toast'
import { Check, Copy, Eye, EyeOff, Loader2, Server } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { api, errorMessage, trackEvent, type EdgeHarnessSummary, type ProviderDraft } from '../api'
import ConnectionNameDetails from '../components/ConnectionNameDetails.vue'
import ModelPickerList from '../components/ModelPickerList.vue'
import ModelSelectionQueue from '../components/ModelSelectionQueue.vue'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { PROVIDER_PRESETS, harnessNativeLoginCommand, providerPreset, type ProviderFamily } from '../conn-defs'
import { endpointInputError, isValidEndpoint } from '../endpoint'
import { addonHref } from '../links'
import { runModelCreationBatch } from '../model-batch'
import { brandForPreset, recommendedModelsFor } from '../model-picker'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import { uniqueName } from '../reasoning'
import type { ProbeResult } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ family: ProviderFamily; returnTo?: 'models' | 'providers' }>()
const emit = defineEmits<{ cancel: []; saved: [providerName: string, modelNames: string[]]; navigate: [subPath: string] }>()
const backTarget = computed(() => props.returnTo ?? 'models')
const backLabel = computed(() => (backTarget.value === 'providers' ? 'Provider connections' : 'Models'))

const NAME = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/

const existing = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const existingModels = useRead(() => api.listModels(), undefined, ['models'])
const edgeSummary = useRead<EdgeHarnessSummary>(() => (
  props.family === 'harness' && api.listEdgeSummary
    ? api.listEdgeSummary()
    : Promise.resolve<EdgeHarnessSummary>({ totalEdges: 0, byProvider: {} })
))

const presets = computed(() => PROVIDER_PRESETS.filter(item => item.family === props.family))
const preset = ref(presets.value[0].id)
watch(() => props.family, family => {
  preset.value = presets.value[0].id
  if (family === 'harness') void edgeSummary.reload?.()
})

const current = computed(() => providerPreset(preset.value))
const harness = computed(() => current.value.family === 'harness')

const baseURL = ref(current.value.baseURL)
const credential = ref('')
const showKey = ref(false)
const name = ref('')
const nameTouched = ref(false)
const connAdvancedOpen = ref(false)
const copiedCommand = ref('')
let copiedTimer: ReturnType<typeof setTimeout> | undefined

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

// Model selection (unlocked inline upon verification).
const selectedModels = ref<string[]>([])
const defaultModelID = ref('')
const makeDefault = ref(false)
const defaultTouched = ref(false)

const suggestedName = computed(() => uniqueName(current.value.id === 'custom' ? 'gateway' : current.value.id, (existing.value.value ?? []).map(p => p.name)))
watch(suggestedName, value => { if (!nameTouched.value) name.value = value }, { immediate: true })
watch(preset, () => {
  credential.value = ''
  showKey.value = false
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
})
watch(baseURL, () => {
  selectedModels.value = []
})
onBeforeUnmount(() => {
  credential.value = ''
  if (copiedTimer) clearTimeout(copiedTimer)
})

const endpointError = computed(() => current.value.editableURL ? endpointInputError(baseURL.value) : '')
const draft = computed<ProviderDraft>(() => ({
  type: current.value.type,
  authMode: harness.value ? 'host' : undefined,
  baseURL: harness.value ? undefined : baseURL.value.trim() || undefined,
  credential: harness.value ? undefined : credential.value.trim(),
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
})

const locked = computed(() => busy.value || discovering.value)
const resolvedName = computed(() => name.value.trim() || (nameTouched.value ? '' : suggestedName.value))
const summaryName = computed(() => resolvedName.value || 'Not set')

const shortPresetLabel = (id: string, fallback: string) => {
  if (id === 'google') return 'Gemini'
  if (id === 'custom') return 'Custom'
  if (id === 'claude-code') return 'Claude Code'
  if (id === 'codex') return 'Codex'
  if (id === 'antigravity') return 'Antigravity'
  return fallback
}

const credentialPlaceholder = computed(() => {
  switch (current.value.id) {
    case 'openai': return 'sk-...'
    case 'anthropic': return 'sk-ant-...'
    case 'google': return 'AIza...'
    case 'openrouter': return 'sk-or-...'
    default: return 'Paste your API key'
  }
})

const maskedCredential = computed(() => {
  const value = credential.value.trim()
  if (!value) return '••••••'
  if (value.length <= 10) return '••••••'
  return `${value.slice(0, 7)}••••••`
})

const edgeTotal = computed(() => edgeSummary.value.value?.totalEdges ?? 0)
const selectedEdgeInfo = computed(() => edgeSummary.value.value?.byProvider[current.value.type] ?? { readyEdges: [], loginRequiredEdges: [], notReadyEdges: [] })
const selectedLoginCommand = computed(() => harnessNativeLoginCommand(current.value.type))
const edgeStatusKind = computed<'loading' | 'none' | 'ready' | 'login' | 'not-ready' | 'missing'>(() => {
  if (!edgeSummary.loaded.value) return 'loading'
  if (edgeTotal.value === 0) return 'none'
  if (selectedEdgeInfo.value.readyEdges.length > 0) return 'ready'
  if (selectedEdgeInfo.value.loginRequiredEdges.length > 0) return 'login'
  if (selectedEdgeInfo.value.notReadyEdges.length > 0) return 'not-ready'
  return 'missing'
})
const edgeStatusText = computed(() => {
  switch (edgeStatusKind.value) {
    case 'loading': return 'Checking connected edges…'
    case 'none': return 'No edges connected yet'
    case 'ready': {
      const readyCount = selectedEdgeInfo.value.readyEdges.length
      return `${readyCount} of ${edgeTotal.value} edge${edgeTotal.value === 1 ? '' : 's'} signed in`
    }
    case 'login': return `Sign-in needed on connected edge${selectedEdgeInfo.value.loginRequiredEdges.length === 1 ? '' : 's'}`
    case 'not-ready': return `Not ready on connected edge${selectedEdgeInfo.value.notReadyEdges.length === 1 ? '' : 's'}`
    default: return `Not detected on connected edge${edgeTotal.value === 1 ? '' : 's'}`
  }
})

function onPresetKeydown(event: KeyboardEvent, index: number) {
  const list = presets.value
  if (!list.length) return
  let nextIndex = -1
  if (event.key === 'ArrowRight' || event.key === 'ArrowDown') nextIndex = (index + 1) % list.length
  else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') nextIndex = (index - 1 + list.length) % list.length
  else if (event.key === 'Home') nextIndex = 0
  else if (event.key === 'End') nextIndex = list.length - 1
  if (nextIndex < 0) return
  event.preventDefault()
  preset.value = list[nextIndex].id
  const currentTarget = event.currentTarget as HTMLElement | null
  const group = currentTarget?.closest?.('[role="radiogroup"]')
  const radios = group?.querySelectorAll?.<HTMLButtonElement>('[role="radio"]')
  radios?.[nextIndex]?.focus?.()
}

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

function changeKey() {
  if (locked.value) return
  verifiedFingerprint.value = ''
  result.value = null
  selectedModels.value = []
  saveError.value = ''
  fieldError.value = ''
  fieldErrorTarget.value = null
}

async function copyLoginCommand(cmd: string) {
  if (!cmd) return
  const ok = await copyTextToClipboard(cmd)
  if (!ok) {
    toast('error', 'Could not copy login command.')
    return
  }
  copiedCommand.value = cmd
  toast('info', `Copied “${cmd}”.`)
  if (copiedTimer) clearTimeout(copiedTimer)
  copiedTimer = setTimeout(() => { copiedCommand.value = '' }, 1800)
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
  if (harness.value) return true
  const value = credential.value.trim()
  if (!value) {
    fieldErrorTarget.value = 'key'
    fieldError.value = 'Enter the API key.'
    return false
  }
  if (/\s/.test(value)) {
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

  if (!skipVerification && !verified.value && !(await discover())) return

  busy.value = true
  saveError.value = ''
  try {
    let providerName = createdProviderName.value
    if (!providerName || providerName !== name.value) {
      await api.createProvider(name.value, draft.value)
      trackEvent('model_provider_created', { provider_type: draft.value.type })
      providerName = name.value
      createdProviderName.value = providerName
    }

    let savedModels = [...createdModelNames.value]
    if (addingModels) {
      const batch = await runModelCreationBatch(
        {
          createModel: (modelResName, provider, id, settings) => api.createModel(modelResName, provider, id, settings),
          unsetDefault: modelResName => api.unsetDefault(modelResName),
          onModelCreated: providerType => trackEvent('model_created', { provider_type: providerType }),
        },
        {
          providerName,
          providerType: draft.value.type,
          selectedIDs: selectedModels.value,
          existingModels: existingModels.value.value ?? [],
          createdModelNames: createdModelNames.value,
          makeDefault: makeDefault.value,
          defaultID: defaultModelID.value,
          createdDefault: createdDefault.value,
          onItemCreated: (plan, createdName) => {
            createdModelNames.value.push(createdName)
            if (plan.isDefault) {
              createdDefault.value = true
              makeDefault.value = false
              defaultTouched.value = true
            }
            selectedModels.value = selectedModels.value.filter(id => id !== plan.id)
          },
        },
      )
      savedModels = batch.savedNames
      if (batch.unsetDefaultError) {
        credential.value = ''
        toast('info', savedModels.length
          ? `Connected ${providerName} and added ${savedModels.length} model${savedModels.length === 1 ? '' : 's'}, but could not clear the previous workspace default: ${errorMessage(batch.unsetDefaultError)}`
          : `Connected ${providerName}, but could not clear the previous workspace default: ${errorMessage(batch.unsetDefaultError)}`)
        emit('saved', providerName, savedModels)
        return
      }
    }

    credential.value = ''
    if (harness.value) {
      toast('info', 'CLI login connected.')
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
      trackEvent('model_provider_failed', { provider_type: draft.value.type, reason: failureReason(e) })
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

async function confirmDiscard(): Promise<boolean> {
  if (!credential.value) return true
  return confirmDialog({ title: 'Discard connection changes?', message: 'Your unsaved changes will be lost.', confirmLabel: 'Discard changes' })
}

async function goBack() {
  if (locked.value) return
  if (await confirmDiscard()) emit('navigate', backTarget.value)
}

function switchMode(target: ProviderFamily) {
  if (locked.value || target === props.family) return
  const subPath = target === 'harness' ? 'create/provider/harness' : 'create/provider'
  void confirmDiscard().then(ok => {
    if (ok) emit('navigate', subPath)
  })
}

async function cancel() {
  if (busy.value || discovering.value) return
  if (await confirmDiscard()) emit('cancel')
}

const primaryLabel = computed(() => {
  if (busy.value) return 'Connecting…'
  if (discovering.value) return harness.value ? 'Checking…' : 'Checking provider…'
  if (harness.value) return 'Connect'
  if (verified.value) {
    const count = selectedModels.value.length
    return count ? `Connect & add ${count} model${count === 1 ? '' : 's'}` : 'Connect provider'
  }
  return result.value && !result.value.ok ? 'Retry provider check' : 'Verify & continue'
})

const pageSubtitle = computed(() => (
  !harness.value && verified.value
    ? 'Choose which discovered models to enable in this workspace.'
    : 'Connect an API key or edge CLI login to enable models in this workspace.'
))

const authTabs = computed(() => [
  { id: 'chat', label: 'API key', disabled: locked.value },
  { id: 'harness', label: 'Edge CLI login', disabled: locked.value },
])
</script>

<template>
  <div class="k-create-page ai-create-page">
    <ResourceBackLink :href="addonHref(backTarget)" :disabled="locked" :before-thread-return="confirmDiscard" @back="goBack">{{ backLabel }}</ResourceBackLink>
    <header class="k-create-header">
      <h2 class="k-create-title">Connect a model provider</h2>
      <p class="k-create-description">{{ pageSubtitle }}</p>
    </header>

    <form class="ai-surface" aria-label="Provider connection form" novalidate :aria-busy="locked" @submit.prevent="onPrimarySubmit">
      <!-- Mode switcher bar (Screens 7 & 13) -->
      <div v-if="harness || !verified" class="ai-mode-bar">
        <Tabs
          :tabs="authTabs"
          :active="harness ? 'harness' : 'chat'"
          variant="secondary"
          mode="tablist"
          aria-label="Authentication method"
          @select="(id: string) => switchMode(id as ProviderFamily)"
        />
      </div>

      <!-- Compact verified summary bar (Screen 8) -->
      <div v-else class="ai-summary-bar">
        <div class="ai-summary-bar__left">
          <span class="ai-summary-provider">
            <AIProviderBrandIcon v-if="brandForPreset(current.id)" :brand="brandForPreset(current.id)" :size="15" />
            <Server v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ current.label }}</span>
          </span>
          <span class="ai-sep" aria-hidden="true">·</span>
          <span class="ai-summary-key">{{ maskedCredential }}</span>
          <span class="ai-sep" aria-hidden="true">·</span>
          <span class="ai-status-ok"><Check :size="13" :stroke-width="2.4" aria-hidden="true" /><span>Verified</span></span>
        </div>
        <div class="ai-summary-bar__right">
          <button type="button" class="ai-quiet-btn" :disabled="locked" @click="discover">
            <Loader2 v-if="discovering" :size="12" class="k-spin" aria-hidden="true" />
            {{ discovering ? 'Checking…' : 'Re-check' }}
          </button>
          <button type="button" class="ai-quiet-btn" :disabled="locked" @click="changeKey">Change key</button>
        </div>
      </div>

      <!-- Screen 7: API key initial setup -->
      <template v-if="!harness && !verified">
        <div class="ai-hrow">
          <div class="ai-hrow__meta">
            <span class="ai-hrow__label">Provider</span>
          </div>
          <div class="ai-hrow__control">
            <div class="ai-provider-strip" role="radiogroup" aria-label="Provider">
              <button
                v-for="(item, index) in presets"
                :key="item.id"
                type="button"
                class="ai-provider-pill"
                :class="{ 'is-active': preset === item.id }"
                role="radio"
                :aria-checked="preset === item.id"
                :tabindex="preset === item.id ? 0 : -1"
                :disabled="locked"
                @click="preset = item.id"
                @keydown="onPresetKeydown($event, index)"
              >
                <AIProviderBrandIcon v-if="brandForPreset(item.id)" :brand="brandForPreset(item.id)" :size="15" />
                <Server v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ shortPresetLabel(item.id, item.label) }}</span>
              </button>
            </div>

            <label v-if="current.editableURL" for="model-base-url" class="k-model-form-field ai-endpoint-field">
              <span>API endpoint</span>
              <input
                id="model-base-url"
                v-model="baseURL"
                class="k-input ai-mono ai-input-bounded"
                name="baseURL"
                type="url"
                required
                aria-required="true"
                placeholder="https://your-provider.example/v1"
                :disabled="locked"
                :aria-invalid="Boolean(endpointError || fieldErrorTarget === 'endpoint')"
                aria-describedby="provider-url-help"
              >
              <span id="provider-url-help" class="k-model-form-hint">Must be OpenAI-compatible; Railgrid checks <code>GET /models</code>.</span>
              <span v-if="endpointError && fieldErrorTarget !== 'endpoint'" class="k-model-form-hint ai-danger" role="alert">{{ endpointError }}</span>
            </label>
          </div>
        </div>

        <div class="ai-hrow">
          <div class="ai-hrow__meta">
            <label class="ai-hrow__label" for="model-credential">API key</label>
            <p class="ai-hrow__desc">Encrypted at rest in this workspace. Never shown again.</p>
          </div>
          <div class="ai-hrow__control">
            <div class="ai-password-wrap ai-input-bounded">
              <input
                id="model-credential"
                v-model="credential"
                class="k-input ai-credential-input"
                :class="{ 'k-input--eye': credential.trim().length > 0, 'ai-mono': showKey }"
                :type="showKey ? 'text' : 'password'"
                name="apiKey"
                autocomplete="new-password"
                :placeholder="credentialPlaceholder"
                :disabled="locked"
                aria-required="true"
                :aria-invalid="fieldErrorTarget === 'key'"
              >
              <button
                v-if="credential.trim().length > 0"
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

            <InlineNotification v-if="fieldError" id="provider-connection-error" tone="error" :message="fieldError" />
            <template v-if="result && !result.ok">
              <InlineNotification tone="error" :message="result.error" />
              <TechnicalDetails compact :diagnostic="result.technicalDiagnostic" />
            </template>

            <ConnectionNameDetails
              v-model:name="name"
              v-model:open="connAdvancedOpen"
              :summary-name="summaryName"
              :placeholder="suggestedName"
              :disabled="locked"
              :invalid="fieldErrorTarget === 'name'"
              @touched="nameTouched = true"
            />
          </div>
        </div>
      </template>

      <!-- Screen 8: Verified model selection workbench -->
      <div v-else-if="!harness && verified" class="ai-wb-split">
        <div class="ai-wb-left">
          <div class="ai-row-between">
            <span class="ai-section-label">Models</span>
            <span class="ai-count">{{ result?.models.length ?? 0 }} available</span>
          </div>
          <ModelPickerList v-model="selectedModels" :models="result?.models ?? []" :provider-type="current.type" :disabled="locked" />
        </div>

        <ModelSelectionQueue
          :selected="selectedModels"
          title="Selected"
          aria-label="Selected models"
          empty-hint="Select models on the left to enable them right away, or connect this provider now and add models later."
          footer-hint="Display names, reasoning effort, and pricing can be edited after connecting."
          :make-default="makeDefault"
          :default-model-id="defaultModelID"
          :disabled="locked"
          @toggle-default="toggleDefaultFor"
          @remove="removeSelected"
        >
          <template #footer>
            <ConnectionNameDetails
              v-model:name="name"
              v-model:open="connAdvancedOpen"
              :summary-name="summaryName"
              :placeholder="suggestedName"
              :disabled="locked"
              :invalid="fieldErrorTarget === 'name'"
              @touched="nameTouched = true"
            />
            <InlineNotification v-if="fieldError" tone="error" :message="fieldError" />
          </template>
        </ModelSelectionQueue>
      </div>

      <!-- Screen 13: Edge CLI login -->
      <template v-else>
        <div class="ai-hrow">
          <div class="ai-hrow__meta">
            <span class="ai-hrow__label">CLI agent</span>
            <p class="ai-hrow__desc">Uses the signed-in session on your edge machine. No API key is stored.</p>
          </div>
          <div class="ai-hrow__control">
            <div class="ai-cli-grid" role="radiogroup" aria-label="CLI agent">
              <div
                v-for="(item, index) in presets"
                :key="item.id"
                class="ai-cli-card"
                :class="{ 'is-selected': preset === item.id }"
              >
                <button
                  type="button"
                  role="radio"
                  class="ai-cli-card__select"
                  :aria-checked="preset === item.id"
                  :tabindex="preset === item.id ? 0 : -1"
                  :disabled="locked"
                  @click="preset = item.id"
                  @keydown="onPresetKeydown($event, index)"
                >
                  <span class="ai-cli-card__identity">
                    <AIProviderBrandIcon v-if="brandForPreset(item.id)" :brand="brandForPreset(item.id)" :size="15" />
                    <Server v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
                    <span>{{ shortPresetLabel(item.id, item.label) }}</span>
                  </span>
                  <span class="ai-radio-circle" aria-hidden="true">
                    <span v-if="preset === item.id" class="ai-radio-dot" />
                  </span>
                </button>
                <div class="ai-cmd-row">
                  <code>{{ harnessNativeLoginCommand(item.type) }}</code>
                  <button
                    type="button"
                    class="ai-cmd-copy"
                    :aria-label="`Copy command ${harnessNativeLoginCommand(item.type)}`"
                    :title="`Copy ${harnessNativeLoginCommand(item.type)}`"
                    :disabled="locked"
                    @click="copyLoginCommand(harnessNativeLoginCommand(item.type))"
                  >
                    <Check v-if="copiedCommand === harnessNativeLoginCommand(item.type)" :size="13" :stroke-width="2.2" aria-hidden="true" />
                    <Copy v-else :size="13" :stroke-width="1.8" aria-hidden="true" />
                  </button>
                </div>
              </div>
            </div>
          </div>
        </div>

        <div class="ai-hrow ai-hrow--compact">
          <div class="ai-hrow__meta">
            <span class="ai-hrow__label">Connected edges</span>
            <p class="ai-hrow__desc">Edges are chosen per agent — no edge is pinned here.</p>
          </div>
          <div class="ai-hrow__control">
            <div class="ai-edge-status">
              <span :class="edgeStatusKind === 'ready' ? 'ai-status-ok' : 'ai-status-muted'">
                <Check v-if="edgeStatusKind === 'ready'" :size="13" :stroke-width="2.4" aria-hidden="true" />
                <span>{{ edgeStatusText }}</span>
              </span>
              <template v-if="edgeStatusKind === 'ready'">
                <span class="ai-sep" aria-hidden="true">·</span>
                <span class="ai-hint">{{ selectedEdgeInfo.readyEdges.join(', ') }}</span>
              </template>
              <template v-else-if="edgeStatusKind === 'none'">
                <span class="ai-sep" aria-hidden="true">·</span>
                <span class="ai-hint">You can still connect this CLI login now and sign in on an edge later.</span>
              </template>
              <template v-else-if="edgeStatusKind === 'login'">
                <span class="ai-sep" aria-hidden="true">·</span>
                <span class="ai-hint">Run <code>{{ selectedLoginCommand }}</code> on {{ selectedEdgeInfo.loginRequiredEdges.join(', ') }}.</span>
              </template>
              <template v-else-if="edgeStatusKind === 'not-ready'">
                <span class="ai-sep" aria-hidden="true">·</span>
                <span class="ai-hint">{{ selectedEdgeInfo.notReadyEdges.join(', ') }} — check that the CLI is installed and signed in (<code>{{ selectedLoginCommand }}</code>).</span>
              </template>
              <template v-else-if="edgeStatusKind === 'missing'">
                <span class="ai-sep" aria-hidden="true">·</span>
                <span class="ai-hint">Run <code>{{ selectedLoginCommand }}</code> on the edge machine where this agent will run.</span>
              </template>
            </div>

            <InlineNotification v-if="fieldError" tone="error" :message="fieldError" />
            <template v-if="result && !result.ok">
              <InlineNotification tone="error" :message="result.error" />
              <TechnicalDetails compact :diagnostic="result.technicalDiagnostic" />
            </template>

            <ConnectionNameDetails
              v-model:name="name"
              v-model:open="connAdvancedOpen"
              :summary-name="summaryName"
              :placeholder="suggestedName"
              :disabled="locked"
              :invalid="fieldErrorTarget === 'name'"
              @touched="nameTouched = true"
            />
          </div>
        </div>
      </template>

      <footer class="ai-surface__footer">
        <div v-if="saveError || (!harness && !verified && result && !result.ok)" class="ai-surface__footer-left">
          <InlineNotification v-if="saveError" tone="error" :message="saveError" />
          <button
            v-if="!harness && !verified && result && !result.ok"
            type="button"
            class="k-btn k-btn--ghost"
            :disabled="locked"
            @click="save({ skipVerification: true, skipModels: true })"
          >Save without verifying</button>
        </div>
        <div class="ai-surface__footer-right">
          <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="cancel">Cancel</button>
          <button
            type="submit"
            class="k-btn k-btn--primary ai-btn-primary"
            :disabled="locked || (!harness && !credential.trim())"
            :aria-busy="locked || undefined"
          >
            <Loader2 v-if="locked" :size="14" class="k-spin" aria-hidden="true" />
            {{ primaryLabel }}
          </button>
        </div>
      </footer>
    </form>
  </div>
</template>
