<!-- The workspace's skill library (Screen 16): standard collection page
     header (matching Models, Provider connections, and Tool connections) above
     a single-surface split-pane workbench with compact search/filter rail and
     full-width Markdown reader. -->
<script setup lang="ts">
import { attachCodeCopy } from '@portal/agentkit/markdown'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import Tabs from '@portal/portalkit/Tabs.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { isKubeConflict } from '@portal/portalkit/kube'
import { toast } from '@portal/portalkit/toast'
import { ChevronRight, Download, FileText, FileUp, ListFilter, Loader2, Package, Pencil, Plus, Search, Sparkles, Trash2, X } from 'lucide-vue-next'
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { api, errorMessage, isForbidden, trackEvent } from '../api'
import { addonHref } from '../links'
import { buildNewSkillDraft, customizeReadOnlySkillDraft, improveWorkspaceSkillDraft } from '../skill-assistant'
import { catalogTags, filterCatalog, formatBytes, MAX_SKILL_TAGS, parseTagInput, RECOMMENDED_TAGS, routeSkillID, skillRouteName, userSkillID, userSkillName, type SkillDetail, type SkillSource, type SkillView } from '../skill-catalog'
import { createSkillDocument, parseSkillDocument, setSkillDocumentTags, skillPackageName, validateSkillResources } from '../skill-document'
import { importSkillFile, skillExport } from '../skill-io'
import { renderSkillMarkdown } from '../skill-markdown'
import type { Skill, SkillResource } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{
  mode: 'list' | 'create' | 'edit'
  name?: string
  assistantAvailable?: boolean
}>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean]; 'ask-assistant': [draft: string] }>()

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
const filtersOpen = ref(false)
const instructionView = ref<'formatted' | 'raw'>('formatted')
const instructionTabs = [
  { id: 'formatted', label: 'Formatted' },
  { id: 'raw', label: 'Raw' },
] as const
const canToggle = ref(true)
const togglingID = ref('')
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
const activeSkill = computed(() => selected.value ?? (!props.name ? catalog.value[0] ?? null : null))
const firstRun = computed(() => skills.loaded.value && !catalog.value.length)
const warnings = computed(() => skills.value.value?.catalog.warnings ?? [])

const SKILL_SOURCES: Array<{ id: SkillSource | ''; label: string }> = [
  { id: '', label: 'All' },
  { id: 'platform', label: 'Platform' },
  { id: 'addon', label: 'Add-ons' },
  { id: 'user', label: 'Yours' },
]
const skillSources = computed(() => SKILL_SOURCES.filter(option => !option.id || catalog.value.some(skill => skill.source === option.id)))
const availableTags = computed(() => catalogTags(catalog.value))
const hasFilters = computed(() => skillSources.value.length > 2 || availableTags.value.length > 0)
const activeFilterCount = computed(() => (sourceFilter.value ? 1 : 0) + tagFilter.value.length)
watch(hasFilters, ok => {
  if (!ok) filtersOpen.value = false
})
watch(
  [() => props.mode, () => props.name, () => skills.loaded.value, () => catalog.value[0]?.id],
  ([mode, name, loaded, firstID]) => {
    if (mode === 'list' && !name && loaded && firstID) {
      emit('navigate', `skills/${encodeURIComponent(firstID)}`, true)
    }
  },
  { immediate: true },
)
const filteredCatalog = computed(() => filterCatalog(catalog.value, {
  query: search.value,
  source: sourceFilter.value,
  tags: tagFilter.value,
}))
const narrowed = computed(() => Boolean(search.value.trim() || sourceFilter.value || tagFilter.value.length))

function toggleTagFilter(tag: string) {
  tagFilter.value = tagFilter.value.includes(tag)
    ? tagFilter.value.filter(item => item !== tag)
    : [...tagFilter.value, tag]
}

function clearCatalogFilters() {
  search.value = ''
  tagFilter.value = []
  sourceFilter.value = ''
}

const newSkillMenuItems = computed<ActionMenuItem[]>(() => [
  { id: 'create', label: 'Create skill', description: 'Write a new SKILL.md package', icon: Plus },
  ...(props.assistantAvailable ? [{ id: 'assistant', label: 'Build with Agent', description: 'Draft a skill with the assistant', icon: Sparkles }] : []),
  { id: 'import', label: 'Import skill', description: 'Upload a .md or .skill.json file', icon: FileUp, separatorBefore: true },
])

