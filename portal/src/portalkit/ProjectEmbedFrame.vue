<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ExternalLink, Lock, RefreshCw, SlidersHorizontal, ArrowUpRight } from 'lucide-vue-next'
import InlineNotification from './InlineNotification.vue'
import LoadingSkeleton from './LoadingSkeleton.vue'
import {
  buildHostEmbedMessage,
  clampEmbedHeight,
  DEFAULT_EMBED_HEIGHT,
  fetchProjectEmbed,
  parseIncomingEmbedMessage,
  ProjectEmbedRequestError,
  resolveEmbedIframeURL,
  type ProjectEmbedContext,
  type ProjectEmbedInfo,
  type ProjectEmbedMode,
  type ProjectEmbedProposal,
  type ProjectEmbedSurface,
  type ProjectEmbedWidget,
} from './projectEmbed'

const props = withDefaults(defineProps<{
  ctx: ProjectEmbedContext
  blockId: string
  projectName: string
  projectUid: string
  widgetId?: string
  route?: string
  height?: 'auto' | number
  widgetProps?: Record<string, unknown>
  surface?: ProjectEmbedSurface
  mode?: ProjectEmbedMode
}>(), {
  widgetId: undefined,
  route: undefined,
  height: 'auto',
  widgetProps: () => ({}),
  surface: 'document',
  mode: 'view',
})

const emit = defineEmits<{
  'propose-summary': [proposal: ProjectEmbedProposal]
  'props-update': [nextProps: Record<string, unknown>]
  configure: [widget: ProjectEmbedWidget | undefined]
  resolved: [info: ProjectEmbedInfo]
}>()

const loading = ref(true)
const errorState = ref<{ code: string; message: string } | null>(null)
const embedInfo = ref<ProjectEmbedInfo | null>(null)
const iframeRef = ref<HTMLIFrameElement | null>(null)
const frameKey = ref(0)
const autoHeightPx = ref(DEFAULT_EMBED_HEIGHT)
const hasAutoHeight = ref(false)
const embedReady = ref(false)
let lastIncomingPropsJson: string | null = null

const resolved = computed(() => {
  if (!embedInfo.value) return null
  return resolveEmbedIframeURL(embedInfo.value, {
    widgetId: props.widgetId,
    route: props.route,
  })
})

const effectiveHeight = computed(() => {
  if (typeof props.height === 'number') {
    return clampEmbedHeight(props.height)
  }
  const widgetDefault = resolved.value?.widget?.defaultHeight
  if (typeof widgetDefault === 'number' && !hasAutoHeight.value) {
    return clampEmbedHeight(widgetDefault)
  }
  return autoHeightPx.value
})

const studioHref = computed(() => {
  return props.ctx.hrefFor?.({ addon: 'agents', path: `projects/${props.projectName}` }) ?? null
})

const targetLabel = computed(() => {
  if (resolved.value?.widget) return resolved.value.widget.title
  if (props.widgetId) return props.widgetId
  if (props.route) return props.route
  return '/'
})

function postToFrame(type: 'embed:init' | 'embed:theme' | 'embed:mode' | 'embed:props', payload: Record<string, unknown>) {
  const win = iframeRef.value?.contentWindow
  const targetOrigin = resolved.value?.origin
  if (!win || !targetOrigin) return
  win.postMessage(buildHostEmbedMessage(type, payload), targetOrigin)
}

function sendInit() {
  postToFrame('embed:init', {
    surface: props.surface,
    mode: props.mode,
    theme: props.ctx.theme,
    blockId: props.blockId,
    ...(props.widgetId ? { widgetId: props.widgetId } : {}),
    props: props.widgetProps ?? {},
  })
}

let loadSeq = 0
let unmounted = false

