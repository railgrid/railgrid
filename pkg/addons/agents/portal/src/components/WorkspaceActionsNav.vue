<script setup lang="ts">
import { computed, type Component } from 'vue'
import {
  ArrowUpRight,
  Bot,
  Boxes,
  FileText,
  GitBranch,
  Network,
  PanelsTopLeft,
  Presentation,
  Table,
  Terminal,
} from 'lucide-vue-next'
import type { AddonContext } from '@portal/addons/addonContext'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import {
  isAddonTargetBound,
  selectWorkspaceActions,
  type WorkspaceActionDefinition,
  type WorkspaceActionIconKey,
} from '@portal/agentkit/workspaceActions'

const props = defineProps<{
  ctx: AddonContext
}>()

const WORKSPACE_ACTION_ICONS: Record<WorkspaceActionIconKey, Component> = {
  projects: PanelsTopLeft,
  agents: Bot,
  worksuite: FileText,
  documents: FileText,
  slides: Presentation,
  sheets: Table,
  edges: Network,
  code: GitBranch,
  infrastructure: Boxes,
  mcp: Terminal,
}

type WorkspaceActionItem = WorkspaceActionDefinition & {
  icon: Component
  href: string | undefined
}

const workspaceActions = computed<WorkspaceActionItem[]>(() =>
  selectWorkspaceActions(addonName => isAddonTargetBound(props.ctx, addonName)).map(item => ({
    ...item,
    icon: WORKSPACE_ACTION_ICONS[item.iconKey],
    href: addonTargetHref(props.ctx, item.target),
  })),
)

function onWorkspaceActionClick(action: WorkspaceActionItem, event: MouseEvent): void {
  followAddonTarget(props.ctx, action.target, event)
}
</script>

<template>
  <nav v-if="workspaceActions.length" aria-label="Workspace actions" class="agents-zero-actions">
    <ul class="agents-zero-actions-list">
      <li v-for="action in workspaceActions" :key="action.key">
        <a
          :href="action.href"
          class="k-menu-item agents-zero-action-link"
          @click="onWorkspaceActionClick(action, $event)"
        >
          <span class="agents-zero-action-lead">
            <component :is="action.icon" class="agents-zero-action-icon" :stroke-width="1.75" aria-hidden="true" />
            <span class="agents-zero-action-label">{{ action.label }}</span>
          </span>
          <ArrowUpRight class="agents-zero-action-arrow" :stroke-width="1.75" aria-hidden="true" />
        </a>
      </li>
    </ul>
  </nav>
</template>
