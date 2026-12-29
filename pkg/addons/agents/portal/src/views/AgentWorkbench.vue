<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useAgentDOMID } from '../vue/runtime'
import type { AgentWorkbenchTabDescriptor, AgentWorkbenchTabID } from '../agent-workbench'

const domID = useAgentDOMID()
const rootRef = ref<HTMLElement | null>(null)

const props = defineProps<{
  active: AgentWorkbenchTabID
  tabs?: readonly AgentWorkbenchTabDescriptor[]
  hasProject?: boolean
  hasEdgeWorkspace?: boolean
  hasDelegated?: boolean
  includeAgentTabs?: boolean
  sideQuestionTabs?: readonly AgentWorkbenchTabDescriptor[]
  uiMockTabs?: readonly AgentWorkbenchTabDescriptor[]
  subagentTabs?: readonly AgentWorkbenchTabDescriptor[]
  attachmentTabs?: readonly AgentWorkbenchTabDescriptor[]
}>()

const mountedTabIDs = computed(() => (props.tabs ? new Set(props.tabs.map(tab => tab.id)) : null))

function isActive(tab: AgentWorkbenchTabID): boolean {
  return props.active === tab
}

function panelLabelledBy(tabID: AgentWorkbenchTabID): string | undefined {
  if (mountedTabIDs.value && !mountedTabIDs.value.has(tabID)) return undefined
  return domID(`agents-workbench-tab-${tabID}`)
}

function panelLabel(tabID: AgentWorkbenchTabID, fallback: string): string | undefined {
  return panelLabelledBy(tabID) ? undefined : fallback
}

// Blur any focused descendant inside a panel before Vue sets aria-hidden="true"
// on tab change (prevents browser a11y warnings on e.g. launcher search input).
watch(() => props.active, nextActive => {
  if (typeof document === 'undefined') return
  const focused = document.activeElement
  if (!(focused instanceof HTMLElement) || !rootRef.value?.contains(focused)) return
  const panel = focused.closest<HTMLElement>('.agents-workbench-panel')
  if (panel && panel.id !== domID(`agents-workbench-panel-${nextActive}`)) {
    focused.blur()
  }
}, { flush: 'sync' })
</script>