function handleNewSkillAction(id: string) {
  if (id === 'create') emit('navigate', 'create/skill')
  else if (id === 'assistant') emit('ask-assistant', buildNewSkillDraft())
  else if (id === 'import') openImport()
}

function workspaceSkillMenuItems(entry: Entry): ActionMenuItem[] {
  return [
    ...(props.assistantAvailable && entry.skill ? [{ id: 'improve', label: 'Improve with Agent', icon: Sparkles }] : []),
    { id: 'export', label: 'Export', icon: Download },
    { id: 'delete', label: 'Delete skill', icon: Trash2, tone: 'danger' as const, separatorBefore: true },
  ]
}

function handleWorkspaceSkillAction(entry: Entry, id: string) {
  if (id === 'improve' && entry.skill) emit('ask-assistant', improveWorkspaceSkillDraft(entry.skill.name, entry.name))
  else if (id === 'export') exportSkill(entry)
  else if (id === 'delete') void removeSkill(entry)
}

function skillTypeLabel(entry: Entry): string {
  if (entry.source === 'platform') return 'Built-in platform skill'
  if (entry.source === 'addon') return entry.addon ? `Add-on skill · ${entry.addon}` : 'Add-on skill'
  return 'Workspace skill'
}

watch(() => skills.value.value?.catalog, current => {
  if (!current) return
  const next: Record<string, boolean> = {}
  for (const [id, enabled] of Object.entries(switched.value)) {
    const listed = current.skills.find(skill => skill.id === id)
    if (listed && listed.enabled !== enabled) next[id] = enabled
  }
  switched.value = next
})

const markdownRef = ref<HTMLElement | null>(null)
function syncMarkdownEnhancements() {
  if (markdownRef.value) attachCodeCopy(markdownRef.value, '.k-ai-markdown pre')
}

onMounted(async () => {
  void nextTick(syncMarkdownEnhancements)
  canToggle.value = await api.canSetSkillEnabled()
})

const detail = ref<SkillDetail | null>(null)
const detailError = ref('')
let detailRead = 0
watch(() => [props.mode, activeSkill.value?.id, activeSkill.value?.skill ? '' : skills.value.value?.catalog.catalogDigest] as const, async ([mode, id]) => {
  const read = ++detailRead
  const current = activeSkill.value
  if (mode !== 'list' || !id || !current || current.skill) {
    detail.value = null
    detailError.value = ''
    return
  }
  if (detail.value?.id !== id) detail.value = null
  try {
    const next = await api.skillDetail(id)
    if (read !== detailRead) return
    detail.value = next
    detailError.value = ''
  } catch (e) {
    if (read === detailRead) detailError.value = errorMessage(e)
  }
}, { immediate: true })

const rawInstructions = computed(() => {
  const entry = activeSkill.value
  if (!entry) return ''
  if (entry.skill) return entry.body === undefined ? entry.skill.document : entry.body
  return detail.value?.content ?? ''
})

const renderedInstructions = computed(() => renderSkillMarkdown(rawInstructions.value))

watch([renderedInstructions, instructionView, () => activeSkill.value?.id], () => {
  void nextTick(syncMarkdownEnhancements)
})

