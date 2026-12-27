<!-- The workspace's skill library: every skill agents and apps here can find,
     of the three sources (the platform's, the bound add-ons', the
     workspace's own), in one catalog the hub's MCP service answers. Each can
     be turned on or off for the workspace (SkillSettings/default); the
     platform's and the add-ons' are read-only; the workspace's own are
     created, edited (the SKILL.md with its tags and supporting files),
     imported and exported here, as v1's SkillsLibrary.vue did. -->
<script setup lang="ts">
import AISkillCatalogList from '@portal/agentkit/AISkillCatalogList.vue'
import type { AgentKitSkill } from '@portal/agentkit/composer'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { isKubeConflict } from '@portal/portalkit/kube'
import { BookOpen, Download, FileUp, Loader2, Package, Pencil, Plus, Sparkles, Trash2, X } from 'lucide-vue-next'
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { api, errorMessage, isForbidden, trackEvent } from '../api'
import { addonHref } from '../links'
import { buildNewSkillDraft, customizeReadOnlySkillDraft, improveWorkspaceSkillDraft } from '../skill-assistant'
import { creditLine, formatBytes, parseTagInput, RECOMMENDED_TAGS, routeSkillID, skillRouteName, sourceLabel, userSkillID, userSkillName, MAX_SKILL_TAGS, type SkillDetail, type SkillSource, type SkillView } from '../skill-catalog'
import { createSkillDocument, parseSkillDocument, setSkillDocumentTags, skillPackageName, validateSkillResources } from '../skill-document'
import { importSkillFile, skillExport } from '../skill-io'
import type { Skill, SkillResource } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ mode: 'list' | 'create' | 'edit'; name?: string; assistantAvailable?: boolean }>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean]; 'ask-assistant': [draft: string] }>()

// The library is the catalog and, beside it, the workspace's own Skill
// objects: an object is what is edited, exported and deleted, and one whose
// SKILL.md does not parse is in no catalog, yet has to be shown to be fixed.
// A caller who may not list the objects still reads the catalog.
const skills = useRead(async () => {
  const [catalog, objects] = await Promise.all([
    api.skillCatalog(),
    api.listSkills().catch(e => { if (isForbidden(e)) return [] as Skill[]; throw e }),
  ])
  return { catalog, objects }
}, undefined, ['skills', 'skillsettings'])
const search = ref('')
const tagFilter = ref<string[]>([])
const sourceFilter = ref<SkillSource | ''>('')
const canToggle = ref(true)
const togglingID = ref('')
// switched is what this page turned on or off and the catalog has not caught
// up with yet: the write was accepted, so it is what the page shows.
const switched = ref<Record<string, boolean>>({})
const tagDraft = ref('')
const packageName = ref('')
const skillDocument = ref('')
const resources = ref<SkillResource[]>([])
const editSource = ref<Skill | null>(null)
const validationError = ref('')
const saveError = ref('')
const saving = ref(false)
const deleting = ref(false)
const importing = ref(false)
const deleteFailure = ref('')
const fileInput = ref<HTMLInputElement | null>(null)
const editorHeading = ref<HTMLElement | null>(null)
const locked = computed(() => saving.value || deleting.value || importing.value)

