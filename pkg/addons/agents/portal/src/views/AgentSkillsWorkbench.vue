<script setup lang="ts">
// The agent's Skills tab: v1's AgentSkillsWorkbench and AgentSkillActivation
// on the agent's skill catalog (agents/{name}/skill-catalog), with a skill's
// detail (skill-detail): its instructions and supporting files, as v1's
// skills library showed them. Enabling writes spec.skills, which names the
// ai.railgrid.ai Skills (a catalog entry's packagePath). The library itself,
// where skills are written, is the ai add-on's page.
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import Tabs from '@portal/portalkit/Tabs.vue'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import AISkillCatalogList from '@portal/agentkit/AISkillCatalogList.vue'
import AISkillIcon from '@portal/agentkit/AISkillIcon.vue'
import { filterAssistantSkills } from '@portal/agentkit/composerSkillsSearch'
import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import { toast } from '@portal/portalkit/toast'
import { computed, nextTick, ref, watch } from 'vue'
import { ArrowLeft, Loader2, Search, Sparkles, TriangleAlert, X } from 'lucide-vue-next'
import { aiPageHref, followAddonLink, type ApiClient } from '../api'
import ConfigSaveFeedback, { type ConfigSaveStatus } from '../components/ConfigSaveFeedback.vue'
import { mutate } from '../mutate'
import type { AppStore } from '../store'
import type { AgentSkill, AgentSkillCatalog, AgentSkillDetail } from '../types'
import { useAuthorityGuard, useStoreRevision } from '../vue/runtime'

ensureAgentUIStyles()

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  active?: boolean
  requestedSkill?: { id: string; nonce: number } | null
  canBuildSkill?: boolean
}>(), { active: true, requestedSkill: null, canBuildSkill: false })
const emit = defineEmits<{ 'requested-skill-handled': [nonce: number]; 'build-skill': [] }>()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const catalog = ref<AgentSkillCatalog>({ skills: [], warnings: [] })
const query = ref('')
const view = ref<'enabled' | 'available'>('enabled')
function addSkills() { view.value = 'available'; query.value = ''; searchInput.value?.focus() }
const searchInput = ref<HTMLInputElement | null>(null)
function clearSearch() { query.value = ''; searchInput.value?.focus() }
const loading = ref(false)
const catalogHasSnapshot = ref(false)
const catalogIncomplete = computed(() => catalogHasSnapshot.value && Boolean(catalog.value.warnings?.length))
const error = ref('')
const errorNotice = ref<HTMLElement | null>(null)
const busySkill = ref('')
const saveStatus = ref<ConfigSaveStatus>('idle')
const saveError = ref('')
let requestSerial = 0
let mutationSerial = 0

const agent = computed(() => { revision.value; return props.store.agent(props.name) })
// The agent names Skills by their name, which the catalog calls packagePath.
// Bundled platform/add-on skills (scope === 'system' | 'addon') are enabled whenever
// the agent can reach them and cannot be toggled off per-agent.
const enabledNames = computed(() => new Set((agent.value?.spec.skills || []).map(item => item.name)))
const isEnabled = (skill: AgentSkill) => skill.scope === 'workspace' ? enabledNames.value.has(skill.packagePath) : Boolean(skill.enabled)
const enabledCount = computed(() => catalogHasSnapshot.value
  ? catalog.value.skills.filter(isEnabled).length + missingSkillNames.value.length + unverifiedEnabledNames.value.length
  : enabledNames.value.size)
const missingSkillNames = computed(() => catalogHasSnapshot.value && !catalogIncomplete.value
  ? [...enabledNames.value].filter(name => !catalog.value.skills.some(skill => skill.scope === 'workspace' && skill.packagePath === name))
  : [])
const unverifiedEnabledNames = computed(() => catalogIncomplete.value
  ? [...enabledNames.value].filter(name => !catalog.value.skills.some(skill => skill.scope === 'workspace' && skill.packagePath === name))
  : [])
const availableSkills = computed(() => catalog.value.skills.filter(skill => !isEnabled(skill)))
const filteredSkills = computed(() => {
  const listed = [...catalog.value.skills]
    .filter(skill => view.value === 'enabled' ? isEnabled(skill) : !isEnabled(skill))
    .sort((left, right) => left.name.localeCompare(right.name) || left.id.localeCompare(right.id))
  const matched = new Set(filterAssistantSkills(listed, query.value).map(skill => skill.id))
  return listed.filter(skill => matched.has(skill.id))
})
const matchesQuery = (name: string) => !query.value.trim() || name.toLocaleLowerCase().includes(query.value.trim().toLocaleLowerCase())
const filteredMissing = computed(() => view.value === 'enabled' ? missingSkillNames.value.filter(matchesQuery) : [])
const filteredUnverified = computed(() => view.value === 'enabled' ? unverifiedEnabledNames.value.filter(matchesQuery) : [])
const catalogWarningMessage = 'Catalog needs attention. Returned skills remain usable, but the list may be incomplete. Review the warning details below.'