watch(() => activeSkill.value?.id, () => {
  instructionView.value = 'formatted'
  deleteFailure.value = ''
})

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

  <section v-else class="k-resource-page k-resource-page--collection" aria-labelledby="skills-library-title">
    <header class="k-resource-page__header">
      <div class="k-resource-page__heading">
        <h2 id="skills-library-title" class="k-resource-page__title">Skills library</h2>
        <p class="k-resource-page__subtitle">Reusable instructions and reference files that agents and apps in this workspace can load on demand.</p>
      </div>
      <div v-if="skills.loaded.value && !firstRun" class="k-resource-page__header-side">
        <div class="k-resource-page__actions">
          <ActionMenu
            label="New skill"
            :items="newSkillMenuItems"
            :disabled="locked"
            :busy="importing"
            busy-label="Importing skill…"
            primary-menu
            show-label
            @select="handleNewSkillAction"
          />
        </div>
      </div>
    </header>

    <InlineNotification v-if="warnings.length" tone="warning" :title="`${warnings.length} skill ${warnings.length === 1 ? 'source or package' : 'sources or packages'} could not be loaded`" :message="warnings.slice(0, 5).join(' · ') + (warnings.length > 5 ? ` · and ${warnings.length - 5} more` : '')" />
    <InlineNotification v-if="skills.loaded.value && skills.error.value" tone="warning" :message="`Could not refresh the skill library. Showing the last loaded skills. ${skills.error.value}`" action-label="Retry" action-busy-label="Retrying…" :action-busy="skills.loading.value" @action="skills.reload" />

    <LoadingSkeleton v-if="!skills.loaded.value && !skills.error.value" label="Loading skills…" />
    <InlineNotification v-else-if="!skills.loaded.value && skills.error.value" tone="error" title="Could not load skills" :message="skills.error.value" action-label="Retry" :action-busy="skills.loading.value" @action="skills.reload" />

    <FirstRunGuide v-else-if="firstRun" title="Create your first skill" description="Give your agents reusable instructions for tasks such as reviewing a rollout or summarizing an incident." :steps="[]">
      <template #icon><Package :stroke-width="1.5" aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="addonHref('create/skill')" @click="follow($event, 'create/skill')"><Plus :size="14" aria-hidden="true" /> Create skill</a>
        <button v-if="assistantAvailable" type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="emit('ask-assistant', buildNewSkillDraft())"><Sparkles :size="14" aria-hidden="true" /> Build with Agent</button>
        <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="openImport"><FileUp :size="14" aria-hidden="true" /> Import skill</button>
      </template>
    </FirstRunGuide>

    <section v-else class="ai-skills-split" aria-label="Skills workbench">
      <div class="ai-skills-rail">
        <div class="ai-skills-toolbar">
          <div class="ai-search-wrap">
            <Search class="ai-search-icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <input
              v-model="search"
              type="search"
              class="k-input ai-search-input ai-search-input--compact"
              :placeholder="`Search ${catalog.length} skill${catalog.length === 1 ? '' : 's'}…`"
              aria-label="Search skills"
            >
          </div>
          <button
            v-if="hasFilters"
            type="button"
            class="ai-filter-btn"
            :class="{ 'is-active': filtersOpen || activeFilterCount > 0 }"
            :aria-expanded="filtersOpen"
            aria-controls="ai-skills-filter-drawer"
            @click="filtersOpen = !filtersOpen"
          >
            <ListFilter :size="13" :stroke-width="1.75" aria-hidden="true" />
            <span>Filter</span>
            <span v-if="activeFilterCount" class="ai-filter-count">{{ activeFilterCount }}</span>
          </button>
        </div>

        <div v-if="hasFilters && filtersOpen" id="ai-skills-filter-drawer" class="ai-skills-filter-drawer">
          <div v-if="skillSources.length > 2" class="ai-filter-group" role="group" aria-label="Filter skills by source">
            <span class="ai-filter-label">Source</span>
            <div class="ai-filter-pills">
              <button
                v-for="option in skillSources"
                :key="option.id || 'all'"
                type="button"
                class="k-ai-skill-catalog__pill"
                :class="{ 'is-active': sourceFilter === option.id }"
                :aria-pressed="sourceFilter === option.id"
                @click="sourceFilter = option.id"
              >{{ option.label }}</button>
            </div>
          </div>

          <div v-if="availableTags.length" class="ai-filter-group" role="group" aria-label="Filter skills by tag">
            <span class="ai-filter-label">Tags</span>
            <div class="ai-filter-pills">
              <button
                v-for="item in availableTags"
                :key="item.tag"
                type="button"
                class="k-ai-skill-catalog__pill"
                :class="{ 'is-active': tagFilter.includes(item.tag) }"
                :aria-pressed="tagFilter.includes(item.tag)"
                @click="toggleTagFilter(item.tag)"
              >{{ item.tag }}</button>
            </div>
          </div>

          <button v-if="narrowed" type="button" class="ai-quiet-btn ai-self-start" @click="clearCatalogFilters">Clear filters</button>
        </div>

        <div v-if="!filteredCatalog.length" class="ai-skills-empty" role="status">
          <p class="ai-hint">No skills match your filters.</p>
          <button type="button" class="ai-quiet-btn" @click="clearCatalogFilters">Clear filters</button>
        </div>
        <ul v-else class="ai-skill-list" aria-label="Skill catalog">
          <li v-for="item in filteredCatalog" :key="item.id">
            <button
              type="button"
              class="ai-skill-row"
              :class="{ 'is-active': activeSkill?.id === item.id, 'is-off': !item.enabled }"
              :aria-current="activeSkill?.id === item.id ? 'true' : undefined"
              :disabled="locked"
              @click="select(item)"
            >
              <span class="ai-skill-row__top">
                <span class="ai-skill-row__name">{{ item.name }}</span>
                <span v-if="item.invalid" class="ai-skill-row__off">Invalid</span>
                <span v-else-if="!item.enabled" class="ai-skill-row__off">Off</span>
              </span>
              <span class="ai-skill-row__desc">{{ item.description || 'No description provided.' }}</span>
            </button>
          </li>
        </ul>
      </div>

      <article v-if="activeSkill" class="ai-skills-reader" aria-label="Skill details">
        <div class="ai-reader-inner">
          <header class="ai-reader-head">
            <div class="ai-reader-head__main">
              <h3 class="ai-reader-title">{{ activeSkill.name }}</h3>
              <p class="ai-reader-desc">{{ activeSkill.description || 'No description provided.' }}</p>
              <div class="ai-reader-meta">
                <span>{{ skillTypeLabel(activeSkill) }}</span>
                <span aria-hidden="true">·</span>
                <code>{{ activeSkill.id }}</code>
                <template v-if="activeSkill.tags.length">
                  <span aria-hidden="true">·</span>
                  <span>Tags: {{ activeSkill.tags.join(', ') }}</span>
                </template>
              </div>
              <dl v-if="activeSkill.attribution" class="ai-skill-attribution ai-reader-attribution" aria-label="Credit">
                <template v-if="activeSkill.attribution.author"><dt>Author</dt><dd>{{ activeSkill.attribution.author }}</dd></template>
                <template v-if="activeSkill.attribution.license"><dt>License</dt><dd>{{ activeSkill.attribution.license }}</dd></template>
                <template v-if="activeSkill.attribution.source"><dt>Source</dt><dd><a class="ai-link" :href="activeSkill.attribution.source" target="_blank" rel="noopener noreferrer">{{ activeSkill.attribution.source }}</a></dd></template>
                <template v-if="activeSkill.attribution.changes"><dt>Changes</dt><dd>{{ activeSkill.attribution.changes }}</dd></template>
              </dl>
            </div>

            <div class="ai-reader-controls">
              <div v-if="!activeSkill.invalid" class="ai-reader-switch-wrap">
                <label class="ai-reader-switch">
                  <span>{{ activeSkill.enabled ? 'Enabled' : 'Off' }}</span>
                  <button
                    type="button"
                    role="switch"
                    class="k-toggle"
                    :aria-checked="activeSkill.enabled"
                    :aria-label="`${activeSkill.enabled ? 'Disable' : 'Enable'} ${activeSkill.name} for this workspace`"
                    :disabled="locked || !canToggle || togglingID === activeSkill.id"
                    :aria-busy="togglingID === activeSkill.id || undefined"
                    @click="toggle(activeSkill, !activeSkill.enabled)"
                  >
                    <span class="k-toggle__knob" aria-hidden="true" />
                  </button>
                </label>
                <button
                  v-if="activeSkill.enabled !== activeSkill.defaultEnabled && canToggle"
                  type="button"
                  class="ai-quiet-btn ai-reader-reset"
                  :disabled="locked || togglingID === activeSkill.id"
                  @click="toggle(activeSkill, activeSkill.defaultEnabled)"
                >Use default</button>
              </div>

              <button
                v-if="assistantAvailable && activeSkill.source !== 'user'"
                type="button"
                class="k-btn k-btn--ghost ai-btn-sm"
                :disabled="locked"
                @click="emit('ask-assistant', customizeReadOnlySkillDraft(activeSkill.id, activeSkill.name))"
              >Fork to workspace</button>

              <template v-else-if="activeSkill.skill">
                <a
                  class="k-btn k-btn--ghost ai-btn-sm"
                  :href="addonHref(`skills/${encodeURIComponent(activeSkill.skill.name)}/edit`)"
                  @click="follow($event, `skills/${encodeURIComponent(activeSkill.skill.name)}/edit`)"
                ><Pencil :size="13" aria-hidden="true" /> Edit</a>
                <ActionMenu
                  :label="`Actions for ${activeSkill.name}`"
                  :items="workspaceSkillMenuItems(activeSkill)"
                  :disabled="locked"
                  :busy="deleting"
                  busy-label="Deleting skill…"
                  bordered
                  size="sm"
                  @select="handleWorkspaceSkillAction(activeSkill, $event)"
                />
              </template>
            </div>
          </header>

          <InlineNotification v-if="deleteFailure" tone="error" :title="`Could not delete workspace skill ${activeSkill.name}`" :message="deleteFailure" dismissible @dismiss="deleteFailure = ''" />
          <InlineNotification v-if="activeSkill.invalid" tone="warning" title="This SKILL.md does not parse" :message="activeSkill.invalid" />

          <div class="ai-reader-section-bar">
            <span class="ai-reader-label">Instructions</span>
            <Tabs
              :tabs="instructionTabs"
              :active="instructionView"
              variant="secondary"
              mode="tablist"
              aria-label="Instruction view mode"
              @select="(id: string) => { instructionView = id as 'formatted' | 'raw' }"
            />
          </div>

          <InlineNotification v-if="!activeSkill.skill && detailError && !detail" tone="error" title="Could not read this skill" :message="detailError" />
          <LoadingSkeleton v-else-if="!activeSkill.skill && !detail" label="Loading skill…" />
          <template v-else>
            <div
              v-if="instructionView === 'formatted'"
              ref="markdownRef"
              class="k-ai-markdown k-ai-prose ai-skill-markdown"
              v-html="renderedInstructions"
            />
            <pre v-else class="ai-pre ai-reader-pre">{{ rawInstructions }}</pre>

            <div v-if="activeSkill.skill && activeSkill.skill.resources.length" class="ai-reader-files">
              <div class="ai-reader-label">Supporting files</div>
              <details v-for="resource in activeSkill.skill.resources" :key="resource.name" class="ai-file-disclosure">
                <summary class="ai-file-row">
                  <span class="ai-file-row__left">
                    <FileText :size="14" :stroke-width="1.75" aria-hidden="true" />
                    <span>{{ resource.name }}</span>
                  </span>
                  <span class="ai-file-row__right">
                    <span>{{ formatBytes(byteLength(resource.content)) }}</span>
                    <ChevronRight :size="13" :stroke-width="2" class="ai-file-row__chevron" aria-hidden="true" />
                  </span>
                </summary>
                <pre class="ai-pre ai-file-disclosure__pre">{{ resource.content }}</pre>
              </details>
            </div>

            <div v-else-if="!activeSkill.skill && detail && detail.resources.length" class="ai-reader-files">
              <div class="ai-reader-label">Supporting files</div>
              <details v-for="resource in detail.resources" :key="resource.path" class="ai-file-disclosure">
                <summary class="ai-file-row">
                  <span class="ai-file-row__left">
                    <FileText :size="14" :stroke-width="1.75" aria-hidden="true" />
                    <span>{{ resource.path }}</span>
                  </span>
                  <span class="ai-file-row__right">
                    <span>{{ formatBytes(resource.size) }}</span>
                    <ChevronRight :size="13" :stroke-width="2" class="ai-file-row__chevron" aria-hidden="true" />
                  </span>
                </summary>
                <div class="ai-file-disclosure__note">
                  <p class="ai-hint">Loaded on demand by agents when this skill runs.</p>
                  <button
                    v-if="assistantAvailable"
                    type="button"
                    class="ai-quiet-btn"
                    :disabled="locked"
                    @click="emit('ask-assistant', customizeReadOnlySkillDraft(activeSkill.id, activeSkill.name))"
                  >Fork to workspace</button>
                </div>
              </details>
            </div>
          </template>
        </div>
      </article>

      <div v-else-if="name" class="ai-skills-reader">
        <p class="ai-state" role="status">Skill “{{ name }}” was not found in this workspace.</p>
      </div>
    </section>
  </section>
</template>