// Entry is a skill of the library. skill is the workspace's own object,
// when it is one of those and the caller may read them.
interface CatalogSkill extends SkillView { invalid?: string }
interface Entry extends CatalogSkill { skill?: Skill; body?: string }
const objects = computed(() => new Map((skills.value.value?.objects ?? []).map(skill => [skill.name, skill])))
const catalog = computed<Entry[]>(() => {
  const listed = skills.value.value?.catalog.skills ?? []
  const entries: Entry[] = listed.map(view => {
    const skill = view.source === 'user' ? objects.value.get(userSkillName(view.id)) : undefined
    const enabled = view.id in switched.value ? switched.value[view.id] : view.enabled
    if (!skill) return { ...view, enabled }
    try {
      return { ...view, enabled, skill, body: parseSkillDocument(skill.document).body }
    } catch {
      return { ...view, enabled, skill }
    }
  })
  const known = new Set(entries.map(entry => entry.id))
  for (const skill of objects.value.values()) {
    const id = userSkillID(skill.name)
    if (known.has(id)) continue
    const base = { id, source: 'user' as const, defaultEnabled: true, editable: true, files: skill.resources.map(resource => resource.name), skill }
    try {
      const parsed = parseSkillDocument(skill.document)
      entries.push({ ...base, name: parsed.name, description: parsed.description, tags: parsed.tags, enabled: true, body: parsed.body })
    } catch (e) {
      entries.push({ ...base, name: skill.name, description: 'This SKILL.md does not parse.', tags: [], enabled: false, invalid: (e as Error).message })
    }
  }
  return entries.sort((a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id))
})
const selectedID = computed(() => routeSkillID(props.name))
const selected = computed(() => catalog.value.find(item => item.id === selectedID.value) ?? null)
const firstRun = computed(() => skills.loaded.value && !catalog.value.length)
const warnings = computed(() => skills.value.value?.catalog.warnings ?? [])
const SKILL_SOURCES = [
  { id: '', label: 'All' },
  { id: 'platform', label: 'Platform' },
  { id: 'addon', label: 'Add-ons' },
  { id: 'user', label: 'Yours' },
]
const skillSources = computed(() => SKILL_SOURCES.filter(option => !option.id || catalog.value.some(skill => skill.source === option.id)))
const catalogItems = computed<AgentKitSkill[]>(() => catalog.value.map(entry => ({ ...entry, scope: sourceLabel(entry) })))
function entryForSkill(skill: AgentKitSkill): Entry | undefined {
  return catalog.value.find(item => item.id === skill.id)
}
function clearCatalogFilters() {
  search.value = ''
  tagFilter.value = []
  sourceFilter.value = ''
}
function switchTitleForSkill(skill: AgentKitSkill): string {
  if (!canToggle.value) return 'You may not change which skills this workspace uses.'
  return skill.enabled ? `Turn ${skill.name} off for this workspace` : `Turn ${skill.name} on for this workspace`
}

// The catalog catching up with a switch this page made ends the page's own
// account of it.
watch(() => skills.value.value?.catalog, current => {
  if (!current) return
  const next: Record<string, boolean> = {}
  for (const [id, enabled] of Object.entries(switched.value)) {
    const listed = current.skills.find(skill => skill.id === id)
    if (listed && listed.enabled !== enabled) next[id] = enabled
  }
  switched.value = next
})

onMounted(async () => { canToggle.value = await api.canSetSkillEnabled() })

// A skill with no object here (the platform's, an add-on's, or one of the
// workspace's the caller may not read as an object) is read from the catalog:
// its instructions and its files' names and sizes.
const detail = ref<SkillDetail | null>(null)
const detailError = ref('')
const detailLoading = ref(false)
let detailRead = 0
watch(() => [props.mode, selected.value?.id, selected.value?.skill ? '' : skills.value.value?.catalog.catalogDigest] as const, async ([mode, id]) => {
  const read = ++detailRead
  const current = selected.value
  if (mode !== 'list' || !id || !current || current.skill) {
    detail.value = null
    detailError.value = ''
    detailLoading.value = false
    return
  }
  if (detail.value?.id !== id) detail.value = null
  detailLoading.value = true
  try {
    const next = await api.skillDetail(id)
    if (read !== detailRead) return
    detail.value = next
    detailError.value = ''
  } catch (e) {
    if (read === detailRead) detailError.value = errorMessage(e)
  } finally {
    if (read === detailRead) detailLoading.value = false
  }
}, { immediate: true })

async function toggle(skill: CatalogSkill, enabled: boolean) {
  if (togglingID.value || !canToggle.value) return
  togglingID.value = skill.id
  try {
    await api.setSkillEnabled(skill, enabled)
    switched.value = { ...switched.value, [skill.id]: enabled }
    toast('info', enabled ? `“${skill.name}” is on for this workspace.` : `“${skill.name}” is off for this workspace.`)
    void skills.reload()
  } catch (e) {
    if (isForbidden(e)) {
      canToggle.value = false
      toast('error', 'You may not change which skills this workspace uses.')
    } else {
      toast('error', `Could not turn “${skill.name}” ${enabled ? 'on' : 'off'}: ${errorMessage(e)}`)
    }
  } finally {
    togglingID.value = ''
  }
}

