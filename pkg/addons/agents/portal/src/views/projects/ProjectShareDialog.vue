<script setup lang="ts">
import { ref, watch } from 'vue'
import ModalDialog from '@portal/portalkit/ModalDialog.vue'
import { Copy, X } from 'lucide-vue-next'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../../api'
import { getPreviewAccess, setPreviewAccess, type ProjectPreviewAccess } from '../../projectsApi'

const props = defineProps<{ open: boolean; api: ApiClient; projectName: string }>()
const emit = defineEmits<{ close: [] }>()

const loading = ref(false)
const saving = ref(false)
const access = ref<ProjectPreviewAccess | null>(null)

async function load(): Promise<void> {
  if (!props.open || !props.projectName) return
  loading.value = true
  try {
    access.value = await getPreviewAccess(props.api.ctx, props.projectName)
  } catch {
    access.value = { mode: 'private' }
  } finally {
    loading.value = false
  }
}

watch([() => props.open, () => props.projectName], () => { void load() }, { immediate: true })

async function updateMode(mode: 'private' | 'public'): Promise<void> {
  if (saving.value) return
  saving.value = true
  try {
    access.value = await setPreviewAccess(props.api.ctx, props.projectName, mode)
    toast('ok', `Visibility set to ${access.value.mode}.`)
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Could not update sharing visibility.')
  } finally {
    saving.value = false
  }
}

async function copyURL(url?: string): Promise<void> {
  if (!url || typeof navigator === 'undefined' || !navigator.clipboard) return
  try {
    await navigator.clipboard.writeText(url)
    toast('ok', 'URL copied to clipboard.')
  } catch {
    toast('error', 'Could not copy URL.')
  }
}
</script>

<template>
  <ModalDialog
    :open="open"
    :teleport-to="false"
    size="sm"
    :title="`Share ${projectName}`"
    description="Manage preview URL access and Railgrid SSO visibility."
    @close="emit('close')"
  >
    <template #header-extra>
      <button type="button" class="k-icon-action" aria-label="Close share dialog" @click="emit('close')">
        <X :size="16" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </template>
    <div class="agents-modal-card__body">
      <div v-if="access?.productionURL" class="agents-modal-row">
        <div class="agents-modal-row__text">
          <strong>Production URL</strong>
          <code>{{ access.productionURL }}</code>
        </div>
        <button type="button" class="k-btn k-btn--ghost" @click="copyURL(access.productionURL)">
          <Copy :size="13" aria-hidden="true" /> Copy
        </button>
      </div>

      <div class="agents-modal-row">
        <div class="agents-modal-row__text">
          <strong>Preview URL</strong>
          <code>{{ access?.previewURL || `https://${projectName}-dev.railgrid.local` }}</code>
        </div>
        <button v-if="access?.previewURL" type="button" class="k-btn k-btn--ghost" @click="copyURL(access.previewURL)">
          <Copy :size="13" aria-hidden="true" /> Copy
        </button>
      </div>

      <div class="agents-modal-row">
        <div class="agents-modal-row__text">
          <strong>Preview visibility</strong>
          <span class="muted">{{ loading ? 'Loading…' : access?.mode === 'public' ? 'Anyone with link' : 'Workspace members (Railgrid SSO)' }}</span>
        </div>
        <div class="agents-modal-seg">
          <button
            type="button"
            :class="['k-btn', access?.mode !== 'public' ? 'k-btn--primary' : 'k-btn--ghost']"
            :disabled="saving"
            @click="updateMode('private')"
          >
            Workspace
          </button>
          <button
            type="button"
            :class="['k-btn', access?.mode === 'public' ? 'k-btn--primary' : 'k-btn--ghost']"
            :disabled="saving"
            @click="updateMode('public')"
          >
            Public
          </button>
        </div>
      </div>
    </div>
  </ModalDialog>
</template>