async function load(): Promise<void> {
  if (loading.value) return
  const serial = ++requestSerial
  const name = props.name
  const api = props.api
  const authority = captureAuthority()
  loading.value = true
  try {
    const result = await api.skillCatalog(name)
    if (serial !== requestSerial || props.name !== name || props.api !== api || !authorityIsCurrent(authority)) return
    catalog.value = result
    catalogHasSnapshot.value = true
    error.value = ''
  } catch (reason) {
    if (serial === requestSerial && props.name === name && props.api === api && authorityIsCurrent(authority)) {
      error.value = (reason as Error).message
    }
  } finally {
    if (serial === requestSerial) loading.value = false
  }
}

async function updateEnabled(skillName: string, label: string, enabled: boolean): Promise<void> {
  const current = agent.value
  if (busySkill.value || loading.value || !current) return
  const authority = captureAuthority()
  const name = props.name
  const operationSerial = ++mutationSerial
  const ownsPane = () => authorityIsCurrent(authority) && props.name === name
  const names = (current.spec.skills || []).map(item => item.name).filter(item => item !== skillName)
  if (enabled) names.push(skillName)
  busySkill.value = skillName
  saveStatus.value = 'pending'
  saveError.value = ''
  try {
    const updated = await mutate(authority.store, {
      run: () => authority.api.patchAgent(name, { spec: { skills: names.length ? names.map(item => ({ name: item })) : null } }),
      failure: 'Could not update agent skills',
      reload: ['agents'],
      awaitReload: true,
      onFailure: reason => {
        if (!props.active || !ownsPane()) return false
        saveError.value = `Could not ${enabled ? 'enable' : 'disable'} “${label}”. ${(reason as Error).message}`
        saveStatus.value = 'error'
        return true
      },
    })
    if (!updated || !authorityIsCurrent(authority)) return
    if (props.active && ownsPane()) saveStatus.value = 'saved'
    else toast('ok', `${enabled ? 'Enabled' : 'Disabled'} “${label}” for this agent.`)
    if (ownsPane()) await load()
  } finally {
    if (operationSerial === mutationSerial && busySkill.value === skillName) {
      busySkill.value = ''
      if (saveStatus.value === 'pending') saveStatus.value = 'idle'
    }
  }
}

// ---- one skill's detail ------------------------------------------------------

const selected = ref<AgentSkill | null>(null)
const detail = ref<AgentSkillDetail | null>(null)
const detailLoading = ref(false)
const detailError = ref('')
const detailHeading = ref<HTMLElement | null>(null)
let detailSerial = 0
let handledRequestedSkillNonce = 0

function findRequestedSkill(requestedID: string, skills: readonly AgentSkill[]): AgentSkill | undefined {
  const exact = skills.find(skill => skill.id === requestedID || skill.packagePath === requestedID || skill.name === requestedID)
  if (exact) return exact
  const colon = requestedID.indexOf(':')
  if (colon < 0) return undefined
  const bare = requestedID.slice(colon + 1)
  return skills.find(skill => skill.packagePath === bare || skill.name === bare)
}

async function loadDetail(skill: AgentSkill): Promise<void> {
  const serial = ++detailSerial
  const api = props.api
  const name = props.name
  const authority = captureAuthority()
  detailLoading.value = true
  try {
    const result = await api.skillDetail(name, skill.id)
    if (serial !== detailSerial || !authorityIsCurrent(authority) || props.api !== api || selected.value?.id !== skill.id) return
    detail.value = result
    detailError.value = ''
  } catch (reason) {
    if (serial === detailSerial && authorityIsCurrent(authority) && props.api === api && selected.value?.id === skill.id) detailError.value = (reason as Error).message
  } finally {
    if (serial === detailSerial) detailLoading.value = false
  }
}

function openSkill(skill: AgentSkill): void {
  if (selected.value?.id !== skill.id) {
    detail.value = null
    detailError.value = ''
  }
  selected.value = skill
  void loadDetail(skill)
  void nextTick(() => detailHeading.value?.focus())
}

