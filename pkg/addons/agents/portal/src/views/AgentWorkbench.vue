<script setup lang="ts">
import { useAgentDOMID } from '../vue/runtime'
import type { AgentWorkbenchTabDescriptor, AgentWorkbenchTabID } from '../agent-workbench'

const domID = useAgentDOMID()

const props = defineProps<{
  active: AgentWorkbenchTabID
  hasProject?: boolean
  hasEdgeWorkspace?: boolean
  sideQuestionTabs?: readonly AgentWorkbenchTabDescriptor[]
  uiMockTabs?: readonly AgentWorkbenchTabDescriptor[]
  subagentTabs?: readonly AgentWorkbenchTabDescriptor[]
}>()

function isActive(tab: AgentWorkbenchTabID): boolean {
  return props.active === tab
}
</script>

<template>
  <div class="agents-workbench" data-agent-workbench>
    <template v-if="hasProject">
      <section
        :id="domID('agents-workbench-panel-preview')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="domID('agents-workbench-tab-preview')"
        :class="{ 'is-active': isActive('preview') }"
        :aria-hidden="!isActive('preview') ? 'true' : undefined"
        v-show="isActive('preview')"
      >
        <slot name="preview" />
      </section>
      <section
        :id="domID('agents-workbench-panel-code')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="domID('agents-workbench-tab-code')"
        :class="{ 'is-active': isActive('code') }"
        :aria-hidden="!isActive('code') ? 'true' : undefined"
        v-show="isActive('code')"
      >
        <slot name="code" />
      </section>
      <section
        :id="domID('agents-workbench-panel-publishing')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="domID('agents-workbench-tab-publishing')"
        :class="{ 'is-active': isActive('publishing') }"
        :aria-hidden="!isActive('publishing') ? 'true' : undefined"
        v-show="isActive('publishing')"
      >
        <slot name="publishing" />
      </section>
      <section
        :id="domID('agents-workbench-panel-history')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="domID('agents-workbench-tab-history')"
        :class="{ 'is-active': isActive('history') }"
        :aria-hidden="!isActive('history') ? 'true' : undefined"
        v-show="isActive('history')"
      >
        <slot name="history" />
      </section>
      <section
        :id="domID('agents-workbench-panel-integrations')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="domID('agents-workbench-tab-integrations')"
        :class="{ 'is-active': isActive('integrations') }"
        :aria-hidden="!isActive('integrations') ? 'true' : undefined"
        v-show="isActive('integrations')"
      >
        <slot name="integrations" />
      </section>
      <section
        :id="domID('agents-workbench-panel-project-settings')"
        class="agents-workbench-panel"
        role="tabpanel"
        :aria-labelledby="domID('agents-workbench-tab-project-settings')"
        :class="{ 'is-active': isActive('project-settings') }"
        :aria-hidden="!isActive('project-settings') ? 'true' : undefined"
        v-show="isActive('project-settings')"
      >
        <slot name="project-settings" />
      </section>
    </template>

    <section
      v-if="hasEdgeWorkspace"
      :id="domID('agents-workbench-panel-changes')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-changes')"
      :class="{ 'is-active': isActive('changes') }"
      :aria-hidden="!isActive('changes') ? 'true' : undefined"
      v-show="isActive('changes')"
    >
      <slot name="changes" />
    </section>

    <section
      :id="domID('agents-workbench-panel-config')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-config')"
      :class="{ 'is-active': isActive('config') }"
      :aria-hidden="!isActive('config') ? 'true' : undefined"
      v-show="isActive('config')"
    >
      <slot name="config" />
    </section>
    <section
      :id="domID('agents-workbench-panel-tools')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-tools')"
      :class="{ 'is-active': isActive('tools') }"
      :aria-hidden="!isActive('tools') ? 'true' : undefined"
      v-show="isActive('tools')"
    >
      <slot name="tools" />
    </section>
    <section
      :id="domID('agents-workbench-panel-automation')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-automation')"
      :class="{ 'is-active': isActive('automation') }"
      :aria-hidden="!isActive('automation') ? 'true' : undefined"
      v-show="isActive('automation')"
    >
      <slot name="automation" />
    </section>
    <section
      :id="domID('agents-workbench-panel-runs')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-runs')"
      :class="{ 'is-active': isActive('runs') }"
      :aria-hidden="!isActive('runs') ? 'true' : undefined"
      v-show="isActive('runs')"
    >
      <slot name="runs" />
    </section>
    <section
      :id="domID('agents-workbench-panel-skills')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-skills')"
      :class="{ 'is-active': isActive('skills') }"
      :aria-hidden="!isActive('skills') ? 'true' : undefined"
      v-show="isActive('skills')"
    >
      <slot name="skills" />
    </section>
    <section
      v-for="tab in sideQuestionTabs ?? []"
      :key="tab.id"
      :id="domID(`agents-workbench-panel-${tab.id}`)"
      class="agents-workbench-panel agents-workbench-panel--side-question"
      role="tabpanel"
      :aria-labelledby="domID(`agents-workbench-tab-${tab.id}`)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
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
      :aria-labelledby="domID(`agents-workbench-tab-${tab.id}`)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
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
      :aria-labelledby="domID(`agents-workbench-tab-${tab.id}`)"
      :class="{ 'is-active': isActive(tab.id) }"
      :aria-hidden="!isActive(tab.id) ? 'true' : undefined"
      v-show="isActive(tab.id)"
    >
      <slot name="subagent" :tab="tab" :active="isActive(tab.id)" />
    </section>
    <section
      :id="domID('agents-workbench-panel-launcher')"
      class="agents-workbench-panel"
      role="tabpanel"
      :aria-labelledby="domID('agents-workbench-tab-launcher')"
      :class="{ 'is-active': isActive('launcher') }"
      :aria-hidden="!isActive('launcher') ? 'true' : undefined"
      v-show="isActive('launcher')"
    >
      <slot name="launcher" />
    </section>
  </div>
</template>
