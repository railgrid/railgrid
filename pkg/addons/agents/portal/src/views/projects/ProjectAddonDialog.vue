<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Blocks, X } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { ApiClient } from '../../api'
import { getProjectView, requestDevelopmentAddon, type ProjectDevelopmentAddon } from '../../projectsApi'
import { addonPreviewStatus, shouldPollDevelopmentAddon } from './addonPreview'
import ProjectAddonCard from './ProjectAddonCard.vue'

const props = defineProps<{
  open: boolean
  api: ApiClient
  projectName: string
  projectDisplayName?: string
  templateName?: string
  initialAddon?: ProjectDevelopmentAddon | null
}>()

const emit = defineEmits<{
  close: []
  'open-thread': [projectName: string]
  updated: [addon: ProjectDevelopmentAddon]
}>()

const POLL_INITIAL_MS = 2_000
const POLL_MAX_MS = 15_000
const MAX_POLL_ATTEMPTS = 6

const loading = ref(false)
const requesting = ref(false)
const error = ref('')
const requestError = ref('')
const addon = ref<ProjectDevelopmentAddon | null>(props.initialAddon ?? null)
const resolvedTemplate = ref(props.templateName || '')
const closeButtonRef = ref<HTMLButtonElement | null>(null)

let serial = 0
let requestSeq = 0
let pollDelay = POLL_INITIAL_MS
let pollAttempts = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined
let previouslyFocused: HTMLElement | null = null
let unmounted = false

const title = computed(() => addon.value?.displayName || props.projectDisplayName || props.projectName)
const status = computed(() => (addon.value ? addonPreviewStatus(addon.value) : null))

function clearPoll(): void {
  if (pollTimer !== undefined) {
    clearTimeout(pollTimer)
    pollTimer = undefined
  }
}

function schedulePoll(): void {
  if (unmounted || !props.open) return
  if (pollAttempts >= MAX_POLL_ATTEMPTS) return
  pollAttempts += 1
  clearPoll()
  pollTimer = setTimeout(() => { void refresh() }, pollDelay)
  pollDelay = Math.min(pollDelay * 2, POLL_MAX_MS)
}

async function refresh(options: { resetBackoff?: boolean } = {}): Promise<void> {
  if (!props.open || !props.projectName) return
  clearPoll()
  if (options.resetBackoff) {
    pollDelay = POLL_INITIAL_MS
    pollAttempts = 0
    error.value = ''
  }
  const currentSerial = ++serial
  const name = props.projectName
  const cluster = props.api.cluster
  loading.value = true
  try {
    const view = await getProjectView(props.api.ctx, name)
    if (currentSerial !== serial || unmounted || !props.open || props.projectName !== name || props.api.cluster !== cluster) return
    error.value = ''
    if (view.template) resolvedTemplate.value = view.template
    if (view.developmentAddon) {
      addon.value = view.developmentAddon
      emit('updated', view.developmentAddon)
      if (shouldPollDevelopmentAddon(view.developmentAddon)) {
        schedulePoll()
      } else {
        pollDelay = POLL_INITIAL_MS
        pollAttempts = 0
      }
    } else if (!addon.value) {
      error.value = 'This project does not have a development add-on configured.'
    }
  } catch (err) {
    if (currentSerial !== serial || unmounted || !props.open || props.projectName !== name || props.api.cluster !== cluster) return
    error.value = err instanceof Error ? err.message : 'Could not load add-on status.'
  } finally {
    if (currentSerial === serial) loading.value = false
  }
}

async function handleRequestAddon(): Promise<void> {
  if (!props.open || !props.projectName || requesting.value) return
  const name = props.projectName
  const cluster = props.api.cluster
  const seq = ++requestSeq
  clearPoll()
  requesting.value = true
  requestError.value = ''
  try {
    const next = await requestDevelopmentAddon(props.api.ctx, name)
    if (seq !== requestSeq || unmounted || !props.open || props.projectName !== name || props.api.cluster !== cluster) return
    addon.value = next
    emit('updated', next)
    await refresh({ resetBackoff: true })
  } catch (err) {
    if (seq !== requestSeq || unmounted || !props.open || props.projectName !== name || props.api.cluster !== cluster) return
    requestError.value = err instanceof Error ? err.message : 'Could not request the development add-on.'
  } finally {
    if (seq === requestSeq) requesting.value = false
  }
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && props.open) {
    emit('close')
  }
}

watch(
  [() => props.open, () => props.projectName, () => props.api.cluster],
  ([open], prev) => {
    serial += 1
    requestSeq += 1
    clearPoll()
    pollDelay = POLL_INITIAL_MS
    pollAttempts = 0
    loading.value = false
    error.value = ''
    requestError.value = ''
    requesting.value = false
    addon.value = props.initialAddon ?? null
    resolvedTemplate.value = props.templateName || ''
    if (typeof window !== 'undefined') {
      window.removeEventListener('keydown', onKeydown)
      if (open) window.addEventListener('keydown', onKeydown)
    }
    if (open && !prev?.[0] && typeof document !== 'undefined') {
      previouslyFocused = document.activeElement instanceof HTMLElement ? document.activeElement : null
      void nextTick(() => {
        closeButtonRef.value?.focus()
      })
    } else if (!open && prev?.[0]) {
      if (previouslyFocused?.isConnected) previouslyFocused.focus()
      previouslyFocused = null
    }
    if (open && props.projectName) {
      void refresh({ resetBackoff: true })
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  unmounted = true
  requestSeq += 1
  clearPoll()
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', onKeydown)
  }
  if (previouslyFocused?.isConnected) previouslyFocused.focus()
  previouslyFocused = null
})
</script>

<template>
  <div
    v-if="open"
    class="agents-modal-backdrop"
    role="dialog"
    aria-modal="true"
    :aria-label="title"
    @click.self="emit('close')"
  >
    <div class="k-card agents-modal-card agents-addon-dialog-card">
      <header class="agents-modal-card__head">
        <div class="agents-addon-dialog__head-title">
          <Blocks :size="18" :stroke-width="1.75" aria-hidden="true" />
          <h3>{{ title }}</h3>
          <StatusBadge v-if="status" :status="status.label" :tone="status.tone" />
        </div>
        <button ref="closeButtonRef" type="button" class="k-icon-action" aria-label="Close add-on dialog" @click="emit('close')">
          <X :size="15" :stroke-width="2" aria-hidden="true" />
        </button>
      </header>

      <div class="agents-modal-card__body">
        <LoadingSkeleton v-if="!addon && loading" label="Checking development add-on…" compact />
        <InlineNotification
          v-else-if="error && !addon"
          tone="warning"
          title="Could not load add-on status"
          :message="error"
          action-label="Retry"
          @action="refresh({ resetBackoff: true })"
        />
        <template v-else-if="addon">
          <InlineNotification
            v-if="error"
            tone="warning"
            title="Could not refresh add-on status"
            :message="error"
            action-label="Retry"
            @action="refresh({ resetBackoff: true })"
          />
          <ProjectAddonCard
            :ctx="api.ctx"
            :addon="addon"
            :template-name="resolvedTemplate"
            :loading="loading"
            :requesting="requesting"
            :request-error="requestError"
            modal
            show-thread-action
            @refresh="refresh({ resetBackoff: true })"
            @request-addon="handleRequestAddon"
            @open-thread="emit('open-thread', projectName)"
            @opened-addon="emit('close')"
          />
        </template>
      </div>
    </div>
  </div>
</template>
