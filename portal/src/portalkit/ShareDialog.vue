<!--
  Standardized Precision Flat ShareDialog primitive built on ModalDialog.
  Uses relative imports only so vendored add-on copies stay self-contained.
-->
<script setup lang="ts">
import { computed, nextTick, ref, useId, watch } from 'vue'
import { AlertTriangle, Check, Copy, ExternalLink, Globe, Info, Loader2, Lock, RotateCw, Users, X } from 'lucide-vue-next'
import ModalDialog from './ModalDialog.vue'
import { useClipboardFeedback } from './useClipboardFeedback'
import {
  middleTruncateUrl,
  type ShareAccessOption,
  type ShareAccessSummary,
  type ShareDialogLink,
  type ShareFooterStatus,
  type ShareIconName,
  type ShareNotice,
} from './share'

const props = withDefaults(defineProps<{
  open: boolean
  title?: string
  links: ShareDialogLink[]
  accessMode?: 'readonly' | 'selectable'
  accessHeading?: string
  accessSummary?: ShareAccessSummary | null
  accessOptions?: ShareAccessOption[]
  selectedAccess?: string
  loading?: boolean
  accessBusy?: boolean
  accessBusyLabel?: string
  resetBusy?: boolean
  accessError?: string
  retryable?: boolean
  notice?: ShareNotice | null
  footerStatus?: ShareFooterStatus | null
  doneLabel?: string
  maxUrlChars?: number
  teleportTo?: string | false
}>(), {
  title: 'Share',
  accessMode: 'readonly',
  accessHeading: '',
  accessSummary: null,
  accessOptions: () => [],
  selectedAccess: '',
  loading: false,
  accessBusy: false,
  accessBusyLabel: 'Saving…',
  resetBusy: false,
  accessError: '',
  retryable: false,
  notice: null,
  footerStatus: null,
  doneLabel: 'Done',
  maxUrlChars: 38,
  teleportTo: 'body',
})

const emit = defineEmits<{
  close: []
  'select-access': [value: string]
  'reset-link': [link: ShareDialogLink]
  copied: [link: ShareDialogLink]
  retry: []
}>()

const instanceId = useId()
const pendingOptionValue = ref<string | null>(null)
const pendingResetLinkId = ref<string | null>(null)
const focusedLinkId = ref<string | null>(null)
const liveAnnouncement = ref('')
let announceSeq = 0
const radioGroupRef = ref<HTMLElement | null>(null)

const {
  copy,
  copiedField,
  pendingField,
  errors: clipboardErrors,
} = useClipboardFeedback(() => [props.open, props.links.map(l => `${l.id}:${l.url}`).join('|')])

function iconComponent(name?: ShareIconName) {
  if (name === 'globe') return Globe
  if (name === 'users') return Users
  return Lock
}

watch(() => props.open, (isOpen) => {
  if (!isOpen) {
    pendingOptionValue.value = null
    pendingResetLinkId.value = null
    focusedLinkId.value = null
    announceSeq++
    liveAnnouncement.value = ''
  }
})

watch(() => props.selectedAccess, () => {
  pendingOptionValue.value = null
  pendingResetLinkId.value = null
})

watch(() => props.links.map(l => `${l.id}:${l.url}`).join('|'), () => {
  pendingResetLinkId.value = null
})

function inputIdFor(linkId: string): string {
  return `k-share-url-${instanceId}-${linkId}`
}

function displayUrlFor(link: ShareDialogLink): string {
  if (link.copyDisabled || clipboardErrors.value[link.id] || focusedLinkId.value === link.id) {
    return link.url
  }
  return middleTruncateUrl(link.url, props.maxUrlChars)
}

function onInputFocus(linkId: string, event: Event): void {
  focusedLinkId.value = linkId
  const target = event.target
  if (typeof HTMLInputElement !== 'undefined' && target instanceof HTMLInputElement) {
    void nextTick(() => target.select())
  }
}

function onInputBlur(linkId: string): void {
  if (focusedLinkId.value === linkId) focusedLinkId.value = null
}

