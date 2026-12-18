<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ExternalLink, Loader2, Search, TriangleAlert, X } from 'lucide-vue-next'
import AISkillIcon from '@portal/agentkit/AISkillIcon.vue'
import { filterAssistantSkills } from '@portal/agentkit/composerSkillsSearch'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { aiPageHref, followAddonLink, type ApiClient } from '../api'
import ConfigSaveFeedback, { type ConfigSaveStatus } from '../components/ConfigSaveFeedback.vue'
import { mutate } from '../mutate'
import type { AppStore } from '../store'
import type { AgentSkill, AgentSkillCatalog, AgentSkillDetail } from '../types'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  active?: boolean
  requestedSkill?: { id: string; nonce: number } | null
}>(), { active: true, requestedSkill: null })
const emit = defineEmits<{ 'requested-skill-handled': [nonce: number] }>()

type SkillConsoleRow =
  | { rowKey: string; kind: 'unverified'; id: string; skill?: undefined }
  | { rowKey: string; kind: 'missing'; id: string; skill?: undefined }
  | { rowKey: string; kind: 'skill'; id: string; skill: AgentSkill }

const skillColumns = [
  { key: 'skill', label: 'Skill', primary: true },
  { key: 'scope', label: 'Scope' },
  { key: 'description', label: 'Description' },
  { key: 'status', label: 'Status', align: 'end' as const },
]

const domID = useAgentDOMID()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

const catalog = ref<AgentSkillCatalog>({ skills: [], warnings: [] })
const query = ref('')
const filterMode = ref<'all' | 'enabled' | 'available'>('all')
const searchInput = ref<HTMLInputElement | null>(null)
const loading = ref(false)
const catalogHasSnapshot = ref(false)
const catalogIncomplete = computed(() => catalogHasSnapshot.value && Boolean(catalog.value.warnings?.length))
const error = ref('')
const busySkill = ref('')
const saveStatus = ref<ConfigSaveStatus>('idle')
const saveError = ref('')
let requestSerial = 0
let mutationSerial = 0

function clearSearch(): void {
  query.value = ''
  searchInput.value?.focus()
}

const agent = computed(() => { revision.value; return props.store.agent(props.name) })
const enabledNames = computed(() => new Set((agent.value?.spec.skills || []).map(item => item.name)))
const isEnabled = (skill: AgentSkill) => skill.scope === 'workspace' ? enabledNames.value.has(skill.packagePath) : Boolean(skill.enabled)
const missingSkillNames = computed(() => catalogHasSnapshot.value && !catalogIncomplete.value
  ? [...enabledNames.value].filter(name => !catalog.value.skills.some(skill => skill.scope === 'workspace' && skill.packagePath === name))
  : [])
const unverifiedEnabledNames = computed(() => catalogIncomplete.value
  ? [...enabledNames.value].filter(name => !catalog.value.skills.some(skill => skill.scope === 'workspace' && skill.packagePath === name))
  : [])
const enabledCount = computed(() => catalogHasSnapshot.value
  ? catalog.value.skills.filter(isEnabled).length + missingSkillNames.value.length + unverifiedEnabledNames.value.length
  : enabledNames.value.size)
const availableSkills = computed(() => catalog.value.skills.filter(skill => !isEnabled(skill)))
const totalCount = computed(() => catalog.value.skills.length + missingSkillNames.value.length + unverifiedEnabledNames.value.length)

const filteredSkills = computed(() => {
  const listed = [...catalog.value.skills]
    .filter(skill => {
      if (filterMode.value === 'enabled') return isEnabled(skill)
      if (filterMode.value === 'available') return !isEnabled(skill)
      return true
    })
    .sort((left, right) => left.name.localeCompare(right.name) || left.id.localeCompare(right.id))
  const matched = new Set(filterAssistantSkills(listed, query.value).map(skill => skill.id))
  return listed.filter(skill => matched.has(skill.id))
})
const matchesQuery = (name: string) => !query.value.trim() || name.toLocaleLowerCase().includes(query.value.trim().toLocaleLowerCase())
const filteredMissing = computed(() => filterMode.value !== 'available' ? missingSkillNames.value.filter(matchesQuery) : [])
const filteredUnverified = computed(() => filterMode.value !== 'available' ? unverifiedEnabledNames.value.filter(matchesQuery) : [])
const catalogWarningMessage = 'Catalog needs attention. Returned skills remain usable, but the list may be incomplete. Review the warning details below.'

