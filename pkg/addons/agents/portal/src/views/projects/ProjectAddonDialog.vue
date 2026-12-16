<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Blocks, X } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { ApiClient } from '../../api'
import { getDevelopmentProcesses, getProjectView, requestDevelopmentAddon, type DevelopmentProcess, type ProjectDevelopmentAddon } from '../../projectsApi'
import { addonPreviewStatus, pickServerProcess, shouldPollDevelopmentAddon } from './addonPreview'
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

// The dialog keeps checking while it is open and the add-on is on its way:
// a cold sandbox takes minutes, not the minute a capped backoff covered, and
// a dialog that silently stops looks stuck. It gives up only after
// POLL_GIVE_UP_MS, and says so.
const POLL_INITIAL_MS = 2_000
const POLL_MAX_MS = 5_000
const POLL_GIVE_UP_MS = 15 * 60_000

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
let pollStarted = 0
const pollGaveUp = ref(false)
let pollTimer: ReturnType<typeof setTimeout> | undefined
let previouslyFocused: HTMLElement | null = null
let unmounted = false

// server is the sandbox process that serves the add-on, read while the
// add-on waits for it: whether it runs, and its last log lines.
const server = ref<DevelopmentProcess | null>(null)
let serverSerial = 0

const title = computed(() => addon.value?.displayName || props.projectDisplayName || props.projectName)
const status = computed(() => (addon.value ? addonPreviewStatus(addon.value, server.value) : null))

function resetPoll(): void {
  pollDelay = POLL_INITIAL_MS
  pollStarted = 0
  pollGaveUp.value = false
}

// refreshServer reads the sandbox's process. A failed read leaves the last
// answer: it is a hint, and the add-on's own status still drives the dialog.
async function refreshServer(name: string): Promise<void> {
  const seq = ++serverSerial
  const cluster = props.api.cluster
  try {
    const processes = await getDevelopmentProcesses(props.api.ctx, name)
    if (seq !== serverSerial || unmounted || !props.open || props.projectName !== name || props.api.cluster !== cluster) return
    server.value = pickServerProcess(processes)
  } catch {
    // Keep the last answer.
  }
}

function clearPoll(): void {
  if (pollTimer !== undefined) {
    clearTimeout(pollTimer)
    pollTimer = undefined
  }
}

function schedulePoll(): void {
  if (unmounted || !props.open) return
  if (!pollStarted) pollStarted = Date.now()
  if (Date.now() - pollStarted >= POLL_GIVE_UP_MS) {
    pollGaveUp.value = true
    return
  }
  clearPoll()
  pollTimer = setTimeout(() => { void refresh() }, pollDelay)
  pollDelay = Math.min(pollDelay * 2, POLL_MAX_MS)
}

async function refresh(options: { resetBackoff?: boolean } = {}): Promise<void> {
  if (!props.open || !props.projectName) return
  clearPoll()
  if (options.resetBackoff) {
    resetPoll()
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
        void refreshServer(name)
        schedulePoll()
      } else {
        server.value = null
        resetPoll()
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
    resetPoll()
    server.value = null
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
          <InlineNotification
            v-if="pollGaveUp"
            tone="info"
            title="Stopped checking"
            message="This add-on has not been bound after 15 minutes. Check again once its server runs."
          />
          <ProjectAddonCard
            :ctx="api.ctx"
            :addon="addon"
            :server="server"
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