function select(skill: CatalogSkill) {
  emit('navigate', `skills/${encodeURIComponent(skillRouteName(skill.id))}`)
}

// The tags of the SKILL.md being written, read from its frontmatter and
// written back to it: the document is the one place they are kept.
const draftTags = computed<{ ok: boolean; tags: string[] }>(() => {
  try {
    return { ok: true, tags: parseSkillDocument(skillDocument.value).tags }
  } catch {
    return { ok: false, tags: [] }
  }
})
const suggestedTags = computed(() => RECOMMENDED_TAGS.filter(tag => !draftTags.value.tags.includes(tag)))
function setTags(tags: string[]) {
  try {
    skillDocument.value = setSkillDocumentTags(skillDocument.value, tags)
    validationError.value = ''
  } catch (e) {
    validationError.value = (e as Error).message
  }
}
function addTags(text: string) {
  const { tags, invalid } = parseTagInput(text)
  if (invalid.length) {
    validationError.value = `“${invalid[0]}” is not a tag: use lowercase letters, digits and hyphens, at most 32 characters.`
    return
  }
  if (!tags.length) return
  const next = [...draftTags.value.tags, ...tags.filter(tag => !draftTags.value.tags.includes(tag))]
  if (next.length > MAX_SKILL_TAGS) {
    validationError.value = `A skill carries at most ${MAX_SKILL_TAGS} tags.`
    return
  }
  setTags(next)
  tagDraft.value = ''
}
function commitTagDraft() {
  if (tagDraft.value.trim()) addTags(tagDraft.value)
}
function tagKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' || event.key === ',') {
    event.preventDefault()
    commitTagDraft()
  } else if (event.key === 'Backspace' && !tagDraft.value && draftTags.value.tags.length) {
    setTags(draftTags.value.tags.slice(0, -1))
  }
}

function resetDraft() {
  editSource.value = null
  packageName.value = ''
  skillDocument.value = createSkillDocument('new-skill', 'Describe what this skill helps the agent do.', '')
  resources.value = []
  validationError.value = ''
  saveError.value = ''
  tagDraft.value = ''
}

// A pending import is kept across the navigation to the create page.
let imported: { packageName: string; document: string; resources: SkillResource[] } | null = null

watch(() => [props.mode, props.name, skills.loaded.value] as const, ([mode, name]) => {
  if (mode === 'create') {
    resetDraft()
    if (imported) {
      packageName.value = imported.packageName
      skillDocument.value = imported.document
      resources.value = imported.resources
      imported = null
    }
    void nextTick(() => editorHeading.value?.focus())
  } else if (mode === 'edit') {
    const skill = name ? objects.value.get(name) : undefined
    if (!skill || editSource.value?.name === skill.name) return
    editSource.value = skill
    packageName.value = skill.name
    skillDocument.value = skill.document
    resources.value = skill.resources.map(resource => ({ ...resource }))
    validationError.value = ''
    saveError.value = ''
    tagDraft.value = ''
  }
}, { immediate: true })
watch(() => props.name, () => { deleteFailure.value = '' })

function addResource() { resources.value = [...resources.value, { name: '', content: '' }] }
function updateResource(index: number, patch: Partial<SkillResource>) { resources.value = resources.value.map((resource, row) => row === index ? { ...resource, ...patch } : resource) }
function removeResource(index: number) { resources.value = resources.value.filter((_, row) => row !== index) }

