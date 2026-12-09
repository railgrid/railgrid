<script setup lang="ts">
import { ref, watch } from 'vue'
import { FileCode2, Loader2, RefreshCw } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import type { ApiClient } from '../../api'
import { listProjectFiles, readProjectFile, type ProjectFileEntry } from '../../projectsApi'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean; refreshTick?: number }>()

const loading = ref(false)
const fileLoading = ref(false)
const error = ref('')
const files = ref<ProjectFileEntry[]>([])
const selectedPath = ref('')
const fileContent = ref('')

async function loadFiles(): Promise<void> {
  if (!props.projectName) return
  loading.value = true
  error.value = ''
  try {
    const res = await listProjectFiles(props.api.ctx, props.projectName)
    files.value = (res.files ?? []).filter(f => !f.dir)
    if (files.value.length && (!selectedPath.value || !files.value.some(f => f.path === selectedPath.value))) {
      await selectFile(files.value[0].path)
    }
  } catch (err) {
    error.value = err instanceof Error ? err.message : 'Code explorer unavailable.'
  } finally {
    loading.value = false
  }
}

async function selectFile(path: string): Promise<void> {
  selectedPath.value = path
  fileLoading.value = true
  try {
    const res = await readProjectFile(props.api.ctx, props.projectName, path)
    fileContent.value = res.binary ? '(Binary file preview omitted)' : (res.content ?? '')
  } catch (err) {
    fileContent.value = err instanceof Error ? `Error loading ${path}: ${err.message}` : 'Could not read file.'
  } finally {
    fileLoading.value = false
  }
}

watch([() => props.projectName, () => props.active, () => props.refreshTick], ([name, active]) => {
  if (name && active) void loadFiles()
}, { immediate: true })
</script>

<template>
  <div class="agents-project-pane">
    <div class="agents-project-toolbar">
      <div class="agents-project-toolbar__url">
        <FileCode2 :size="14" :stroke-width="1.75" aria-hidden="true" />
        <span>Workspace files ({{ files.length }})</span>
      </div>
      <button type="button" class="k-icon-action" :disabled="loading" title="Refresh files" aria-label="Refresh files" @click="loadFiles">
        <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </div>

    <div class="agents-project-pane__scroll">
      <InlineNotification
        v-if="error"
        tone="warning"
        title="Code capability unavailable"
        :message="error"
        action-label="Retry"
        @action="loadFiles"
      />
      <div v-else-if="loading && files.length === 0" class="agents-project-state">
        <Loader2 class="k-spin" :size="18" aria-hidden="true" />
        <span>Loading workspace files…</span>
      </div>
      <div v-else-if="files.length === 0" class="agents-project-state">
        <span>No files generated yet in {{ projectName }}.</span>
      </div>
      <template v-else>
        <div class="agents-code-filelist" role="tablist" aria-label="Project source files">
          <button
            v-for="file in files"
            :key="file.path"
            type="button"
            class="agents-code-filebtn"
            :class="{ 'is-active': selectedPath === file.path }"
            @click="selectFile(file.path)"
          >
            {{ file.path }}
          </button>
        </div>
        <pre class="agents-code-viewer"><code>{{ fileLoading ? 'Loading file…' : fileContent }}</code></pre>
      </template>
    </div>
  </div>
</template>