async function load(options?: { fresh?: boolean }): Promise<void> {
  if (loading.value) return
  const serial = ++requestSerial
  const name = props.name
  const api = props.api
  const authority = captureAuthority()
  loading.value = true
  try {
    const result = await api.skillCatalog(name, options?.fresh ? { fresh: true } : undefined)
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

// ---- skill inspector dialog -------------------------------------------------

const selected = ref<AgentSkill | null>(null)
const detail = ref<AgentSkillDetail | null>(null)
const detailLoading = ref(false)
const detailError = ref('')
const modalCard = ref<HTMLElement | null>(null)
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
    if (serial === detailSerial && authorityIsCurrent(authority) && props.api === api && selected.value?.id === skill.id) {
      detailError.value = (reason as Error).message
    }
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
  void nextTick(() => modalCard.value?.focus())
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

function onWindowKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && selected.value) {
    event.preventDefault()
    closeSkill()
  }
}

onMounted(() => window.addEventListener('keydown', onWindowKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onWindowKeydown))

watch(() => props.active, active => {
  if (!active && selected.value) closeSkill()
})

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
  <ResourceSectionCard
    eyebrow="Capabilities"
    title="Agent skills"
    description="Choose which skills this agent can load on demand. Changes save automatically."
  >
    <template #actions>
      <a
        class="k-btn k-btn--ghost"
        :href="aiPageHref(api.ctx, 'skills')"
        @click="followAddonLink(api.ctx, 'ai', 'skills', $event)"
      >
        Open library <ExternalLink :size="14" aria-hidden="true" />
      </a>
    </template>

    <div class="agents-console-toolbar">
      <label class="k-ai-search k-ai-search--clearable">
        <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
        <input
          ref="searchInput"
          v-model="query"
          type="search"
          class="k-input k-ai-search__input"
          placeholder="Search skills"
          :aria-label="`Search skills for ${name}`"
        />
        <button
          v-if="query"
          type="button"
          class="k-ai-search__clear"
          aria-label="Clear skill search"
          @click="clearSearch"
        >
          <X :stroke-width="1.75" aria-hidden="true" />
        </button>
      </label>

      <div class="agents-console-segmented" role="group" aria-label="Filter skills by state">
        <button
          type="button"
          class="agents-console-segmented__btn"
          :class="{ 'is-active': filterMode === 'all' }"
          :aria-pressed="filterMode === 'all'"
          @click="filterMode = 'all'"
        >
          All{{ catalogHasSnapshot ? ` (${totalCount})` : ` (${enabledCount})` }}
        </button>
        <button
          type="button"
          class="agents-console-segmented__btn"
          :class="{ 'is-active': filterMode === 'enabled' }"
          :aria-pressed="filterMode === 'enabled'"
          @click="filterMode = 'enabled'"
        >
          Enabled ({{ enabledCount }})
        </button>
        <button
          type="button"
          class="agents-console-segmented__btn"
          :class="{ 'is-active': filterMode === 'available' }"
          :aria-pressed="filterMode === 'available'"
          @click="filterMode = 'available'"
        >
          Available{{ catalogHasSnapshot && !catalogIncomplete ? ` (${availableSkills.length})` : '' }}
        </button>
      </div>
    </div>

    <ConfigSaveFeedback action="skills" :status="saveStatus" :error="saveError" />

    <InlineNotification
      v-if="error"
      :tone="catalogHasSnapshot ? 'warning' : 'error'"
      :message="catalogHasSnapshot ? `Could not refresh skills for ${name}. Showing the last loaded catalog. ${error}` : `Could not load skills for ${name}. ${error}`"
      action-label="Retry"
      action-busy-label="Retrying skills…"
      :action-busy="loading"
      @action="load({ fresh: true })"
    />

    <InlineNotification
      v-if="catalogIncomplete"
      tone="warning"
      :message="catalogWarningMessage"
      :action-label="error ? '' : 'Retry'"
      action-busy-label="Retrying skills…"
      :action-busy="loading"
      @action="load({ fresh: true })"
    />

    <LoadingSkeleton v-if="loading && !catalogHasSnapshot" label="Loading skills…" />
    <p v-else-if="loading && catalogHasSnapshot" class="sr-only" role="status" aria-live="polite">Refreshing skills…</p>

    <ResourceTable
      v-if="catalogHasSnapshot && (filteredSkills.length || filteredMissing.length || filteredUnverified.length)"
      class="agents-console-table"
      variant="simple"
      appearance="workbench"
      :loaded="true"
      :interactive="false"
      aria-label="Agent skills"
      row-key="rowKey"
      :columns="skillColumns"
      :rows="[
        ...filteredUnverified.map((id): SkillConsoleRow => ({ rowKey: `unverified:${id}`, kind: 'unverified', id })),
        ...filteredMissing.map((id): SkillConsoleRow => ({ rowKey: `missing:${id}`, kind: 'missing', id })),
        ...filteredSkills.map((skill): SkillConsoleRow => ({ rowKey: `skill:${skill.id}`, kind: 'skill', id: skill.id, skill })),
      ]"
    >
      <template #skill="{ row }">
        <div v-if="(row as SkillConsoleRow).kind !== 'skill'" class="agents-console-table__primary">
          <span class="agents-skill-activation__name">
            <TriangleAlert :size="14" class="agents-warn-icon" aria-hidden="true" />
            <span>{{ (row as SkillConsoleRow).kind === 'unverified' ? 'Not listed in this catalog' : 'Unavailable skill' }}</span>
          </span>
          <div><code>{{ row.id }}</code></div>
        </div>
        <div v-else class="agents-console-table__primary">
          <span class="agents-console-table__skill">
            <AISkillIcon :skill="(row as SkillConsoleRow).skill!" :size="16" class="agents-skill-activation__icon" />
            <button
              type="button"
              class="k-dashboard-action agents-console-table__skill-btn"
              :data-skill-open="(row as SkillConsoleRow).skill!.id"
              :aria-label="`View ${(row as SkillConsoleRow).skill!.name}`"
              @click="openSkill((row as SkillConsoleRow).skill!)"
            >
              {{ (row as SkillConsoleRow).skill!.name }}
            </button>
          </span>
          <div v-if="(row as SkillConsoleRow).skill!.packagePath && (row as SkillConsoleRow).skill!.packagePath !== (row as SkillConsoleRow).skill!.name">
            <code>{{ (row as SkillConsoleRow).skill!.packagePath }}</code>
          </div>
        </div>
      </template>
      <template #scope="{ row }">
        <StatusBadge v-if="(row as SkillConsoleRow).kind !== 'skill'" status="Enabled" tone="muted" />
        <template v-else>
          <span class="k-badge k-badge--muted k-badge--label">{{ (row as SkillConsoleRow).skill!.scope }}</span>
          <span v-if="(row as SkillConsoleRow).skill!.scope !== 'system' && (row as SkillConsoleRow).skill!.scope !== 'addon' && !(row as SkillConsoleRow).skill!.editable" class="k-badge k-badge--muted k-badge--label">Read-only</span>
        </template>
      </template>
      <template #description="{ row }">
        <span v-if="(row as SkillConsoleRow).kind === 'unverified'" class="agents-console-table__wrap">This enabled reference could not be verified because the catalog returned warnings. Retry before removing it.</span>
        <span v-else-if="(row as SkillConsoleRow).kind === 'missing'" class="agents-console-table__wrap">This enabled reference is missing from the current catalog. Remove it or restore the skill.</span>
        <span v-else class="agents-console-table__wrap">{{ (row as SkillConsoleRow).skill!.description || 'No description provided.' }}</span>
      </template>
      <template #status="{ row }">
        <div class="agents-console-table-actions">
          <template v-if="(row as SkillConsoleRow).kind === 'missing'">
            <button
              type="button"
              class="k-btn k-btn--ghost k-btn--sm"
              :disabled="Boolean(busySkill) || loading"
              :aria-busy="busySkill === String(row.id) ? 'true' : undefined"
              @click="updateEnabled(String(row.id), String(row.id), false)"
            >
              <Loader2 v-if="busySkill === String(row.id)" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              {{ busySkill === String(row.id) ? 'Saving…' : 'Remove' }}
            </button>
          </template>
          <template v-else-if="(row as SkillConsoleRow).kind === 'skill'">
            <StatusBadge v-if="(row as SkillConsoleRow).skill!.scope === 'system'" status="Built-in" tone="muted" />
            <StatusBadge v-else-if="(row as SkillConsoleRow).skill!.scope === 'addon'" status="Add-on" tone="muted" />
            <button
              v-else-if="(row as SkillConsoleRow).skill!.scope === 'workspace'"
              type="button"
              class="k-btn k-btn--sm"
              :class="isEnabled((row as SkillConsoleRow).skill!) ? 'k-btn--ghost' : 'k-btn--primary'"
              :disabled="Boolean(busySkill) || loading"
              :aria-label="`${isEnabled((row as SkillConsoleRow).skill!) ? 'Disable' : 'Enable'} ${(row as SkillConsoleRow).skill!.name} for ${name}`"
              :aria-busy="busySkill === (row as SkillConsoleRow).skill!.packagePath ? 'true' : undefined"
              @click="updateEnabled((row as SkillConsoleRow).skill!.packagePath, (row as SkillConsoleRow).skill!.name, !isEnabled((row as SkillConsoleRow).skill!))"
            >
              <Loader2 v-if="busySkill === (row as SkillConsoleRow).skill!.packagePath" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              {{ busySkill === (row as SkillConsoleRow).skill!.packagePath ? 'Saving…' : isEnabled((row as SkillConsoleRow).skill!) ? 'Disable' : 'Enable' }}
            </button>
            <span v-else class="k-badge k-badge--muted k-badge--label">Bundled</span>
          </template>
        </div>
      </template>
    </ResourceTable>
    <p v-else-if="error && !catalogHasSnapshot" class="agents-hint" role="status">Skill availability is unknown until this catalog can be loaded.</p>
    <p v-else-if="catalogHasSnapshot && query.trim()" class="agents-hint" role="status">No skills match this search.</p>
    <div v-else-if="catalogHasSnapshot" class="agents-state agents-state-empty" role="status">
      <p>{{ filterMode === 'enabled' ? 'No skills are enabled for this agent.' : filterMode === 'available' ? 'No additional skills are available.' : 'No skills found in this workspace.' }}</p>
      <p>{{ filterMode === 'enabled' ? 'Switch to Available to enable workspace skills for this agent.' : 'Create or import reusable skills in the AI add-on’s Skills library.' }}</p>
    </div>
    <p v-for="warning in catalog.warnings || []" :key="warning" class="agents-hint" role="status">{{ warning }}</p>

    <Teleport to="body">
      <div
        v-if="selected && active"
        class="agents-console-modal-backdrop"
        @click.self="closeSkill"
      >
        <div
          ref="modalCard"
          class="agents-console-modal k-card"
          role="dialog"
          aria-modal="true"
          :aria-labelledby="domID('skill-modal-title')"
          tabindex="-1"
        >
          <header class="agents-console-modal__header">
            <div class="agents-console-modal__heading">
              <div class="agents-skill-activation__name">
                <AISkillIcon :skill="selected" :size="16" />
                <h3 :id="domID('skill-modal-title')">{{ selected.name }}</h3>
                <StatusBadge v-if="selected.scope === 'system'" status="Built-in" tone="muted" />
                <StatusBadge v-else-if="selected.scope === 'addon'" status="Add-on" tone="muted" />
                <span v-else class="k-badge k-badge--muted k-badge--label">{{ selected.scope }}</span>
              </div>
              <p v-if="selected.description" class="agents-console-modal__desc">{{ selected.description }}</p>
            </div>
            <div class="agents-console-modal__actions">
              <button
                v-if="selected.scope === 'workspace'"
                type="button"
                class="k-btn k-btn--sm"
                :class="isEnabled(selected) ? 'k-btn--ghost' : 'k-btn--primary'"
                :disabled="Boolean(busySkill) || loading"
                :aria-busy="busySkill === selected.packagePath ? 'true' : undefined"
                @click="updateEnabled(selected.packagePath, selected.name, !isEnabled(selected))"
              >
                <Loader2 v-if="busySkill === selected.packagePath" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
                {{ busySkill === selected.packagePath ? 'Saving…' : isEnabled(selected) ? 'Disable' : 'Enable' }}
              </button>
              <button type="button" class="k-icon-action" aria-label="Close skill details" @click="closeSkill">
                <X :size="16" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
          </header>

          <div class="agents-console-modal__body">
            <p class="agents-console-modal__meta">
              <span>{{ selected.scope === 'system' ? 'Built-in skill' : selected.scope === 'addon' ? 'Add-on skill' : selected.scope === 'workspace' ? 'Workspace skill' : 'Project skill' }}{{ selected.editable ? '' : ' · Read-only' }}</span>
              <template v-if="selected.packagePath && selected.packagePath !== selected.name">
                · <code class="break-all">{{ selected.packagePath }}</code>
              </template>
              <template v-if="selected.version"> · version {{ selected.version }}</template>
            </p>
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
                  <summary><code>{{ resource.path }}</code> <span class="agents-console-modal__muted">· {{ resource.size }} bytes</span></summary>
                  <pre class="agents-skill-detail__pre agents-skill-detail__pre--file">{{ resource.content }}</pre>
                </details>
              </div>
            </template>
          </div>
        </div>
      </div>
    </Teleport>
  </ResourceSectionCard>
</template>

<style scoped>
.agents-skill-activation__open { padding: 0; border: 0; background: none; text-align: left; cursor: pointer; }
.agents-skill-activation__icon { flex: none; }
.agents-skill-activation__name { display: inline-flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.agents-skill-detail__heading { margin: 0 0 8px; font-size: 13px; font-weight: 600; }
.agents-skill-detail__pre { max-height: 50vh; overflow: auto; margin: 0; padding: 12px; border-radius: 6px; background: var(--color-surface-overlay, var(--color-surface-raised)); color: var(--color-text-secondary); font-size: 12px; line-height: 1.5; white-space: pre-wrap; overflow-wrap: anywhere; }
.agents-skill-detail__pre--file { max-height: 16rem; margin-top: 8px; }
.agents-skill-detail__resource { padding-block: 8px; border-bottom: 1px solid var(--color-border-subtle); }
.agents-skill-detail__resource:last-child { border-bottom: 0; }
.agents-skill-detail__resource summary { cursor: pointer; font-size: 12px; overflow-wrap: anywhere; }
</style>