function closeSkill(): void {
  const id = selected.value?.id
  detailSerial += 1
  selected.value = null
  detail.value = null
  detailError.value = ''
  void nextTick(() => {
    if (id) document.querySelector<HTMLElement>(`[data-skill-open="${CSS.escape(id)}"]`)?.focus()
  })
}

watch([() => props.requestedSkill, catalogHasSnapshot, catalogIncomplete, () => catalog.value.skills] as const, ([req, ready, incomplete, skills]) => {
  if (!req?.id || req.nonce === handledRequestedSkillNonce || !ready) return
  const match = findRequestedSkill(req.id, skills)
  if (match) {
    handledRequestedSkillNonce = req.nonce
    emit('requested-skill-handled', req.nonce)
    openSkill(match)
    return
  }
  if (!incomplete) {
    handledRequestedSkillNonce = req.nonce
    emit('requested-skill-handled', req.nonce)
  }
}, { immediate: true })

watch([() => props.name, () => props.api], () => {
  requestSerial += 1
  mutationSerial += 1
  detailSerial += 1
  catalog.value = { skills: [], warnings: [] }
  catalogHasSnapshot.value = false
  loading.value = false
  error.value = ''
  busySkill.value = ''
  saveStatus.value = 'idle'
  saveError.value = ''
  selected.value = null
  detail.value = null
  void load()
}, { immediate: true })
</script>

