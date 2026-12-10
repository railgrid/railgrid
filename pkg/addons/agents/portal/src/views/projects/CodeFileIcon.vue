<script setup lang="ts">
import { computed } from 'vue'
import {
  Box,
  FileText,
  Folder,
  FolderCog,
  FolderCode,
  FolderGit2,
  FolderOpen,
  GitBranch,
} from 'lucide-vue-next'
import { fileIconDescriptor } from './codeTree'

const props = withDefaults(defineProps<{
  name: string
  dir?: boolean
  expanded?: boolean
  size?: number
}>(), {
  dir: false,
  expanded: false,
  size: 15,
})

const desc = computed(() => fileIconDescriptor(props.name, props.dir))

const folderComponent = computed(() => {
  if (props.expanded) return FolderOpen
  switch (desc.value.tone) {
    case 'folder-github':
      return FolderGit2
    case 'folder-src':
    case 'folder-test':
      return FolderCode
    case 'folder-config':
      return FolderCog
    default:
      return Folder
  }
})
</script>

<template>
  <span class="agents-code-icon" :class="`is-${desc.tone}`" aria-hidden="true">
    <component v-if="desc.kind === 'folder'" :is="folderComponent" :size="size" :stroke-width="1.75" />
    <span v-else-if="desc.kind === 'badge'" class="agents-code-icon__glyph">{{ desc.glyph }}</span>
    <GitBranch v-else-if="desc.tone === 'git'" :size="size" :stroke-width="1.8" />
    <Box v-else-if="desc.tone === 'docker'" :size="size" :stroke-width="1.8" />
    <FileText v-else :size="size" :stroke-width="1.75" />
  </span>
</template>