<template>
  <div ref="rootRef" class="agents-workbench" data-agent-workbench>
    <template v-if="hasProject">
      <section
        :id="domID('agents-workbench-panel-preview')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('preview')"
        :aria-label="panelLabel('preview', 'Preview')"
        :class="{ 'is-active': isActive('preview') }"
        :aria-hidden="!isActive('preview') ? 'true' : undefined"
        :inert="!isActive('preview')"
        v-show="isActive('preview')"
      >
        <slot name="preview" />
      </section>
      <section
        :id="domID('agents-workbench-panel-publishing')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('publishing')"
        :aria-label="panelLabel('publishing', 'Publishing')"
        :class="{ 'is-active': isActive('publishing') }"
        :aria-hidden="!isActive('publishing') ? 'true' : undefined"
        :inert="!isActive('publishing')"
        v-show="isActive('publishing')"
      >
        <slot name="publishing" />
      </section>
      <section
        :id="domID('agents-workbench-panel-history')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('history')"
        :aria-label="panelLabel('history', 'History')"
        :class="{ 'is-active': isActive('history') }"
        :aria-hidden="!isActive('history') ? 'true' : undefined"
        :inert="!isActive('history')"
        v-show="isActive('history')"
      >
        <slot name="history" />
      </section>
      <section
        :id="domID('agents-workbench-panel-integrations')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('integrations')"
        :aria-label="panelLabel('integrations', 'Integrations')"
        :class="{ 'is-active': isActive('integrations') }"
        :aria-hidden="!isActive('integrations') ? 'true' : undefined"
        :inert="!isActive('integrations')"
        v-show="isActive('integrations')"
      >
        <slot name="integrations" />
      </section>
      <section
        :id="domID('agents-workbench-panel-project-settings')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('project-settings')"
        :aria-label="panelLabel('project-settings', 'Project Settings')"
        :class="{ 'is-active': isActive('project-settings') }"
        :aria-hidden="!isActive('project-settings') ? 'true' : undefined"
        :inert="!isActive('project-settings')"
        v-show="isActive('project-settings')"
      >
        <slot name="project-settings" />
      </section>
    </template>

    <section
      v-if="hasProject || hasEdgeWorkspace"
      :id="domID('agents-workbench-panel-code')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy('code')"
      :aria-label="panelLabel('code', 'Code')"
      :class="{ 'is-active': isActive('code') }"
      :aria-hidden="!isActive('code') ? 'true' : undefined"
      :inert="!isActive('code')"
      v-show="isActive('code')"
    >
      <slot name="code" />
    </section>

    <section
      v-if="hasDelegated"
      :id="domID('agents-workbench-panel-delegated')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy('delegated')"
      :aria-label="panelLabel('delegated', 'Delegated')"
      :class="{ 'is-active': isActive('delegated') }"
      :aria-hidden="!isActive('delegated') ? 'true' : undefined"
      :inert="!isActive('delegated')"
      v-show="isActive('delegated')"
    >
      <slot name="delegated" />
    </section>

    <template v-if="includeAgentTabs">
      <section
        :id="domID('agents-workbench-panel-config')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('config')"
        :aria-label="panelLabel('config', 'Config')"
        :class="{ 'is-active': isActive('config') }"
        :aria-hidden="!isActive('config') ? 'true' : undefined"
        :inert="!isActive('config')"
        v-show="isActive('config')"
      >
        <slot name="config" />
      </section>
      <section
        :id="domID('agents-workbench-panel-tools')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('tools')"
        :aria-label="panelLabel('tools', 'Tools')"
        :class="{ 'is-active': isActive('tools') }"
        :aria-hidden="!isActive('tools') ? 'true' : undefined"
        :inert="!isActive('tools')"
        v-show="isActive('tools')"
      >
        <slot name="tools" />
      </section>
      <section
        :id="domID('agents-workbench-panel-automation')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('automation')"
        :aria-label="panelLabel('automation', 'Schedules & triggers')"
        :class="{ 'is-active': isActive('automation') }"
        :aria-hidden="!isActive('automation') ? 'true' : undefined"
        :inert="!isActive('automation')"
        v-show="isActive('automation')"
      >
        <slot name="automation" />
      </section>
      <section
        :id="domID('agents-workbench-panel-runs')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('runs')"
        :aria-label="panelLabel('runs', 'Runs')"
        :class="{ 'is-active': isActive('runs') }"
        :aria-hidden="!isActive('runs') ? 'true' : undefined"
        :inert="!isActive('runs')"
        v-show="isActive('runs')"
      >
        <slot name="runs" />
      </section>
      <section
        :id="domID('agents-workbench-panel-skills')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="panelLabelledBy('skills')"
        :aria-label="panelLabel('skills', 'Skills')"
        :class="{ 'is-active': isActive('skills') }"
        :aria-hidden="!isActive('skills') ? 'true' : undefined"
        :inert="!isActive('skills')"
        v-show="isActive('skills')"
      >
        <slot name="skills" />
      </section>
    </template>
    <section
      v-for="tab in sideQuestionTabs ?? []"
      :key="tab.id"
      :id="domID(`agents-workbench-panel-${tab.id}`)"
      class="agents-workbench-panel agents-workbench-panel--side-question"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy(tab.id)"
      :aria-label="panelLabel(tab.id, tab.title)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
      :inert="!isActive(tab.id)"
      v-show="isActive(tab.id)"
    >
      <slot name="side-question" :tab="tab" :active="isActive(tab.id)" />
    </section>
    <section
      v-for="tab in uiMockTabs ?? []"
      :key="tab.id"
      :id="domID(`agents-workbench-panel-${tab.id}`)"
      class="agents-workbench-panel agents-workbench-panel--ui-mock"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy(tab.id)"
      :aria-label="panelLabel(tab.id, tab.title)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
      :inert="!isActive(tab.id)"
      v-show="isActive(tab.id)"
    >
      <slot name="ui-mock" :tab="tab" :active="isActive(tab.id)" />
    </section>
    <section
      v-for="tab in subagentTabs ?? []"
      :key="tab.id"
      :id="domID(`agents-workbench-panel-${tab.id}`)"
      class="agents-workbench-panel agents-workbench-panel--subagent"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy(tab.id)"
      :aria-label="panelLabel(tab.id, tab.title)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
      :inert="!isActive(tab.id)"
      v-show="isActive(tab.id)"
    >
      <slot name="subagent" :tab="tab" :active="isActive(tab.id)" />
    </section>
    <section
      v-for="tab in attachmentTabs ?? []"
      :key="tab.id"
      :id="domID(`agents-workbench-panel-${tab.id}`)"
      class="agents-workbench-panel agents-workbench-panel--attachment"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy(tab.id)"
      :aria-label="panelLabel(tab.id, tab.title)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
      :inert="!isActive(tab.id)"
      v-show="isActive(tab.id)"
    >
      <slot name="attachment" :tab="tab" :active="isActive(tab.id)" />
    </section>
    <section
      :id="domID('agents-workbench-panel-launcher')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="panelLabelledBy('launcher')"
      :aria-label="panelLabel('launcher', 'New tab launcher')"
      :class="{ 'is-active': isActive('launcher') }"
      :aria-hidden="!isActive('launcher') ? 'true' : undefined"
      :inert="!isActive('launcher')"
      v-show="isActive('launcher')"
    >
      <slot name="launcher" />
    </section>
  </div>
</template>