<template>
  <AIWorkbenchPane title="Skills" description="Choose which skills this agent can load.">
    <template #actions>
      <button v-if="canBuildSkill" type="button" class="k-btn k-btn--ghost" @click="emit('build-skill')"><Sparkles :size="14" aria-hidden="true" /> Build skill</button>
      <a class="k-btn k-btn--ghost" :href="aiPageHref(api.ctx, 'skills')" @click="followAddonLink(api.ctx, 'ai', 'skills', $event)">Open library</a>
    </template>

    <div v-if="selected" ref="detailHeading" tabindex="-1" class="agents-skill-detail" role="region" aria-label="Skill details">
      <button type="button" class="k-btn k-btn--ghost k-back-action" @click="closeSkill"><ArrowLeft :size="14" aria-hidden="true" /> Skills</button>
      <ResourceSectionCard :title="selected.name" :description="selected.description">
        <template #actions>
          <StatusBadge v-if="selected.scope === 'system'" class="agents-badge" status="Built-in" tone="muted" />
          <StatusBadge v-else-if="selected.scope === 'addon'" class="agents-badge" status="Add-on" tone="muted" />
          <button
            v-else-if="selected.scope === 'workspace'"
            type="button"
            class="k-btn k-btn--ghost secondary"
            :disabled="Boolean(busySkill) || loading"
            :aria-busy="busySkill === selected.packagePath ? 'true' : undefined"
            @click="updateEnabled(selected.packagePath, selected.name, !isEnabled(selected))"
          >
            <Loader2 v-if="busySkill === selected.packagePath" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            {{ busySkill === selected.packagePath ? 'Saving…' : isEnabled(selected) ? 'Disable' : 'Enable' }}
          </button>
          <span v-else class="k-badge k-badge--muted k-badge--label">Bundled</span>
        </template>
        <p class="agents-hint agents-skill-detail__meta">
          <AISkillIcon :skill="selected" :size="15" />
          <span>{{ selected.scope === 'system' ? 'Built-in skill' : selected.scope === 'addon' ? 'Add-on skill' : selected.scope === 'workspace' ? 'Workspace skill' : 'Project skill' }}{{ selected.editable ? '' : ' · Read-only' }}</span>
          <template v-if="selected.packageName && selected.packageName !== selected.name">
            <span aria-hidden="true"> · </span>
            <code class="break-all" :title="selected.id">{{ selected.packageName || selected.packagePath }}</code>
          </template>
          <template v-else-if="selected.packagePath && selected.packagePath !== selected.name">
            <span aria-hidden="true"> · </span>
            <code class="break-all" :title="selected.id">{{ selected.packagePath }}</code>
          </template>
          <template v-if="selected.version"> · version {{ selected.version }}</template>
        </p>
        <ConfigSaveFeedback action="skills" :status="saveStatus" :error="saveError" />
        <InlineNotification
          v-if="detailError"
          :tone="detail ? 'warning' : 'error'"
          :message="detail ? `Could not refresh this skill detail. Showing the last loaded details. ${detailError}` : `Could not load skill detail. ${detailError}`"
          action-label="Retry"
          action-busy-label="Retrying detail…"
          :action-busy="detailLoading"
          @action="selected && loadDetail(selected)"
        />
        <LoadingSkeleton v-if="detailLoading && !detail" label="Loading skill…" compact />
        <template v-else-if="detail">
          <div>
            <h4 class="agents-skill-detail__heading">Instructions</h4>
            <pre class="agents-skill-detail__pre">{{ detail.instructions }}</pre>
          </div>
          <div v-if="detail.resources?.length">
            <h4 class="agents-skill-detail__heading">Supporting files</h4>
            <details v-for="resource in detail.resources" :key="resource.path" class="agents-skill-detail__resource">
              <summary><code>{{ resource.path }}</code> <span class="muted">· {{ resource.size }} bytes</span></summary>
              <pre class="agents-skill-detail__pre agents-skill-detail__pre--file">{{ resource.content }}</pre>
            </details>
          </div>
        </template>
      </ResourceSectionCard>
    </div>

    <div v-else class="agents-skill-activation">
      <Tabs :tabs="[{ id: 'enabled', label: 'Enabled', count: enabledCount }, { id: 'available', label: 'Available', count: catalogHasSnapshot && !catalogIncomplete ? availableSkills.length : undefined }]" :active="view" aria-label="Agent skill lists" @select="view = $event as 'enabled' | 'available'" />
      <div class="agents-skill-activation__toolbar">
        <label class="k-ai-search k-ai-search--clearable agents-skill-activation__search">
          <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
          <input ref="searchInput" v-model="query" type="search" class="k-input k-ai-search__input" placeholder="Search skills" :aria-label="`Search skills for ${name}`" />
          <button v-if="query" type="button" class="k-ai-search__clear" aria-label="Clear skill search" @click="clearSearch"><X :stroke-width="1.75" aria-hidden="true" /></button>
        </label>
        <button v-if="view === 'enabled'" type="button" class="k-btn k-btn--primary" @click="addSkills">Add skills</button>
      </div>
      <p class="agents-hint">Changes save automatically. The agent loads an enabled skill when a turn needs it.</p>
      <ConfigSaveFeedback action="skills" :status="saveStatus" :error="saveError" />
      <div v-if="error" ref="errorNotice" class="mb-3">
        <InlineNotification
          :tone="catalogHasSnapshot ? 'warning' : 'error'"
          :message="catalogHasSnapshot ? `Could not refresh skills for ${name}. Showing the last loaded catalog. ${error}` : `Could not load skills for ${name}. ${error}`"
          action-label="Retry"
          action-busy-label="Retrying skills…"
          :action-busy="loading"
          @action="load"
        />
      </div>
      <div v-if="catalogIncomplete" class="mb-3">
        <InlineNotification
          tone="warning"
          :message="catalogWarningMessage"
          :action-label="error ? '' : 'Retry'"
          action-busy-label="Retrying skills…"
          :action-busy="loading"
          @action="load"
        />
      </div>
      <LoadingSkeleton v-if="loading && !catalogHasSnapshot" label="Loading skills…" />
      <p v-else-if="loading && catalogHasSnapshot" class="k-ai-sr-only" role="status" aria-live="polite">Refreshing skills…</p>
      <template v-if="catalogHasSnapshot && (filteredSkills.length || filteredMissing.length || filteredUnverified.length)">
        <ul v-if="filteredUnverified.length || filteredMissing.length" class="agents-skill-activation__list" role="list" :aria-label="view === 'enabled' ? 'Enabled skill notices' : 'Available skill notices'">
          <li v-for="id in filteredUnverified" :key="`unverified:${id}`" class="agents-skill-activation__row">
            <div class="agents-skill-activation__summary">
              <div class="agents-skill-activation__name">
                <TriangleAlert :size="14" class="agents-warn-icon" aria-hidden="true" />
                <strong>Not listed in this catalog</strong>
                <StatusBadge class="agents-badge" status="Enabled" tone="muted" />
              </div>
              <p>This enabled reference could not be verified because the catalog returned warnings. Retry before removing it.</p>
              <code>{{ id }}</code>
            </div>
          </li>
          <li v-for="id in filteredMissing" :key="`missing:${id}`" class="agents-skill-activation__row">
            <div class="agents-skill-activation__summary">
              <div class="agents-skill-activation__name">
                <TriangleAlert :size="14" class="agents-warn-icon" aria-hidden="true" />
                <strong>Unavailable skill</strong>
                <StatusBadge class="agents-badge" status="Enabled" tone="muted" />
              </div>
              <p>This enabled reference is missing from the current catalog. Remove it or restore the skill.</p>
              <code>{{ id }}</code>
            </div>
            <button type="button" class="k-btn k-btn--ghost agents-skill-activation__action" :disabled="Boolean(busySkill) || loading" :aria-busy="busySkill === id ? 'true' : undefined" @click="updateEnabled(id, id, false)">
              <Loader2 v-if="busySkill === id" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              {{ busySkill === id ? 'Saving…' : 'Remove' }}
            </button>
          </li>
        </ul>
        <AISkillCatalogList
          v-if="filteredSkills.length"
          :skills="filteredSkills"
          :searchable="false"
          :show-header="false"
          :show-status="false"
          :busy="Boolean(busySkill) || loading"
          variant="workbench"
          @select="openSkill($event as AgentSkill)"
        >
          <template #item-icon="{ skill }">
            <AISkillIcon :skill="skill" :size="16" class="agents-skill-activation__icon" />
          </template>
          <template #item-meta="{ skill }">
            <span v-if="skill.packagePath && skill.packagePath !== skill.name"><code>{{ skill.packagePath }}</code></span>
            <span v-if="skill.scope !== 'system' && skill.scope !== 'addon'" class="k-badge k-badge--muted k-badge--label agents-badge">{{ skill.scope }}</span>
            <span v-if="skill.scope !== 'system' && skill.scope !== 'addon' && !skill.editable" class="k-badge k-badge--muted k-badge--label agents-badge">Read-only</span>
          </template>
          <template #row-after="{ skill }">
            <StatusBadge v-if="skill.scope === 'system'" class="agents-badge agents-skill-activation__action" status="Built-in" tone="muted" />
            <StatusBadge v-else-if="skill.scope === 'addon'" class="agents-badge agents-skill-activation__action" status="Add-on" tone="muted" />
            <button
              v-else-if="skill.scope === 'workspace'"
              type="button"
              class="k-btn k-btn--ghost agents-skill-activation__action"
              :disabled="Boolean(busySkill) || loading"
              :aria-label="`${isEnabled(skill as AgentSkill) ? 'Disable' : 'Enable'} ${skill.name} for ${name}`"
              :aria-busy="busySkill === skill.packagePath ? 'true' : undefined"
              @click="updateEnabled(skill.packagePath || skill.id, skill.name, !isEnabled(skill as AgentSkill))"
            >
              <Loader2 v-if="busySkill === skill.packagePath" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              {{ busySkill === skill.packagePath ? 'Saving…' : isEnabled(skill as AgentSkill) ? 'Disable' : 'Enable' }}
            </button>
            <span v-else class="k-badge k-badge--muted k-badge--label agents-badge agents-skill-activation__action">Bundled</span>
          </template>
        </AISkillCatalogList>
      </template>
      <p v-else-if="error && !catalogHasSnapshot" class="agents-hint" role="status">Skill availability is unknown until this catalog can be loaded.</p>
      <p v-else-if="catalogHasSnapshot && query.trim()" class="agents-hint" role="status">No skills match this search.</p>
      <div v-else-if="catalogHasSnapshot" class="agents-state agents-state-empty" role="status">
        <p>{{ view === 'enabled' ? 'No skills are enabled for this agent.' : 'No additional skills are available.' }}</p>
        <p>{{ view === 'enabled' ? 'Add skills to make them available to the agent.' : 'Create or import reusable skills in the AI add-on’s Skills library.' }}</p>
      </div>
      <p v-for="warning in catalog.warnings || []" :key="warning" class="agents-hint" role="status">{{ warning }}</p>
    </div>
  </AIWorkbenchPane>
</template>

<style scoped>
.agents-skill-detail:focus { outline: none; }
.agents-skill-detail { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.agents-skill-detail__heading { margin: 0 0 8px; font-size: 13px; font-weight: 600; }
.agents-skill-detail__pre { max-height: 50vh; overflow: auto; margin: 0; padding: 12px; border-radius: 6px; background: var(--color-surface-overlay, var(--color-surface-raised)); color: var(--color-text-secondary); font-size: 12px; line-height: 1.5; white-space: pre-wrap; overflow-wrap: anywhere; }
.agents-skill-detail__pre--file { max-height: 16rem; margin-top: 8px; }
.agents-skill-detail__resource { padding-block: 8px; border-bottom: 1px solid var(--color-border-subtle); }
.agents-skill-detail__resource:last-child { border-bottom: 0; }
.agents-skill-detail__resource summary { cursor: pointer; font-size: 12px; overflow-wrap: anywhere; }
.agents-skill-activation__open { padding: 0; border: 0; background: none; text-align: left; cursor: pointer; }
.agents-skill-activation__icon { flex: none; }
.agents-skill-detail__meta { display: inline-flex; flex-wrap: wrap; align-items: center; gap: 6px; }
</style>