function announce(message: string): void {
  const seq = ++announceSeq
  liveAnnouncement.value = ''
  void nextTick(() => {
    if (seq === announceSeq && props.open) {
      liveAnnouncement.value = message
    }
  })
}

async function copyLink(link: ShareDialogLink): Promise<void> {
  if (link.copyDisabled || pendingField.value !== null || (Boolean(link.resettable) && isBusy.value)) return
  const ok = await copy(
    link.url,
    link.id,
    'Automatic copy is unavailable. Select the link above and copy manually.',
  )
  if (ok) {
    announce(`${link.label} copied to clipboard.`)
    emit('copied', link)
  } else {
    const errMsg = clipboardErrors.value[link.id]
    if (errMsg) announce(errMsg)
  }
}

function pendingOption(): ShareAccessOption | undefined {
  if (!pendingOptionValue.value) return undefined
  return props.accessOptions.find(opt => opt.value === pendingOptionValue.value)
}

const isBusy = computed(() => props.accessBusy || props.resetBusy)
const controlsLocked = computed(() => isBusy.value || props.loading)

function onSelectOption(option: ShareAccessOption): void {
  if (controlsLocked.value) return
  pendingResetLinkId.value = null
  if (option.value === props.selectedAccess) {
    pendingOptionValue.value = null
    return
  }
  if (option.confirm) {
    pendingOptionValue.value = option.value
    announce(`${option.confirm.message} Confirmation required.`)
    return
  }
  pendingOptionValue.value = null
  emit('select-access', option.value)
}

function cancelPending(): void {
  pendingOptionValue.value = null
}

function confirmPending(): void {
  if (controlsLocked.value || !pendingOptionValue.value) return
  emit('select-access', pendingOptionValue.value)
}

function requestResetLink(link: ShareDialogLink): void {
  if (controlsLocked.value || !link.resettable) return
  const next = pendingResetLinkId.value === link.id ? null : link.id
  pendingResetLinkId.value = next
  if (next) {
    pendingOptionValue.value = null
    announce(`${link.resetConfirmMessage || 'Reset this link?'} Confirmation required.`)
  }
}

function cancelResetLink(): void {
  pendingResetLinkId.value = null
}

function confirmResetLink(link: ShareDialogLink): void {
  if (controlsLocked.value) return
  emit('reset-link', link)
}

// Arrow keys move focus between radios WITHOUT auto-mutating access/security scope.
function onRadioKeydown(event: KeyboardEvent, index: number): void {
  const len = props.accessOptions.length
  if (len <= 1) return
  let nextIndex = -1
  if (event.key === 'ArrowDown' || event.key === 'ArrowRight') nextIndex = (index + 1) % len
  else if (event.key === 'ArrowUp' || event.key === 'ArrowLeft') nextIndex = (index - 1 + len) % len
  if (nextIndex < 0) return
  event.preventDefault()
  const buttons = radioGroupRef.value?.querySelectorAll<HTMLButtonElement>('[role="radio"]')
  buttons?.[nextIndex]?.focus()
}
</script>

