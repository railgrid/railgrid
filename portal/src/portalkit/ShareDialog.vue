<!--
  Standardized Precision Flat ShareDialog primitive built on ModalDialog.
  Uses relative imports only so vendored add-on copies stay self-contained.
-->
<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { AlertTriangle, Check, Copy, ExternalLink, Globe, Info, Loader2, Lock, Users, X } from 'lucide-vue-next'
import ModalDialog from './ModalDialog.vue'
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
  accessBusy?: boolean
  accessError?: string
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
  accessBusy: false,
  accessError: '',
  notice: null,
  footerStatus: null,
  doneLabel: 'Done',
  maxUrlChars: 34,
  teleportTo: 'body',
})

const emit = defineEmits<{
  close: []
  'select-access': [value: string]
  copied: [link: ShareDialogLink]
}>()

const instanceId = useId()
const pendingOptionValue = ref<string | null>(null)
const copiedById = ref<Record<string, boolean>>({})
const copyErrorsById = ref<Record<string, string>>({})
const liveAnnouncement = ref('')
const radioGroupRef = ref<HTMLElement | null>(null)
const timers = new Map<string, ReturnType<typeof setTimeout>>()

function iconComponent(name?: ShareIconName) {
  if (name === 'globe') return Globe
  if (name === 'users') return Users
  return Lock
}

function clearTimers(): void {
  for (const t of timers.values()) clearTimeout(t)
  timers.clear()
}

function resetTransient(): void {
  pendingOptionValue.value = null
  copiedById.value = {}
  copyErrorsById.value = {}
  liveAnnouncement.value = ''
  clearTimers()
}

watch(() => props.open, (isOpen) => {
  if (!isOpen) resetTransient()
})

watch(() => props.selectedAccess, () => {
  pendingOptionValue.value = null
})

onBeforeUnmount(clearTimers)

function inputIdFor(linkId: string): string {
  return `k-share-url-${instanceId}-${linkId}`
}

function displayUrlFor(url: string): string {
  return middleTruncateUrl(url, props.maxUrlChars)
}

function selectInputAll(event: Event): void {
  const target = event.target
  if (target instanceof HTMLInputElement) target.select()
}

function announce(message: string): void {
  liveAnnouncement.value = ''
  void nextTick(() => {
    liveAnnouncement.value = message
  })
}

async function copyLink(link: ShareDialogLink): Promise<void> {
  if (link.copyDisabled) return
  delete copyErrorsById.value[link.id]
  let ok = false
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(link.url)
      ok = true
    }
  } catch {
    ok = false
  }

  if (!ok) {
    const errMsg = 'Automatic copy is unavailable. Select the link above and copy manually.'
    copyErrorsById.value = { ...copyErrorsById.value, [link.id]: errMsg }
    announce(errMsg)
    return
  }

  const prev = timers.get(link.id)
  if (prev) clearTimeout(prev)
  copiedById.value = { ...copiedById.value, [link.id]: true }
  announce(`${link.label} copied to clipboard.`)
  emit('copied', link)
  const timer = setTimeout(() => {
    const next = { ...copiedById.value }
    delete next[link.id]
    copiedById.value = next
    timers.delete(link.id)
  }, 2000)
  timers.set(link.id, timer)
}

function pendingOption(): ShareAccessOption | undefined {
  if (!pendingOptionValue.value) return undefined
  return props.accessOptions.find(opt => opt.value === pendingOptionValue.value)
}

function onSelectOption(option: ShareAccessOption): void {
  if (props.accessBusy) return
  if (option.value === props.selectedAccess) {
    pendingOptionValue.value = null
    return
  }
  if (option.confirm) {
    pendingOptionValue.value = option.value
    return
  }
  pendingOptionValue.value = null
  emit('select-access', option.value)
}

function cancelPending(): void {
  pendingOptionValue.value = null
}

function confirmPending(): void {
  if (props.accessBusy || !pendingOptionValue.value) return
  emit('select-access', pendingOptionValue.value)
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
    :busy="accessBusy"
    @close="emit('close')"
  >
    <template #header-extra>
      <button
        type="button"
        class="k-icon-action k-icon-action--quiet"
        aria-label="Close share dialog"
        :disabled="accessBusy"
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
              <span v-if="link.subtext">{{ link.subtext }}</span>
            </div>

            <div class="k-share-well">
              <input
                :id="inputIdFor(link.id)"
                :name="inputIdFor(link.id)"
                type="text"
                readonly
                class="k-share-well__input"
                :value="displayUrlFor(link.url)"
                :title="link.url"
                :aria-label="`${link.label}: ${link.url}`"
                @click="selectInputAll"
              />
              <a
                v-if="link.openable !== false"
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
                :class="{ 'is-copied': copiedById[link.id] }"
                :disabled="link.copyDisabled"
                :title="link.copyDisabled ? 'Automatic copy unavailable' : undefined"
                @click="copyLink(link)"
              >
                <Check v-if="copiedById[link.id]" :size="14" :stroke-width="2" aria-hidden="true" />
                <Copy v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ copiedById[link.id] ? 'Copied' : 'Copy' }}</span>
              </button>
            </div>

            <p v-if="copyErrorsById[link.id]" class="k-share-link__error" role="alert">
              <AlertTriangle :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ copyErrorsById[link.id] }}</span>
            </p>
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
            Saving…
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
            :disabled="accessBusy"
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
            <button type="button" class="k-btn k-btn--ghost" :disabled="accessBusy" @click="cancelPending">
              {{ pendingOption()?.confirm?.cancelLabel || 'Cancel' }}
            </button>
            <button type="button" class="k-btn k-share-confirm__btn" :disabled="accessBusy" @click="confirmPending">
              <Loader2 v-if="accessBusy" class="k-spin" :size="14" :stroke-width="2" aria-hidden="true" />
              <span>{{ accessBusy ? 'Updating…' : pendingOption()?.confirm?.confirmLabel }}</span>
            </button>
          </div>
        </div>

        <div v-if="accessError" class="k-share-notice k-share-notice--danger" role="alert">
          <AlertTriangle :size="15" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ accessError }}</span>
        </div>
      </div>

      <span class="k-share-sr-only" role="status" aria-live="polite">{{ liveAnnouncement }}</span>
    </div>

    <template #footer>
      <div v-if="footerStatus" class="k-share-foot-status" :class="{ 'is-warning': footerStatus.tone === 'warning' }">
        <component :is="iconComponent(footerStatus.icon)" :size="15" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ footerStatus.text }}</span>
        <span v-if="footerStatus.tag" class="k-share-tag" :class="`k-share-tag--${footerStatus.tagTone || 'warning'}`">{{ footerStatus.tag }}</span>
      </div>
      <span v-else />
      <button type="button" class="k-btn k-btn--ghost" :disabled="accessBusy" @click="emit('close')">
        {{ doneLabel }}
      </button>
    </template>
  </ModalDialog>
</template>
