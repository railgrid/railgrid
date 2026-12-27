<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import ShareDialog from '@portal/portalkit/ShareDialog.vue'
import type { ShareAccessOption, ShareDialogLink, ShareFooterStatus } from '@portal/portalkit/share'
import { trackAddon } from '@portal/portalkit/telemetry'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import { getPreviewAccess, setPreviewAccess, type ProjectPreviewAccess } from '../../projectsApi'

const props = defineProps<{ open: boolean; api: ApiClient; projectName: string }>()
const emit = defineEmits<{ close: [] }>()

const loading = ref(false)
const saving = ref(false)
const saveError = ref('')
const access = ref<ProjectPreviewAccess | null>(null)

const isPublic = computed(() => access.value?.mode === 'public')
const selectedAccess = computed(() => (isPublic.value ? 'public' : 'private'))

const links = computed<ShareDialogLink[]>(() => {
  const items: ShareDialogLink[] = []
  if (access.value?.productionURL) {
    items.push({
      id: 'production',
      label: 'Production',
      url: access.value.productionURL,
      tag: 'Live',
      tagTone: 'success',
      subtext: 'Managed in Publishing',
    })
  }
  const realPreviewURL = access.value?.previewURL
  const previewURL = realPreviewURL || `https://${props.projectName}-dev.railgrid.local`
  items.push({
    id: 'preview',
    label: access.value?.productionURL ? 'Preview' : 'Preview URL',
    url: previewURL,
    tag: access.value?.productionURL ? 'Dev' : undefined,
    tagTone: access.value?.productionURL ? 'warning' : undefined,
    copyDisabled: !realPreviewURL,
    openable: Boolean(realPreviewURL),
  })
  return items
})

const accessOptions: ShareAccessOption[] = [
  {
    value: 'private',
    title: 'Workspace members',
    description: 'Signed-in members via Railgrid SSO',
    icon: 'lock',
  },
  {
    value: 'public',
    title: 'Anyone with the link',
    description: 'Public preview — no Railgrid sign-in required',
    icon: 'globe',
    confirm: {
      message: 'Preview traffic will bypass Railgrid SSO. Anyone with the preview URL can open it.',
      confirmLabel: 'Make preview public',
      cancelLabel: 'Cancel',
    },
  },
]

const footerStatus = computed<ShareFooterStatus>(() => {
  if (loading.value && !access.value) {
    return { text: 'Checking preview access…', icon: 'lock' }
  }
  if (isPublic.value) {
    return { text: 'Public preview active', icon: 'globe', tone: 'warning', tag: 'Public', tagTone: 'warning' }
  }
  return { text: 'Railgrid SSO · Preview', icon: 'lock' }
})

async function load(): Promise<void> {
  if (!props.open || !props.projectName) return
  loading.value = true
  saveError.value = ''
  try {
    access.value = await getPreviewAccess(props.api.ctx, props.projectName)
  } catch {
    access.value = { mode: 'private' }
  } finally {
    loading.value = false
  }
}

watch([() => props.open, () => props.projectName], () => { void load() }, { immediate: true })

async function updateMode(mode: string): Promise<void> {
  if (saving.value || (mode !== 'private' && mode !== 'public')) return
  saving.value = true
  saveError.value = ''
  try {
    access.value = await setPreviewAccess(props.api.ctx, props.projectName, mode)
    trackAddon(props.api.ctx, 'project_shared', { visibility: access.value.mode })
    const label = access.value.mode === 'public' ? 'Anyone with the link' : 'Workspace members'
    toast('ok', `Visibility set to ${label}.`)
  } catch (err) {
    const message = err instanceof Error ? err.message : 'Could not update preview visibility. Please try again.'
    saveError.value = message
    toast('error', message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <ShareDialog
    :open="open"
    :teleport-to="false"
    :title="`Share ${projectName}`"
    :links="links"
    access-mode="selectable"
    access-heading="Preview access"
    :access-options="accessOptions"
    :selected-access="selectedAccess"
    :access-busy="saving"
    :access-error="saveError"
    :footer-status="footerStatus"
    @select-access="updateMode"
    @close="emit('close')"
  />
</template>
