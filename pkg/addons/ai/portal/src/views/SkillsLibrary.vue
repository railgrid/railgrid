<!-- Ported from v1's SkillsLibrary.vue: the workspace's skills in a catalog
     beside the selected one's instructions and files; create and edit the
     SKILL.md with its supporting files; import a SKILL.md or an exported
     .skill.json; export one. v1 also listed skills providers published; v2
     has no such source the pages can read, so the library is the
     workspace's Skills. -->
<script setup lang="ts">
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { isKubeConflict } from '@portal/portalkit/kube'
import { Download, FileUp, Loader2, Package, Pencil, Plus, Trash2 } from 'lucide-vue-next'
import { computed, nextTick, ref, watch } from 'vue'
import { api, errorMessage } from '../api'
import SkillCatalogList, { type CatalogSkill } from '../components/SkillCatalogList.vue'
import { addonHref } from '../links'
import { createSkillDocument, parseSkillDocument, skillPackageName, validateSkillResources } from '../skill-document'
import { importSkillFile, skillExport } from '../skill-io'
import type { Skill, SkillResource } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ mode: 'list' | 'create' | 'edit'; name?: string }>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean] }>()

const skills = useRead(() => api.listSkills(), undefined, ['skills'])
const search = ref('')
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

interface Parsed extends CatalogSkill { skill: Skill; body?: string; invalid?: string }
const catalog = computed<Parsed[]>(() => (skills.value.value ?? []).map(skill => {
  try {
    const parsed = parseSkillDocument(skill.document)
    return { id: skill.name, name: parsed.name, description: parsed.description, packageName: skill.name, skill, body: parsed.body }
  } catch (e) {
    return { id: skill.name, name: skill.name, description: 'This SKILL.md does not parse.', packageName: skill.name, skill, invalid: (e as Error).message }
  }
}).sort((a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id)))
const selected = computed(() => catalog.value.find(item => item.id === props.name) ?? null)
const firstRun = computed(() => skills.loaded.value && !catalog.value.length)

function resetDraft() {
  editSource.value = null
  packageName.value = ''
  skillDocument.value = createSkillDocument('new-skill', 'Describe what this skill helps the agent do.', '')
  resources.value = []
  validationError.value = ''
  saveError.value = ''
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
    const item = catalog.value.find(entry => entry.id === name)
    if (!item || editSource.value?.name === item.skill.name) return
    editSource.value = item.skill
    packageName.value = item.skill.name
    skillDocument.value = item.skill.document
    resources.value = item.skill.resources.map(resource => ({ ...resource }))
    validationError.value = ''
    saveError.value = ''
  }
}, { immediate: true })
watch(() => props.name, () => { deleteFailure.value = '' })

function addResource() { resources.value = [...resources.value, { name: '', content: '' }] }
function updateResource(index: number, patch: Partial<SkillResource>) { resources.value = resources.value.map((resource, row) => row === index ? { ...resource, ...patch } : resource) }
function removeResource(index: number) { resources.value = resources.value.filter((_, row) => row !== index) }