function validateEditor(): { name: string; resources: SkillResource[] } | null {
  validationError.value = ''
  commitTagDraft()
  if (validationError.value) return null
  try {
    const parsed = parseSkillDocument(skillDocument.value)
    const clean = validateSkillResources(skillDocument.value, resources.value)
    const next = props.mode === 'edit' ? packageName.value.trim() : packageName.value.trim() || skillPackageName(parsed.name)
    if (!/^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/u.test(next) || next.length > 63) throw new Error('Package name must be a lowercase DNS label.')
    packageName.value = next
    return { name: parsed.name, resources: clean }
  } catch (e) {
    validationError.value = (e as Error).message
    return null
  }
}

const editConflictMessage = 'This skill changed since you opened it. Copy your draft before reopening the skill to review the latest version.'

async function save() {
  if (locked.value) return
  const value = validateEditor()
  if (!value) return
  saving.value = true
  saveError.value = ''
  try {
    if (props.mode === 'create') {
      await api.createSkill(packageName.value, skillDocument.value, value.resources)
      trackEvent('skill_created', { source: 'manual' })
    } else if (editSource.value) await api.updateSkill(editSource.value, skillDocument.value, value.resources)
    toast('info', props.mode === 'create' ? `Created workspace skill “${value.name}”.` : `Saved workspace skill “${value.name}”.`)
    const saved = packageName.value
    editSource.value = null
    await skills.reload()
    emit('navigate', `skills/${encodeURIComponent(saved)}`, true)
  } catch (e) {
    saveError.value = props.mode === 'edit' && isKubeConflict(e) ? editConflictMessage : errorMessage(e)
  } finally {
    saving.value = false
  }
}

function leaveEditor() {
  if (locked.value) return
  emit('navigate', props.mode === 'edit' && props.name ? `skills/${encodeURIComponent(props.name)}` : 'skills', true)
}

async function removeSkill(item: Entry) {
  if (!item.skill) return
  const ok = await confirmDialog({ title: `Delete “${item.name}”?`, message: 'This removes the workspace skill for every agent and app in this workspace. Those that use it will no longer be able to.', danger: true, confirmLabel: 'Delete skill' })
  if (!ok) return
  deleting.value = true
  try {
    await api.deleteSkill(item.skill)
    deleteFailure.value = ''
    toast('info', `Workspace skill deletion requested for ${item.name}.`)
    await skills.reload()
    emit('navigate', 'skills', true)
  } catch (e) {
    deleteFailure.value = isKubeConflict(e) ? 'Refresh and review this skill before deleting it.' : `The request failed. ${errorMessage(e)}`
  } finally {
    deleting.value = false
  }
}

function downloadJSON(filename: string, data: unknown) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  anchor.click()
  setTimeout(() => URL.revokeObjectURL(url), 0)
}

function exportSkill(item: Entry) {
  if (item.skill) downloadJSON(`${item.skill.name}.skill.json`, skillExport(item.skill))
}

function openImport() {
  if (!locked.value) fileInput.value?.click()
}

async function importFile(event: Event) {
  const input = event.target instanceof HTMLInputElement ? event.target : null
  const file = input?.files?.[0]
  if (!file || locked.value) return
  importing.value = true
  try {
    imported = importSkillFile(file.name, await file.text())
    if (props.mode === 'create') {
      packageName.value = imported.packageName
      skillDocument.value = imported.document
      resources.value = imported.resources
      imported = null
    } else emit('navigate', 'create/skill')
  } catch (e) {
    toast('error', `Could not import skill: ${(e as Error).message}`)
  } finally {
    if (input) input.value = ''
    importing.value = false
  }
}

function byteLength(value: string): number {
  return new TextEncoder().encode(value).byteLength
}

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  if (!locked.value) emit('navigate', subPath)
}
</script>

