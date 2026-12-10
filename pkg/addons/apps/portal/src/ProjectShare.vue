<script setup lang="ts">
// The Share dialog's data: what v1's App.vue kept for it. It reads the
// project's publishing, the preview's access, its grants and its edge state,
// and does what the dialog asks: the policies through the verbs, the grants
// through sharing.ts as the person signed in.
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { api } from './api'
import { errorText } from './format'
import ProjectShareDialog from './ProjectShareDialog.vue'
import {
  previewEdgeState,
  publishingSelection,
  revokeGrant,
  shareGrant,
  sharingApi,
  shouldPollPublishing,
} from './sharing'
import type { Project, ProjectPreviewAccess, ProjectPublishing, ProjectPublishingGrant, ProjectPublishingMode, RailgridContext } from './types'

const props = defineProps<{ ctx: RailgridContext; project: Project; open: boolean }>()
const emit = defineEmits<{ close: []; 'open-publishing': [] }>()

const POLL_MS = 5000

type LoadState = 'idle' | 'loading' | 'partial' | 'ready' | 'error'
type BusyAction = null | 'save' | 'invite' | 'revoke' | 'disable'

const publishing = ref<ProjectPublishing | null>(null)
const previewAccess = ref<ProjectPreviewAccess | null>(null)
const previewGrants = ref<ProjectPublishingGrant[]>([])
const previewEdge = ref<{ pending: boolean; error: string }>({ pending: false, error: '' })
const loadState = ref<LoadState>('idle')
const loadError = ref<string | null>(null)
const refreshing = ref(false)
const actionError = ref<string | null>(null)
const busy = ref(false)
const busyAction = ref<BusyAction>(null)
const busyTarget = ref('')
const shareMode = ref<ProjectPublishingMode>('restricted')
const previewMode = ref<ProjectPublishingMode>('restricted')
let generation = 0
let pollTimer: number | undefined

const projectName = computed(() => props.project.displayName || props.project.name)
const publicationStateAvailable = computed(() => publishing.value !== null)
const previewSavedMode = computed<ProjectPublishingMode>(() => (previewAccess.value?.mode === 'public' ? 'public' : 'restricted'))
const previewUnverified = computed(() => previewAccess.value === null && loadState.value !== 'loading')

function key(): string {
  return `${props.ctx.cluster}/${props.project.name}/${props.project.uid ?? ''}`
}

async function load(options: { quiet?: boolean } = {}) {
  const current = ++generation
  const owner = key()
  if (!options.quiet) {
    if (loadState.value === 'idle' || loadState.value === 'error') loadState.value = 'loading'
    else refreshing.value = true
  }
  const name = props.project.name
  const [pub, access, grants, edge] = await Promise.allSettled([
    sharingApi.getPublishing(props.ctx, name),
    api.getPreviewAccess(props.ctx, name),
    sharingApi.listGrants(props.ctx, name, 'preview-grants'),
    api.authorizeDevelopmentPreview(props.ctx, name),
  ])
  if (current !== generation || owner !== key()) return
  const firstLoad = publishing.value === null
  const wasSavedShareMode = publishingSelection(publishing.value)
  if (pub.status === 'fulfilled') {
    publishing.value = pub.value
    // Preserve an unsaved Production sharing mode draft during background polling.
    if (firstLoad || shareMode.value === wasSavedShareMode) shareMode.value = publishingSelection(pub.value)
  }
  if (access.status === 'fulfilled') {
    const wasSaved = previewSavedMode.value
    previewAccess.value = access.value
    // A draft the person has not saved survives a background refresh.
    if (previewMode.value === wasSaved || firstLoad) previewMode.value = previewSavedMode.value
  }
  if (grants.status === 'fulfilled') previewGrants.value = grants.value
  if (edge.status === 'fulfilled') previewEdge.value = previewEdgeState(edge.value)
  loadError.value = pub.status === 'rejected' ? errorText(pub.reason, 'Could not read production sharing.') : null
  const failures = [pub, access, grants].filter((result) => result.status === 'rejected').length
  loadState.value = failures === 0 ? 'ready' : failures === 3 ? 'error' : 'partial'
  refreshing.value = false
  schedulePoll()
}

function schedulePoll() {
  window.clearTimeout(pollTimer)
  if (!props.open) return
  const previewPending = previewAccess.value?.converged === false || previewEdge.value.pending
  if (shouldPollPublishing(publishing.value) || previewPending) {
    pollTimer = window.setTimeout(() => { void load({ quiet: true }) }, POLL_MS)
  }
}

async function act(action: BusyAction, target: string, work: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  busyAction.value = action
  busyTarget.value = target
  actionError.value = null
  const owner = key()
  try {
    await work()
  } catch (e) {
    if (owner === key()) actionError.value = errorText(e)
  } finally {
    busy.value = false
    busyAction.value = null
    busyTarget.value = ''
  }
}

function save() {
  void act('save', '', async () => {
    if (shareMode.value === 'public') {
      const ok = await confirmDialog({
        title: 'Open the Production app to anyone with the link?',
        message: 'Anyone with the link can open it, without signing in. Features inside the app may still require sign-in.',
        confirmLabel: 'Make public',
        danger: true,
      })
      if (!ok) return
    }
    publishing.value = await sharingApi.publish(props.ctx, props.project.name, shareMode.value)
    toast('ok', 'Production sharing updated.')
    schedulePoll()
  })
}