async function loadEmbed() {
  const seq = ++loadSeq
  loading.value = true
  errorState.value = null
  embedReady.value = false
  hasAutoHeight.value = false
  try {
    const info = await fetchProjectEmbed(props.ctx, props.projectName, props.projectUid)
    if (unmounted || seq !== loadSeq) return
    embedInfo.value = info
    emit('resolved', info)
  } catch (err) {
    if (unmounted || seq !== loadSeq) return
    embedInfo.value = null
    if (err instanceof ProjectEmbedRequestError) {
      errorState.value = { code: err.code, message: err.message }
    } else {
      errorState.value = { code: 'RequestError', message: err instanceof Error ? err.message : 'Failed to load project embed.' }
    }
  } finally {
    if (!unmounted && seq === loadSeq) {
      loading.value = false
    }
  }
}

function reloadFrame() {
  embedReady.value = false
  hasAutoHeight.value = false
  frameKey.value += 1
  void loadEmbed()
}

function openStudio(event?: Event) {
  if (props.ctx.navigateTo) {
    event?.preventDefault()
    props.ctx.navigateTo({ addon: 'agents', path: `projects/${props.projectName}` })
  }
}

function handleMessage(event: MessageEvent) {
  const expectedOrigin = resolved.value?.origin
  const expectedSource = iframeRef.value?.contentWindow
  if (!expectedOrigin || !expectedSource) return

  const msg = parseIncomingEmbedMessage(event, expectedOrigin, expectedSource)
  if (!msg) return

  switch (msg.type) {
    case 'embed:ready':
      embedReady.value = true
      sendInit()
      break
    case 'embed:resize':
      if (props.height === 'auto') {
        hasAutoHeight.value = true
        autoHeightPx.value = msg.height
      }
      break
    case 'embed:props-update':
      if (props.mode === 'edit') {
        try {
          lastIncomingPropsJson = JSON.stringify(msg.props ?? {})
        } catch {
          lastIncomingPropsJson = null
        }
        emit('props-update', msg.props)
      }
      break
    case 'embed:propose-summary':
      if (props.mode === 'edit') {
        emit('propose-summary', msg.proposal)
      }
      break
  }
}

watch(() => [props.projectName, props.projectUid], () => {
  void loadEmbed()
})

watch(() => resolved.value?.url, (nextUrl, prevUrl) => {
  if (nextUrl !== prevUrl) {
    embedReady.value = false
    hasAutoHeight.value = false
    lastIncomingPropsJson = null
  }
})

watch(() => props.ctx.theme, (theme) => {
  if (embedReady.value) postToFrame('embed:theme', { theme })
})

watch(() => props.mode, (mode) => {
  if (embedReady.value) postToFrame('embed:mode', { mode })
})

watch(() => props.widgetProps, (nextProps) => {
  if (!embedReady.value) return
  if (lastIncomingPropsJson !== null) {
    try {
      const nextSerialized = JSON.stringify(nextProps ?? {})
      if (nextSerialized === lastIncomingPropsJson) {
        lastIncomingPropsJson = null
        return
      }
    } catch {
      // Fall through to post props
    }
    lastIncomingPropsJson = null
  }
  postToFrame('embed:props', { props: nextProps ?? {} })
}, { deep: true })

onMounted(() => {
  window.addEventListener('message', handleMessage)
  void loadEmbed()
})

onBeforeUnmount(() => {
  unmounted = true
  window.removeEventListener('message', handleMessage)
})
</script>