<template>
  <input ref="fileInput" type="file" hidden accept=".md,.markdown,.json,application/json,text/markdown,text/plain" :disabled="locked" @change="importFile" />
  <div v-if="mode !== 'list'" class="k-create-page">
    <ResourceBackLink :href="addonHref('skills')" :disabled="locked" @back="leaveEditor">Skills library</ResourceBackLink>
    <header class="k-create-header">
      <h2 ref="editorHeading" class="k-create-title" tabindex="-1">{{ mode === 'create' ? 'Create skill' : 'Edit skill' }}</h2>
      <p class="k-create-description">Write instructions that agents and apps in this workspace can reuse.</p>
    </header>
    <div v-if="mode === 'edit' && !editSource && skills.loaded.value" class="k-card ai-state" role="status">Skill “{{ name }}” was not found in this workspace.</div>
    <LoadingSkeleton v-else-if="mode === 'edit' && !editSource" label="Loading skill…" />
    <form v-else class="k-create-surface" :aria-busy="saving" @submit.prevent="save">
      <div class="k-create-body">
        <div class="k-create-fields">
          <label v-if="mode === 'create'" class="ai-field">
            Package name
            <input v-model="packageName" class="k-input ai-mono" placeholder="my-skill" autocomplete="off" :disabled="locked" aria-describedby="ai-skill-package-hint" />
            <span id="ai-skill-package-hint" class="ai-hint">Optional. Derived from the name in SKILL.md.</span>
          </label>
          <label class="ai-field">
            SKILL.md
            <textarea v-model="skillDocument" class="k-input ai-mono ai-skill-editor" rows="14" spellcheck="false" :disabled="locked" aria-describedby="ai-skill-document-hint" />
            <span id="ai-skill-document-hint" class="ai-hint">Include a name, a description, and the instructions agents should follow.</span>
          </label>
          <div class="ai-field">
            <label for="ai-skill-tag-input">Tags <span class="ai-hint">(optional)</span></label>
            <div class="ai-skill-tags-editor">
              <span v-for="tag in draftTags.tags" :key="tag" class="ai-skill-tag ai-skill-tag--removable">
                {{ tag }}
                <button type="button" :disabled="locked" :aria-label="`Remove tag ${tag}`" @click="setTags(draftTags.tags.filter(existing => existing !== tag))"><X :size="12" :stroke-width="1.75" aria-hidden="true" /></button>
              </span>
              <input id="ai-skill-tag-input" v-model="tagDraft" class="k-input ai-mono" list="ai-skill-tag-suggestions" placeholder="Add a tag" autocomplete="off" :disabled="locked || !draftTags.ok" aria-describedby="ai-skill-tags-hint" @keydown="tagKeydown" @blur="commitTagDraft" />
              <datalist id="ai-skill-tag-suggestions"><option v-for="tag in suggestedTags" :key="tag" :value="tag" /></datalist>
            </div>
            <span id="ai-skill-tags-hint" class="ai-hint">
              <template v-if="draftTags.ok">Agents find skills by tag, and a page can ask for the skills that carry one. They are kept in the SKILL.md as <code>tags</code>.</template>
              <template v-else>Fix the SKILL.md frontmatter to edit its tags.</template>
            </span>
            <div v-if="draftTags.ok && suggestedTags.length" class="k-ai-skill-catalog__filters" role="group" aria-label="Suggested tags">
              <button v-for="tag in suggestedTags" :key="tag" type="button" class="k-ai-skill-catalog__pill" :disabled="locked" :aria-label="`Add tag ${tag}`" @click="addTags(tag)">{{ tag }}</button>
            </div>
          </div>
          <fieldset class="ai-skill-files" :disabled="locked">
            <legend>Supporting files <span class="ai-hint">(optional)</span></legend>
            <p class="ai-hint">Include examples or references with the skill.</p>
            <div v-for="(resource, index) in resources" :key="index" class="ai-skill-file">
              <label class="ai-field">File path
                <input :value="resource.name" class="k-input ai-mono" placeholder="references/example.md" @input="updateResource(index, { name: ($event.target as HTMLInputElement).value })" />
              </label>
              <label class="ai-field">File contents
                <textarea :value="resource.content" class="k-input ai-mono ai-skill-resource-editor" rows="4" @input="updateResource(index, { content: ($event.target as HTMLTextAreaElement).value })" />
              </label>
              <button type="button" class="k-btn k-btn--text ai-self-start" :aria-label="`Remove file ${resource.name || index + 1}`" @click="removeResource(index)"><Trash2 :size="14" aria-hidden="true" /> Remove file</button>
            </div>
            <button type="button" class="k-btn k-btn--ghost ai-self-start" @click="addResource"><Plus :size="14" aria-hidden="true" /> Add file</button>
          </fieldset>
          <InlineNotification v-if="validationError || saveError" tone="error" :message="validationError || `Could not save skill: ${saveError}`" />
        </div>
      </div>
      <div class="k-create-actions">
        <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="openImport"><FileUp :size="14" aria-hidden="true" /> Import file</button>
        <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="leaveEditor">Cancel</button>
        <button type="submit" class="k-btn k-btn--primary" :disabled="locked" :aria-busy="saving ? 'true' : undefined">
          <Loader2 v-if="saving" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
          {{ saving ? (mode === 'create' ? 'Creating…' : 'Saving…') : (mode === 'create' ? 'Create skill' : 'Save skill') }}
        </button>
      </div>
    </form>
  </div>

  <ResourcePage v-else title="Skills library" variant="collection" subtitle="The instructions agents and apps in this workspace can find and load: the platform's, the ones your add-ons bring, and your own."
    :loaded="skills.loaded.value" :loading="skills.loading.value" :error="skills.loaded.value ? null : skills.error.value" retryable @retry="skills.reload">
    <template v-if="!firstRun" #actions>
      <button v-if="assistantAvailable" type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="emit('ask-assistant', buildNewSkillDraft())">
        <Sparkles :size="14" aria-hidden="true" /> Build with Agent
      </button>
      <button type="button" class="k-btn k-btn--ghost" :disabled="locked" :aria-busy="importing ? 'true' : undefined" @click="openImport">
        <Loader2 v-if="importing" class="k-spin" :size="14" aria-hidden="true" /><FileUp v-else :size="14" aria-hidden="true" /> {{ importing ? 'Importing…' : 'Import skill' }}
      </button>
      <a class="k-btn k-btn--primary" :href="addonHref('create/skill')" @click="follow($event, 'create/skill')"><Plus :size="14" aria-hidden="true" /> Create skill</a>
    </template>

    <InlineNotification v-if="warnings.length" tone="warning" :title="`${warnings.length} skill ${warnings.length === 1 ? 'source or package' : 'sources or packages'} could not be loaded`" :message="warnings.slice(0, 5).join(' · ') + (warnings.length > 5 ? ` · and ${warnings.length - 5} more` : '')" />
    <InlineNotification v-if="skills.loaded.value && skills.error.value" tone="warning" :message="`Could not refresh the skill library. Showing the last loaded skills. ${skills.error.value}`" action-label="Retry" action-busy-label="Retrying…" :action-busy="skills.loading.value" @action="skills.reload" />

    <FirstRunGuide v-if="firstRun" title="Create your first skill" description="Give your agents reusable instructions for tasks such as reviewing a rollout or summarizing an incident." :steps="[]">
      <template #icon><Package :stroke-width="1.5" aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="addonHref('create/skill')" @click="follow($event, 'create/skill')"><Plus :size="14" aria-hidden="true" /> Create skill</a>
        <button v-if="assistantAvailable" type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="emit('ask-assistant', buildNewSkillDraft())"><Sparkles :size="14" aria-hidden="true" /> Build with Agent</button>
        <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="openImport"><FileUp :size="14" aria-hidden="true" /> Import skill</button>
      </template>
    </FirstRunGuide>

    <div v-else-if="skills.loaded.value" class="ai-skill-columns" :class="{ 'has-detail': selected }">
      <section class="k-card k-card--flat ai-skill-columns__catalog" aria-label="Skill catalog">
        <AISkillCatalogList
          v-model:query="search"
          v-model:tags="tagFilter"
          v-model:source="sourceFilter"
          :skills="catalogItems"
          :sources="skillSources"
          :selected-i-d="selected?.id"
          :loading="skills.loading.value && !catalog.length"
          :busy="locked"
          variant="workbench"
          title="Skills"
          heading-level="h2"
          :show-status="false"
          empty-text="No skills yet."
          @select="skill => { const entry = entryForSkill(skill); if (entry) select(entry) }"
        >
          <template #item-icon>
            <BookOpen class="k-ai-skill-catalog__icon-svg" :stroke-width="1.75" aria-hidden="true" />
          </template>
          <template #item-meta="{ skill }">
            <span class="k-badge k-badge--muted k-badge--label">{{ skill.scope }}</span>
            <span v-if="(skill as unknown as Entry).invalid" class="k-badge k-badge--warning k-badge--label">Does not parse</span>
            <span v-for="tag in skill.tags" :key="tag" class="k-ai-skill-catalog__tag">{{ tag }}</span>
            <span v-if="creditLine((skill as unknown as Entry).attribution)" class="k-ai-skill-catalog__credit">{{ creditLine((skill as unknown as Entry).attribution) }}</span>
          </template>
          <template #row-after="{ skill }">
            <button
              v-if="!(skill as unknown as Entry).invalid"
              type="button"
              class="k-toggle k-ai-skill-catalog__switch"
              role="switch"
              :aria-checked="skill.enabled"
              :aria-label="`${skill.name} is ${skill.enabled ? 'on' : 'off'} for this workspace`"
              :title="switchTitleForSkill(skill)"
              :disabled="locked || !canToggle || togglingID === skill.id"
              :aria-busy="togglingID === skill.id || undefined"
              @click="() => { const entry = entryForSkill(skill); if (entry) toggle(entry, !entry.enabled) }"
            >
              <span class="k-toggle__knob" />
            </button>
          </template>
          <template #empty="{ narrowed }">
            <template v-if="narrowed">No skills match. <button type="button" class="k-btn k-btn--text" @click="clearCatalogFilters">Clear the filters</button></template>
            <template v-else>No skills yet.</template>
          </template>
        </AISkillCatalogList>
      </section>
      <div v-if="selected" role="region" aria-label="Skill details" class="ai-skill-columns__detail">
        <ResourceSectionCard :title="selected.name" :description="selected.description">
          <template v-if="selected.skill || (assistantAvailable && selected.source !== 'user')" #actions>
            <button
              v-if="assistantAvailable && selected.skill"
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="locked"
              @click="emit('ask-assistant', improveWorkspaceSkillDraft(selected.skill.name, selected.name))"
            >
              <Sparkles :size="14" aria-hidden="true" /> Improve with Agent
            </button>
            <button
              v-else-if="assistantAvailable && selected.source !== 'user'"
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="locked"
              @click="emit('ask-assistant', customizeReadOnlySkillDraft(selected.id, selected.name))"
            >
              <Sparkles :size="14" aria-hidden="true" /> Customize copy with Agent
            </button>
            <template v-if="selected.skill">
              <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="exportSkill(selected)"><Download :size="14" aria-hidden="true" /> Export</button>
              <a class="k-btn k-btn--ghost" :href="addonHref(`skills/${encodeURIComponent(selected.skill.name)}/edit`)" @click="follow($event, `skills/${encodeURIComponent(selected.skill.name)}/edit`)"><Pencil :size="14" aria-hidden="true" /> Edit</a>
              <button type="button" class="k-icon-action ai-danger" :disabled="locked" :aria-busy="deleting || undefined" :aria-label="deleting ? 'Deleting workspace skill…' : 'Delete workspace skill'" title="Delete workspace skill" @click="removeSkill(selected)">
                <Loader2 v-if="deleting" class="k-spin" aria-hidden="true" /><Trash2 v-else :stroke-width="1.75" aria-hidden="true" />
              </button>
            </template>
          </template>
          <p class="ai-hint ai-skill-meta">
            <span class="k-badge k-badge--muted k-badge--label">{{ sourceLabel(selected) }}</span>
            <code>{{ selected.id }}</code>
            <span v-for="tag in selected.tags" :key="tag" class="ai-skill-tag">{{ tag }}</span>
          </p>
          <dl v-if="selected.attribution" class="ai-skill-attribution" aria-label="Credit">
            <template v-if="selected.attribution.author"><dt>Author</dt><dd>{{ selected.attribution.author }}</dd></template>
            <template v-if="selected.attribution.license"><dt>License</dt><dd>{{ selected.attribution.license }}</dd></template>
            <template v-if="selected.attribution.source"><dt>Source</dt><dd><a :href="selected.attribution.source" target="_blank" rel="noopener noreferrer">{{ selected.attribution.source }}</a></dd></template>
            <template v-if="selected.attribution.changes"><dt>Changes</dt><dd>{{ selected.attribution.changes }}</dd></template>
          </dl>
          <p v-if="selected.source === 'platform'" class="ai-hint">The platform maintains this skill. It is read-only here.</p>
          <p v-else-if="selected.source === 'addon'" class="ai-hint">This skill comes with the {{ selected.addon || 'bound' }} add-on. It is read-only here.</p>
          <div v-if="!selected.invalid" class="ai-skill-switch">
            <button type="button" class="k-toggle" role="switch" :aria-checked="selected.enabled" aria-labelledby="ai-skill-switch-label" :disabled="locked || !canToggle || togglingID === selected.id" :aria-busy="togglingID === selected.id || undefined" @click="toggle(selected, !selected.enabled)"><span class="k-toggle__knob" /></button>
            <span class="ai-skill-switch__text">
              <span id="ai-skill-switch-label">{{ selected.enabled ? 'On for this workspace' : 'Off for this workspace' }}</span>
              <span class="ai-hint">
                <template v-if="selected.enabled === selected.defaultEnabled">This is its default. </template>
                <template v-else>Its default is {{ selected.defaultEnabled ? 'on' : 'off' }}. <button type="button" class="k-btn k-btn--text" :disabled="locked || !canToggle || togglingID === selected.id" @click="toggle(selected, selected.defaultEnabled)">Use the default</button></template>
                <template v-if="!canToggle"> You may not change which skills this workspace uses.</template>
                <template v-else-if="selected.enabled">Agents and apps here can find and load it.</template>
                <template v-else>No agent or app here is offered it.</template>
              </span>
            </span>
          </div>
          <InlineNotification v-if="deleteFailure" tone="error" :title="`Could not delete workspace skill ${selected.name}`" :message="deleteFailure" dismissible @dismiss="deleteFailure = ''" />
          <InlineNotification v-if="selected.invalid" tone="warning" title="This SKILL.md does not parse" :message="selected.invalid" />
          <template v-if="selected.skill">
            <div>
              <h3 class="ai-subheading">Instructions</h3>
              <pre class="ai-pre">{{ selected.body === undefined ? selected.skill.document : selected.body }}</pre>
            </div>
            <div v-if="selected.skill.resources.length">
              <h3 class="ai-subheading">Supporting files</h3>
              <details v-for="resource in selected.skill.resources" :key="resource.name" class="ai-skill-resource">
                <summary><code>{{ resource.name }}</code> <span class="ai-muted">· {{ byteLength(resource.content) }} bytes</span></summary>
                <pre class="ai-pre">{{ resource.content }}</pre>
              </details>
            </div>
          </template>
          <InlineNotification v-else-if="detailError && !detail" tone="error" title="Could not read this skill" :message="detailError" />
          <LoadingSkeleton v-else-if="!detail" label="Loading skill…" />
          <template v-else>
            <div>
              <h3 class="ai-subheading">Instructions</h3>
              <pre class="ai-pre">{{ detail.content }}</pre>
            </div>
            <div v-if="detail.resources.length">
              <h3 class="ai-subheading">Supporting files</h3>
              <ul class="ai-skill-file-list">
                <li v-for="resource in detail.resources" :key="resource.path"><code>{{ resource.path }}</code> <span class="ai-muted">· {{ formatBytes(resource.size) }}</span></li>
              </ul>
              <p class="ai-hint">An agent reads these on demand, with the skill.</p>
            </div>
          </template>
        </ResourceSectionCard>
      </div>
      <p v-else-if="name" class="k-card ai-state" role="status">Skill “{{ name }}” was not found in this workspace.</p>
    </div>
  </ResourcePage>
</template>
