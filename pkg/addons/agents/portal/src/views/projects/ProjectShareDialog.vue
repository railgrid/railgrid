<script setup lang="ts">
import { ref, watch } from 'vue'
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
  <div v-if="open" class="agents-modal-backdrop" role="dialog" aria-modal="true" :aria-label="`Share ${projectName}`" @click.self="emit('close')">
    <div class="k-card agents-modal-card">
      <header class="agents-modal-card__head">
        <div>
          <h3>Share {{ projectName }}</h3>
          <p class="muted">Manage preview URL access and Railgrid SSO visibility.</p>
        </div>
        <button type="button" class="k-icon-action" aria-label="Close share dialog" @click="emit('close')">
          <X :size="15" :stroke-width="2" aria-hidden="true" />
        </button>
      </header>

      <div class="agents-modal-card__body">
        <div v-if="access?.productionURL" class="agents-modal-row">
          <div class="agents-modal-row__text">
            <strong>Production URL</strong>
            <code>{{ access.productionURL }}</code>
          </div>
          <button type="button" class="k-btn k-btn--secondary" @click="copyURL(access.productionURL)">
            <Copy :size="13" aria-hidden="true" /> Copy
          </button>
        </div>

        <div class="agents-modal-row">
          <div class="agents-modal-row__text">
            <strong>Preview URL</strong>
            <code>{{ access?.previewURL || `https://${projectName}-dev.railgrid.local` }}</code>
          </div>
          <button v-if="access?.previewURL" type="button" class="k-btn k-btn--secondary" @click="copyURL(access.previewURL)">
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
              class="k-btn"
              :class="access?.mode !== 'public' ? 'k-btn--primary' : 'k-btn--ghost'"
              :disabled="saving"
              @click="updateMode('private')"
            >
              Workspace
            </button>
            <button
              type="button"
              class="k-btn"
              :class="access?.mode === 'public' ? 'k-btn--primary' : 'k-btn--ghost'"
              :disabled="saving"
              @click="updateMode('public')"
            >
              Public
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