<template>
  <div class="k-card k-project-embed" :data-block-id="blockId">
    <div class="k-project-embed__bar">
      <div class="k-project-embed__meta">
        <span class="k-badge k-badge--muted">Project</span>
        <span class="k-project-embed__title">{{ embedInfo?.accessAllowed ? (embedInfo.displayName || projectName) : 'Embedded Railgrid Project' }}</span>
        <span v-if="embedInfo?.accessAllowed" class="k-badge k-badge--muted">{{ targetLabel }}</span>
        <span v-if="embedInfo?.publishingMode" class="k-badge k-badge--muted">{{ embedInfo.publishingMode }}</span>
      </div>

      <div class="k-project-embed__actions">
        <button
          v-if="mode === 'edit' && embedInfo?.accessAllowed"
          type="button"
          class="k-btn k-btn--ghost"
          @click="emit('configure', resolved?.widget)"
        >
          <SlidersHorizontal :size="13" :stroke-width="1.75" aria-hidden="true" />
          Configure
        </button>
        <button
          type="button"
          class="k-icon-action"
          title="Reload project embed"
          aria-label="Reload project embed"
          @click="reloadFrame"
        >
          <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <a
          v-if="resolved?.url"
          :href="resolved.url"
          target="_blank"
          rel="noopener noreferrer"
          class="k-icon-action"
          title="Open route in new tab"
          aria-label="Open route in new tab"
        >
          <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
        </a>
        <a
          v-if="embedInfo?.accessAllowed && (studioHref || ctx.navigateTo)"
          :href="studioHref || '#'"
          class="k-btn k-btn--ghost"
          @click="openStudio"
        >
          Edit in Studio
          <ArrowUpRight :size="13" :stroke-width="1.75" aria-hidden="true" />
        </a>
      </div>
    </div>

    <div v-if="loading" class="k-project-embed__state">
      <LoadingSkeleton label="Loading embedded project" compact />
    </div>

    <div v-else-if="errorState" class="k-project-embed__state">
      <InlineNotification
        :tone="errorState.code === 'uid_mismatch' ? 'warning' : 'error'"
        :title="errorState.code === 'uid_mismatch' ? 'Embedded project changed identity' : 'Unable to load embedded project'"
        :message="errorState.message"
        action-label="Retry"
        @action="reloadFrame"
      />
    </div>

    <div v-else-if="embedInfo && !embedInfo.promoted" class="k-project-embed__state">
      <InlineNotification
        tone="info"
        title="Not yet promoted to production"
        message="Promote this project in Studio before its live widgets or routes can appear here."
        :action-label="ctx.navigateTo ? 'Open in Studio' : undefined"
        @action="openStudio()"
      />
    </div>

    <div v-else-if="embedInfo && !embedInfo.accessAllowed" class="k-project-embed__denied">
      <div class="k-project-embed__denied-head">
        <Lock :size="15" :stroke-width="1.75" aria-hidden="true" />
        <span>Access required for this embedded project</span>
        <span class="k-badge k-badge--danger">instances/access denied</span>
      </div>
      <p class="k-project-embed__denied-copy">
        Your workspace identity does not hold access to this production project. Surrounding document content remains readable.
      </p>
    </div>

    <div v-else-if="resolved?.error" class="k-project-embed__state">
      <InlineNotification
        tone="warning"
        title="Embed route unavailable"
        :message="resolved.error"
        action-label="Retry"
        @action="reloadFrame"
      />
    </div>

    <iframe
      v-else-if="resolved?.url"
      ref="iframeRef"
      :key="`${projectUid}:${resolved.url}:${frameKey}`"
      :src="resolved.url"
      :title="`Embedded Railgrid Project ${embedInfo?.displayName || projectName}`"
      :style="{ height: `${effectiveHeight}px` }"
      class="k-project-embed__frame"
      sandbox="allow-scripts allow-same-origin allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox"
      referrerpolicy="no-referrer"
    />
  </div>
</template>

<style scoped>
.k-project-embed {
  overflow: hidden;
  display: flex;
  flex-direction: column;
}
.k-project-embed__bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  border-bottom: 1px solid var(--border-subtle, var(--color-border-subtle));
  background: var(--bg-surface, var(--color-surface));
}
.k-project-embed__meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.k-project-embed__title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary, var(--color-text-primary));
}
.k-project-embed__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.k-project-embed__state,
.k-project-embed__denied {
  padding: 16px;
}
.k-project-embed__denied-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary, var(--color-text-primary));
}
.k-project-embed__denied-copy {
  margin: 6px 0 0;
  font-size: 12px;
  color: var(--text-secondary, var(--color-text-secondary));
}
.k-project-embed__frame {
  width: 100%;
  border: 0;
  display: block;
  background: var(--bg-surface-elevated, var(--color-surface-raised));
}
</style>
