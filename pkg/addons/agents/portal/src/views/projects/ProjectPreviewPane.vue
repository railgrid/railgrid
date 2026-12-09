<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ExternalLink, Loader2, Monitor, RefreshCw, Smartphone } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import type { ApiClient } from '../../api'
import { authorizeDevelopmentPreview, getProjectView, type ProjectView } from '../../projectsApi'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean; refreshTick?: number }>()
const emit = defineEmits<{ 'open-tab': [tab: string] }>()

const AUTH_RETRY_MS = 2_000
const AUTH_RETRY_MAX_MS = 15_000

const loading = ref(false)
const authorizing = ref(false)
const error = ref('')
const previewURL = ref('')
const readinessMessage = ref('')
const projectView = ref<ProjectView | null>(null)
const viewport = ref<'desktop' | 'mobile'>('desktop')
const frameKey = ref(0)

let authSerial = 0
let authRetryDelay = AUTH_RETRY_MS
let authRetryTimer: ReturnType<typeof setTimeout> | undefined
let unmounted = false

const latestSHA = computed(() => projectView.value?.repository?.commits?.[0]?.commitSHA?.slice(0, 7) || '')
const setupBlocker = computed(() => {
  const line = projectView.value?.setup?.line?.trim() || ''
  if (!line) return ''
  return /(?:without a runtime cluster|\b50[23]\b|failed|forbidden|error|unavailable)/i.test(line) ? line : ''
})

function clearAuthRetry(): void {
  if (authRetryTimer !== undefined) {
    clearTimeout(authRetryTimer)
    authRetryTimer = undefined
  }
}

function scheduleAuthRetry(): void {
  if (unmounted || !props.active) return
  clearAuthRetry()
  authRetryTimer = setTimeout(() => { void refresh() }, authRetryDelay)
  authRetryDelay = Math.min(authRetryDelay * 2, AUTH_RETRY_MAX_MS)
}

async function refresh(options: { resetBackoff?: boolean } = {}): Promise<void> {
  const name = props.projectName
  if (!name) return
  clearAuthRetry()
  if (options.resetBackoff) authRetryDelay = AUTH_RETRY_MS
  const serial = ++authSerial
  loading.value = true
  if (!previewURL.value && !readinessMessage.value && !error.value) {
    authorizing.value = true
  }
  error.value = ''
  try {
    const [viewRes, authRes] = await Promise.allSettled([
      getProjectView(props.api.ctx, name),
      authorizeDevelopmentPreview(props.api.ctx, name),
    ])
    if (serial !== authSerial || unmounted || props.projectName !== name) return
    if (viewRes.status === 'fulfilled') projectView.value = viewRes.value
    if (authRes.status === 'fulfilled') {
      if (authRes.value.ready && authRes.value.previewURL) {
        previewURL.value = authRes.value.previewURL
        readinessMessage.value = ''
        authRetryDelay = AUTH_RETRY_MS
        frameKey.value++
      } else {
        previewURL.value = ''
        readinessMessage.value = authRes.value.message || 'Development preview is starting…'
        scheduleAuthRetry()
      }
    } else {
      error.value = authRes.reason instanceof Error ? authRes.reason.message : 'Preview runtime unavailable.'
      scheduleAuthRetry()
    }
  } finally {
    if (serial === authSerial) {
      loading.value = false
      authorizing.value = false
    }
  }
}

watch(() => props.projectName, () => {
  authSerial += 1
  clearAuthRetry()
  authRetryDelay = AUTH_RETRY_MS
  error.value = ''
  previewURL.value = ''
  readinessMessage.value = ''
  projectView.value = null
})

watch([() => props.projectName, () => props.active, () => props.refreshTick], ([name, active]) => {
  if (name && active) {
    void refresh({ resetBackoff: true })
  } else {
    clearAuthRetry()
  }
}, { immediate: true })

onBeforeUnmount(() => {
  unmounted = true
  clearAuthRetry()
})
</script>

<template>
  <div class="agents-project-pane">
    <div class="agents-project-toolbar">
      <div class="agents-project-toolbar__url">
        <code>{{ previewURL || `https://${projectName}-dev.railgrid.local` }}</code>
        <button
          v-if="latestSHA"
          type="button"
          class="agents-chip agents-chip--link"
          @click="emit('open-tab', 'history')"
        >
          @{{ latestSHA }}
        </button>
      </div>
      <div class="agents-project-toolbar__controls">
        <button
          type="button"
          class="k-icon-action"
          :class="{ 'is-active': viewport === 'desktop' }"
          title="Desktop preview"
          aria-label="Desktop preview"
          @click="viewport = 'desktop'"
        >
          <Monitor :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="k-icon-action"
          :class="{ 'is-active': viewport === 'mobile' }"
          title="Mobile preview"
          aria-label="Mobile preview"
          @click="viewport = 'mobile'"
        >
          <Smartphone :size="14" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="k-icon-action"
          :disabled="loading"
          title="Refresh preview"
          aria-label="Refresh preview"
          @click="refresh({ resetBackoff: true })"
        >
          <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <a
          v-if="previewURL"
          :href="previewURL"
          target="_blank"
          rel="noopener noreferrer"
          class="k-icon-action"
          title="Open preview in new tab"
          aria-label="Open preview in new tab"
        >
          <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
        </a>
      </div>
    </div>

    <div class="agents-project-preview-stage">
      <div v-if="authorizing && !previewURL && !readinessMessage && !error" class="agents-project-state">
        <Loader2 class="k-spin" :size="20" aria-hidden="true" />
        <span>Authorizing development preview…</span>
      </div>
      <InlineNotification
        v-else-if="error"
        tone="warning"
        title="Preview runtime requires Infrastructure"
        :message="error"
        action-label="Retry preview"
        @action="refresh({ resetBackoff: true })"
      />
      <InlineNotification
        v-else-if="setupBlocker && !previewURL"
        tone="warning"
        title="Development sandbox needs attention"
        :message="setupBlocker"
        action-label="Check again"
        @action="refresh({ resetBackoff: true })"
      />
      <InlineNotification
        v-else-if="readinessMessage && !previewURL"
        tone="info"
        title="Preview is getting ready"
        :message="readinessMessage"
        action-label="Check again"
        @action="refresh({ resetBackoff: true })"
      />
      <iframe
        v-else-if="previewURL"
        :key="`${projectName}:${frameKey}`"
        :src="previewURL"
        :title="`Preview for ${projectName}`"
        class="agents-project-iframe"
        :class="{ 'is-mobile': viewport === 'mobile' }"
      />
    </div>
  </div>
</template>
