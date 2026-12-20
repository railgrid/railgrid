<script setup lang="ts">
import { computed, ref } from 'vue'
import { FolderGit2, X } from 'lucide-vue-next'
import type { EdgeFolderCatalog } from '../agent-config'
import type { EdgeFolderMode, EdgeWorkspaceSetting } from '../types'

const props = defineProps<{
  catalog: EdgeFolderCatalog
  modelValue: EdgeWorkspaceSetting | null
  disabled?: boolean
}>()

const emit = defineEmits<{
  'update:modelValue': [value: EdgeWorkspaceSetting | null]
}>()

const open = ref(false)

const selectedFolderIDs = computed(() => {
  if (!props.modelValue) return []
  return [props.modelValue.primaryFolderId, ...(props.modelValue.additionalFolderIds ?? [])]
})

const canUseDirect = computed(() => {
  if (!props.modelValue) return false
  return selectedFolderIDs.value.every(id => props.catalog.folders.find(f => f.id === id)?.allowDirect)
})

const triggerLabel = computed(() => {
  if (!props.modelValue) return 'Local folder'
  const set = props.modelValue.folderSetId
    ? props.catalog.folderSets.find(s => s.id === props.modelValue?.folderSetId)
    : undefined
  const primary = props.catalog.folders.find(f => f.id === props.modelValue?.primaryFolderId)
  const name = set?.displayName || primary?.displayName || props.modelValue.primaryFolderId
  const extra = (props.modelValue.additionalFolderIds ?? []).length
  const mode = props.modelValue.mode === 'direct' ? 'direct' : 'worktree'
  return `${name}${extra && !set ? ` (+${extra})` : ''} · ${mode}`
})

function clear() {
  emit('update:modelValue', null)
  open.value = false
}

function pickSet(setID: string) {
  const set = props.catalog.folderSets.find(s => s.id === setID)
  if (!set) return
  const primary = props.catalog.folders.find(f => f.id === set.primaryFolderId)
  emit('update:modelValue', {
    folderSetId: set.id,
    primaryFolderId: set.primaryFolderId,
    ...(set.additionalFolderIds?.length ? { additionalFolderIds: [...set.additionalFolderIds] } : {}),
    mode: primary?.defaultMode === 'direct' ? 'direct' : 'worktree',
  })
}

function pickPrimary(folderID: string) {
  const folder = props.catalog.folders.find(f => f.id === folderID)
  if (!folder) return
  const prevSiblings = (props.modelValue?.additionalFolderIds ?? []).filter(id => id !== folderID)
  const defaultMode: EdgeFolderMode = folder.defaultMode === 'direct' && folder.allowDirect ? 'direct' : 'worktree'
  const mode: EdgeFolderMode = props.modelValue?.mode === 'direct' && folder.allowDirect && prevSiblings.every(id => props.catalog.folders.find(f => f.id === id)?.allowDirect)
    ? 'direct'
    : defaultMode
  emit('update:modelValue', {
    primaryFolderId: folderID,
    ...(prevSiblings.length ? { additionalFolderIds: prevSiblings } : {}),
    mode,
  })
}

function toggleSibling(folderID: string) {
  if (!props.modelValue || folderID === props.modelValue.primaryFolderId) return
  const cur = props.modelValue.additionalFolderIds ?? []
  const next = cur.includes(folderID) ? cur.filter(id => id !== folderID) : [...cur, folderID]
  const allDirectOK = [props.modelValue.primaryFolderId, ...next].every(id => props.catalog.folders.find(f => f.id === id)?.allowDirect)
  const mode: EdgeFolderMode = props.modelValue.mode === 'direct' && allDirectOK ? 'direct' : 'worktree'
  emit('update:modelValue', {
    primaryFolderId: props.modelValue.primaryFolderId,
    ...(next.length ? { additionalFolderIds: next } : {}),
    mode,
  })
}

function setMode(mode: EdgeFolderMode) {
  if (!props.modelValue) return
  if (mode === 'direct' && !canUseDirect.value) return
  emit('update:modelValue', { ...props.modelValue, mode })
}
</script>