function savePreview() {
  void act(null, '', async () => {
    if (previewMode.value === 'public') {
      const ok = await confirmDialog({
        title: 'Make the development preview public?',
        message: 'This Preview is mutable. Anyone with the link could see test data and future changes.',
        confirmLabel: 'Make public',
        danger: true,
      })
      if (!ok) return
    }
    previewAccess.value = await api.setPreviewAccess(props.ctx, props.project.name, previewMode.value)
    toast('ok', 'Preview sharing updated.')
    schedulePoll()
  })
}

function invite(email: string) {
  void act('invite', email, async () => {
    const grants = await shareGrant(props.ctx, props.project.name, 'publishing-grants', email)
    if (publishing.value) publishing.value = { ...publishing.value, grants }
    toast('ok', `Shared production with ${email}.`)
  })
}

function previewInvite(email: string) {
  void act('invite', email, async () => {
    previewGrants.value = await shareGrant(props.ctx, props.project.name, 'preview-grants', email)
    toast('ok', `Shared preview with ${email}.`)
  })
}

function revoke(grant: string) {
  void act('revoke', grant, async () => {
    await revokeGrant(props.ctx, grant)
    if (publishing.value) publishing.value = { ...publishing.value, grants: (publishing.value.grants ?? []).filter((g) => g.name !== grant) }
    toast('ok', 'Production access removed.')
  })
}

function previewRevoke(grant: string) {
  void act('revoke', grant, async () => {
    await revokeGrant(props.ctx, grant)
    previewGrants.value = previewGrants.value.filter((g) => g.name !== grant)
    toast('ok', 'Preview access removed.')
  })
}

// disable unpublishes production: workspace members alone. The people it
// was shared with keep their grants until they are removed, which is offered.
function disable() {
  void act('disable', '', async () => {
    const ok = await confirmDialog({
      title: 'Disable production access?',
      message: 'Production keeps running on its URL, open to workspace members only.',
      confirmLabel: 'Disable access',
      danger: true,
    })
    if (!ok) return
    const result = await sharingApi.unpublish(props.ctx, props.project.name)
    publishing.value = result
    const remaining = (result.grants ?? []).filter((g) => !g.revoked)
    let revokeFailed = false
    try {
      if (remaining.length > 0) {
        const removeThem = await confirmDialog({
          title: `Also remove access for ${remaining.length} ${remaining.length === 1 ? 'person' : 'people'}?`,
          message: `${remaining.map((g) => g.email || g.user).join('\n')}\n\nKeep them to restore their access if you share Production again; until removed, they can still open it.`,
          confirmLabel: 'Remove their access',
          cancelLabel: 'Keep',
          danger: true,
        })
        if (removeThem) {
          for (const grant of remaining) {
            try {
              await revokeGrant(props.ctx, grant.name)
              if (publishing.value) publishing.value = { ...publishing.value, grants: (publishing.value.grants ?? []).filter((g) => g.name !== grant.name) }
            } catch (e) {
              revokeFailed = true
              throw e
            }
          }
        }
      }
      if (!revokeFailed) toast('ok', 'Production external access disabled.')
    } finally {
      try {
        publishing.value = await sharingApi.getPublishing(props.ctx, props.project.name)
        shareMode.value = publishingSelection(publishing.value)
      } catch {
        // Ignore refresh error after partial disable/revoke; original error surfaces if any.
      }
    }
  })
}

watch([() => props.open, () => key()] as const, ([open]) => {
  if (open) {
    generation++
    publishing.value = null
    previewAccess.value = null
    previewGrants.value = []
    loadState.value = 'idle'
    actionError.value = null
    void load()
  } else {
    window.clearTimeout(pollTimer)
  }
}, { immediate: true })

onBeforeUnmount(() => {
  generation++
  window.clearTimeout(pollTimer)
})
</script>

<template>
  <ProjectShareDialog
    v-if="open"
    :open="open"
    :project-name="projectName"
    v-model:mode="shareMode"
    :published="Boolean(publishing?.published)"
    :publication-state-available="publicationStateAvailable"
    :publication="publishing?.publication"
    :production-url="publishing?.publication?.url ?? ''"
    :production-ready="Boolean(publishing?.publication)"
    :grants="publishing?.grants ?? []"
    v-model:preview-mode="previewMode"
    :preview-saved-mode="previewSavedMode"
    :preview-url="previewAccess?.url ?? ''"
    :preview-supported="Boolean(previewAccess?.supported)"
    :preview-unverified="previewUnverified"
    :preview-converged="previewAccess?.converged !== false"
    :preview-edge-pending="previewEdge.pending"
    :preview-error="previewEdge.error || null"
    :preview-grants="previewGrants"
    :busy="busy"
    :busy-action="busyAction"
    :busy-target="busyTarget"
    :loading="loadState === 'loading' || loadState === 'idle'"
    :refreshing="refreshing"
    :error="actionError"
    :load-state="loadState === 'idle' ? 'loading' : loadState"
    :load-error="loadError"
    @close="emit('close')"
    @save="save"
    @save-preview="savePreview"
    @invite="invite"
    @preview-invite="previewInvite"
    @revoke="revoke"
    @preview-revoke="previewRevoke"
    @disable="disable"
    @open-publishing="emit('open-publishing')"
    @retry="load()"
  />
</template>