<template>
  <ModalDialog
    :open="open"
    :teleport-to="teleportTo"
    size="md"
    panel-class="k-modal--share"
    :title="title"
    :busy="isBusy"
    @close="emit('close')"
  >
    <template #header-extra>
      <button
        type="button"
        class="k-icon-action k-icon-action--quiet"
        aria-label="Close share dialog"
        :disabled="isBusy"
        @click="emit('close')"
      >
        <X :size="16" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </template>

    <div class="k-share-body">
      <!-- Read-only access summary above links (matches Worksuite pure-share flow) -->
      <div v-if="accessMode === 'readonly' && accessSummary" class="k-share-access-plain">
        <span class="k-share-row-icon" aria-hidden="true">
          <component :is="iconComponent(accessSummary.icon || 'users')" :size="16" :stroke-width="1.75" />
        </span>
        <div class="k-share-radio__text">
          <span class="k-share-radio__title">{{ accessSummary.title }}</span>
          <span class="k-share-radio__desc">{{ accessSummary.description }}</span>
        </div>
      </div>

      <!-- Links section -->
      <div
        v-if="links.length"
        class="k-share-section"
        :class="{ 'k-share-section--divided': accessMode === 'readonly' && accessSummary }"
      >
        <div class="k-share-links">
          <div v-for="link in links" :key="link.id" class="k-share-link">
            <div class="k-share-link__meta">
              <label :for="inputIdFor(link.id)" class="k-share-link__name">
                <span>{{ link.label }}</span>
                <span v-if="link.tag" class="k-share-tag" :class="`k-share-tag--${link.tagTone || 'accent'}`">{{ link.tag }}</span>
              </label>
              <div v-if="link.resettable" class="k-share-link__meta-right">
                <button
                  type="button"
                  class="k-share-link__action"
                  :disabled="controlsLocked"
                  :aria-expanded="pendingResetLinkId === link.id"
                  @click="requestResetLink(link)"
                >
                  <RotateCw :size="12" :stroke-width="1.85" aria-hidden="true" />
                  <span>{{ link.resetLabel || 'Reset link' }}</span>
                </button>
              </div>
            </div>

            <div class="k-share-well">
              <input
                :id="inputIdFor(link.id)"
                :name="inputIdFor(link.id)"
                type="text"
                readonly
                class="k-share-well__input"
                :value="displayUrlFor(link)"
                :title="link.url"
                :aria-label="`${link.label}: ${link.url}`"
                @focus="onInputFocus(link.id, $event)"
                @blur="onInputBlur(link.id)"
              />
              <a
                v-if="link.openable !== false && !(Boolean(link.resettable) && isBusy)"
                class="k-share-well__open"
                :href="link.url"
                target="_blank"
                rel="noopener noreferrer"
                title="Open link in new tab"
                :aria-label="`Open ${link.label} in new tab`"
              >
                <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
              </a>
              <button
                type="button"
                class="k-share-well__copy"
                :class="{ 'is-copied': copiedField === link.id }"
                :disabled="link.copyDisabled || pendingField !== null || (Boolean(link.resettable) && isBusy)"
                :aria-busy="pendingField === link.id || undefined"
                :title="link.copyDisabled ? 'Copy unavailable' : undefined"
                @click="copyLink(link)"
              >
                <Check v-if="copiedField === link.id" :size="14" :stroke-width="2" aria-hidden="true" />
                <Copy v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ copiedField === link.id ? 'Copied' : 'Copy' }}</span>
              </button>
            </div>

            <p v-if="link.subtext" class="k-share-link__subtext">{{ link.subtext }}</p>

            <p v-if="clipboardErrors[link.id]" class="k-share-link__error" role="alert">
              <AlertTriangle :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ clipboardErrors[link.id] }}</span>
            </p>

            <div
              v-if="link.resettable && pendingResetLinkId === link.id"
              class="k-share-confirm"
              role="region"
              :aria-label="link.resetConfirmLabel || 'Reset link'"
            >
              <div class="k-share-confirm__text">
                <AlertTriangle :size="15" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ link.resetConfirmMessage || 'Generate a new public link? The current link will stop working immediately.' }}</span>
              </div>
              <div class="k-share-confirm__actions">
                <button type="button" class="k-btn k-btn--ghost" :disabled="isBusy" @click="cancelResetLink">
                  Cancel
                </button>
                <button type="button" class="k-btn k-btn--warning k-share-confirm__btn" :disabled="isBusy" @click="confirmResetLink(link)">
                  <Loader2 v-if="resetBusy" class="k-spin" :size="14" :stroke-width="2" aria-hidden="true" />
                  <span>{{ resetBusy ? 'Resetting…' : (link.resetConfirmLabel || 'Reset link') }}</span>
                </button>
              </div>
            </div>
          </div>
        </div>

        <div v-if="notice" class="k-share-notice" :class="`k-share-notice--${notice.tone}`" :role="notice.tone === 'danger' ? 'alert' : 'status'">
          <AlertTriangle v-if="notice.tone === 'warning' || notice.tone === 'danger'" :size="15" :stroke-width="1.75" aria-hidden="true" />
          <Info v-else :size="15" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ notice.message }}</span>
        </div>
      </div>

      <!-- Selectable access switcher (below links, explicitly scoped e.g. "Preview access") -->
      <div v-if="accessMode === 'selectable' && accessOptions.length" class="k-share-section k-share-section--divided">
        <div v-if="accessHeading || accessBusy" class="k-share-section__label">
          <span>{{ accessHeading }}</span>
          <span v-if="accessBusy" class="k-share-section__meta">
            <Loader2 class="k-spin" :size="14" :stroke-width="2" aria-hidden="true" />
            {{ accessBusyLabel }}
          </span>
        </div>

        <div ref="radioGroupRef" class="k-share-radio-group" role="radiogroup" :aria-label="accessHeading || 'Access visibility'">
          <button
            v-for="(option, index) in accessOptions"
            :key="option.value"
            type="button"
            role="radio"
            class="k-share-radio"
            :class="{
              'is-selected': option.value === selectedAccess,
              'is-pending': pendingOptionValue === option.value && option.value !== selectedAccess,
            }"
            :aria-checked="option.value === selectedAccess ? 'true' : 'false'"
            :disabled="controlsLocked"
            @click="onSelectOption(option)"
            @keydown="onRadioKeydown($event, index)"
          >
            <span class="k-share-row-icon" aria-hidden="true">
              <component :is="iconComponent(option.icon)" :size="16" :stroke-width="1.75" />
            </span>
            <span class="k-share-radio__text">
              <span class="k-share-radio__title">{{ option.title }}</span>
              <span class="k-share-radio__desc">{{ option.description }}</span>
            </span>
            <span class="k-share-radio__dot" aria-hidden="true" />
          </button>
        </div>

        <div v-if="pendingOption()?.confirm" class="k-share-confirm" role="region" :aria-label="pendingOption()?.confirm?.confirmLabel">
          <div class="k-share-confirm__text">
            <AlertTriangle :size="15" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ pendingOption()?.confirm?.message }}</span>
          </div>
          <p v-if="pendingOption()?.confirm?.extra" class="k-share-confirm__extra">{{ pendingOption()?.confirm?.extra }}</p>
          <div class="k-share-confirm__actions">
            <button type="button" class="k-btn k-btn--ghost" :disabled="isBusy" @click="cancelPending">
              {{ pendingOption()?.confirm?.cancelLabel || 'Cancel' }}
            </button>
            <button type="button" class="k-btn k-btn--warning k-share-confirm__btn" :disabled="isBusy" @click="confirmPending">
              <Loader2 v-if="accessBusy" class="k-spin" :size="14" :stroke-width="2" aria-hidden="true" />
              <span>{{ accessBusy ? 'Updating…' : pendingOption()?.confirm?.confirmLabel }}</span>
            </button>
          </div>
        </div>
      </div>

      <div v-if="accessError" class="k-share-notice k-share-notice--danger" role="alert">
        <AlertTriangle :size="15" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ accessError }}</span>
        <button
          v-if="retryable"
          type="button"
          class="k-btn k-btn--sm k-btn--ghost k-share-notice__action"
          :disabled="controlsLocked"
          @click="emit('retry')"
        >
          Retry
        </button>
      </div>

      <span class="k-share-sr-only" role="status" aria-live="polite">{{ liveAnnouncement }}</span>
    </div>

    <template #footer>
      <div v-if="footerStatus" class="k-share-foot-status" :class="{ 'is-warning': footerStatus.tone === 'warning' }">
        <Loader2 v-if="loading" class="k-spin" :size="15" :stroke-width="2" aria-hidden="true" />
        <component v-else :is="iconComponent(footerStatus.icon)" :size="15" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ footerStatus.text }}</span>
        <span v-if="footerStatus.tag" class="k-share-tag" :class="`k-share-tag--${footerStatus.tagTone || 'warning'}`">{{ footerStatus.tag }}</span>
      </div>
      <span v-else />
      <button type="button" class="k-btn k-btn--ghost" :disabled="isBusy" @click="emit('close')">
        {{ doneLabel }}
      </button>
    </template>
  </ModalDialog>
</template>