function validateEditor(): { name: string; resources: SkillResource[] } | null {
  validationError.value = ''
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
    if (props.mode === 'create') await api.createSkill(packageName.value, skillDocument.value, value.resources)
    else if (editSource.value) await api.updateSkill(editSource.value, skillDocument.value, value.resources)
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

async function removeSkill(item: Parsed) {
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

function exportSkill(item: Parsed) {
  downloadJSON(`${item.skill.name}.skill.json`, skillExport(item.skill))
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
      <h1 ref="editorHeading" class="k-create-title" tabindex="-1">{{ mode === 'create' ? 'Create skill' : 'Edit skill' }}</h1>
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

  <ResourcePage v-else title="Skills library" variant="collection" subtitle="Reusable instructions agents and apps in this workspace can be given: a SKILL.md and the files it refers to."
    :loaded="skills.loaded.value" :loading="skills.loading.value" :error="skills.loaded.value ? null : skills.error.value" retryable @retry="skills.reload">
    <template v-if="!firstRun" #actions>
      <button type="button" class="k-btn k-btn--ghost" :disabled="locked" :aria-busy="importing ? 'true' : undefined" @click="openImport">
        <Loader2 v-if="importing" class="k-spin" :size="14" aria-hidden="true" /><FileUp v-else :size="14" aria-hidden="true" /> {{ importing ? 'Importing…' : 'Import skill' }}
      </button>
      <a class="k-btn k-btn--primary" :href="addonHref('create/skill')" @click="follow($event, 'create/skill')"><Plus :size="14" aria-hidden="true" /> Create skill</a>
    </template>

    <InlineNotification v-if="skills.loaded.value && skills.error.value" tone="warning" :message="`Could not refresh the skill library. Showing the last loaded skills. ${skills.error.value}`" action-label="Retry" action-busy-label="Retrying…" :action-busy="skills.loading.value" @action="skills.reload" />

    <FirstRunGuide v-if="firstRun" title="Create your first skill" description="Give your agents reusable instructions for tasks such as reviewing a rollout or summarizing an incident." :steps="[]">
      <template #icon><Package :stroke-width="1.5" aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="addonHref('create/skill')" @click="follow($event, 'create/skill')"><Plus :size="14" aria-hidden="true" /> Create skill</a>
        <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="openImport"><FileUp :size="14" aria-hidden="true" /> Import skill</button>
      </template>
    </FirstRunGuide>

    <div v-else-if="skills.loaded.value" class="ai-skill-columns" :class="{ 'has-detail': selected }">
      <section class="k-card k-card--flat ai-skill-columns__catalog" aria-label="Skill catalog">
        <SkillCatalogList v-model:query="search" :skills="catalog" :selected-i-d="selected?.id" :loading="skills.loading.value && !catalog.length" :busy="locked" title="Workspace skills" @select="skill => emit('navigate', `skills/${encodeURIComponent(skill.id)}`)" />
      </section>
      <div v-if="selected" role="region" aria-label="Skill details" class="ai-skill-columns__detail">
        <ResourceSectionCard :title="selected.name" :description="selected.description">
          <template #actions>
            <button type="button" class="k-btn k-btn--ghost" :disabled="locked" @click="exportSkill(selected)"><Download :size="14" aria-hidden="true" /> Export</button>
            <a class="k-btn k-btn--ghost" :href="addonHref(`skills/${encodeURIComponent(selected.id)}/edit`)" @click="follow($event, `skills/${encodeURIComponent(selected.id)}/edit`)"><Pencil :size="14" aria-hidden="true" /> Edit</a>
            <button type="button" class="k-icon-action ai-danger" :disabled="locked" :aria-busy="deleting || undefined" :aria-label="deleting ? 'Deleting workspace skill…' : 'Delete workspace skill'" title="Delete workspace skill" @click="removeSkill(selected)">
              <Loader2 v-if="deleting" class="k-spin" aria-hidden="true" /><Trash2 v-else :stroke-width="1.75" aria-hidden="true" />
            </button>
          </template>
          <p class="ai-hint">Workspace skill <span aria-hidden="true">·</span> <code>{{ selected.packageName }}</code></p>
          <InlineNotification v-if="deleteFailure" tone="error" :title="`Could not delete workspace skill ${selected.name}`" :message="deleteFailure" dismissible @dismiss="deleteFailure = ''" />
          <InlineNotification v-if="selected.invalid" tone="warning" title="This SKILL.md does not parse" :message="selected.invalid" />
          <div>
            <h3 class="ai-subheading">Instructions</h3>
            <pre class="ai-pre">{{ selected.invalid ? selected.skill.document : selected.body }}</pre>
          </div>
          <div v-if="selected.skill.resources.length">
            <h3 class="ai-subheading">Supporting files</h3>
            <details v-for="resource in selected.skill.resources" :key="resource.name" class="ai-skill-resource">
              <summary><code>{{ resource.name }}</code> <span class="ai-muted">· {{ byteLength(resource.content) }} bytes</span></summary>
              <pre class="ai-pre">{{ resource.content }}</pre>
            </details>
          </div>
        </ResourceSectionCard>
      </div>
      <p v-else-if="name" class="k-card ai-state" role="status">Skill “{{ name }}” was not found in this workspace.</p>
    </div>
  </ResourcePage>
</template>