<template>
  <div class="edge-ws-picker" data-edge-workspace-picker>
    <button
      type="button"
      class="k-btn k-btn--ghost edge-ws-picker__trigger"
      :class="{ 'is-bound': !!modelValue }"
      :disabled="disabled"
      :aria-expanded="open ? 'true' : 'false'"
      title="Bind this new thread to a local repository or folder on the edge"
      @click="open = !open"
    >
      <FolderGit2 :size="13" aria-hidden="true" />
      <span>{{ triggerLabel }}</span>
      <X
        v-if="modelValue && !disabled"
        :size="12"
        aria-label="Clear local folder"
        @click.stop="clear"
      />
    </button>

    <div v-if="open && !disabled" class="edge-ws-picker__menu" role="dialog" aria-label="Choose local workspace folder">
      <div class="edge-ws-picker__row">
        <button type="button" class="k-btn k-btn--ghost" :class="{ 'is-selected': !modelValue }" @click="clear">
          No local folder (Scratch / Railgrid Projects)
        </button>
      </div>

      <template v-if="catalog.folderSets.length">
        <div class="edge-ws-picker__label">Folder sets</div>
        <button
          v-for="set in catalog.folderSets"
          :key="set.id"
          type="button"
          class="k-btn k-btn--ghost edge-ws-picker__option"
          :class="{ 'is-selected': modelValue?.folderSetId === set.id }"
          @click="pickSet(set.id)"
        >
          <span>{{ set.displayName || set.id }}</span>
          <span class="edge-ws-picker__meta">{{ set.primaryFolderId }}<template v-if="set.additionalFolderIds?.length"> + {{ set.additionalFolderIds.join(', ') }}</template></span>
        </button>
      </template>

      <div class="edge-ws-picker__label">Primary folder ({{ catalog.edgeName }})</div>
      <button
        v-for="folder in catalog.folders"
        :key="folder.id"
        type="button"
        class="k-btn k-btn--ghost edge-ws-picker__option"
        :class="{ 'is-selected': modelValue?.primaryFolderId === folder.id && !modelValue?.folderSetId }"
        @click="pickPrimary(folder.id)"
      >
        <span>{{ folder.displayName || folder.id }}</span>
        <span class="edge-ws-picker__meta">{{ folder.currentBranch || (folder.isGitRepo ? 'git' : 'non-git') }}</span>
      </button>

      <template v-if="modelValue && catalog.folders.length > 1">
        <div class="edge-ws-picker__label">Additional sibling folders</div>
        <label
          v-for="folder in catalog.folders.filter(f => f.id !== modelValue?.primaryFolderId)"
          :key="`sib-${folder.id}`"
          class="edge-ws-picker__check"
        >
          <input
            type="checkbox"
            :checked="(modelValue.additionalFolderIds ?? []).includes(folder.id)"
            @change="toggleSibling(folder.id)"
          />
          <span>{{ folder.displayName || folder.id }}</span>
        </label>
      </template>

      <template v-if="modelValue">
        <div class="edge-ws-picker__label">Mode</div>
        <div class="edge-ws-picker__modes">
          <button
            type="button"
            class="k-btn k-btn--ghost"
            :class="{ 'is-selected': (modelValue.mode || 'worktree') === 'worktree' }"
            @click="setMode('worktree')"
          >
            Worktree (isolated)
          </button>
          <button
            type="button"
            class="k-btn k-btn--ghost"
            :class="{ 'is-selected': modelValue.mode === 'direct' }"
            :disabled="!canUseDirect"
            :title="canUseDirect ? 'Edit local checkout directly in place' : 'Not all selected folders allow direct editing'"
            @click="setMode('direct')"
          >
            Direct (in-place)
          </button>
        </div>
      </template>

      <div class="edge-ws-picker__footer">
        <button type="button" class="k-btn k-btn--primary" @click="open = false">Done</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.edge-ws-picker { position: relative; display: inline-flex; align-items: center; }
.edge-ws-picker__trigger { display: inline-flex; align-items: center; gap: 5px; font-size: 12px; max-width: 240px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.edge-ws-picker__trigger.is-bound { color: var(--color-accent); border-color: color-mix(in srgb, var(--color-accent) 40%, transparent); background: var(--color-accent-subtle); }
.edge-ws-picker__menu { position: absolute; bottom: calc(100% + 6px); left: 0; z-index: 40; min-width: 280px; max-width: 340px; max-height: 360px; overflow-y: auto; display: flex; flex-direction: column; gap: 4px; padding: 10px; border: 1px solid var(--color-border-subtle); border-radius: 8px; background: var(--color-surface); box-shadow: 0 8px 24px rgba(0,0,0,.22); }
.edge-ws-picker__label { font-size: 10px; font-weight: 600; text-transform: uppercase; letter-spacing: .08em; color: var(--color-text-muted); margin-top: 6px; padding: 0 4px; }
.edge-ws-picker__option { display: flex; justify-content: space-between; align-items: center; width: 100%; text-align: left; font-size: 12px; }
.edge-ws-picker__option.is-selected, .edge-ws-picker__row .is-selected, .edge-ws-picker__modes .is-selected { background: var(--color-accent-subtle); color: var(--color-accent); }
.edge-ws-picker__meta { font-size: 11px; color: var(--color-text-muted); font-family: var(--font-mono, ui-monospace, monospace); }
.edge-ws-picker__check { display: flex; align-items: center; gap: 6px; padding: 3px 6px; font-size: 12px; cursor: pointer; }
.edge-ws-picker__modes { display: flex; gap: 6px; }
.edge-ws-picker__footer { display: flex; justify-content: flex-end; margin-top: 6px; }
</style>
