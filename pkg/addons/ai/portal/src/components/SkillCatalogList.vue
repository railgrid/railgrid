<!-- The workspace's skill catalog as a list: every skill of the three sources
     (the platform's, the bound add-ons', the workspace's own), searched,
     narrowed to a source and to tags, one selectable, each with the switch
     that turns it on or off for the workspace. Its look is v1's
     AISkillCatalogList "workbench" variant, in style.css. -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { BookOpen, ChevronRight, Loader2, Search, X } from 'lucide-vue-next'
import { catalogTags, creditLine, filterCatalog, sourceLabel, type SkillSource, type SkillView } from '../skill-catalog'

// CatalogSkill is a skill as the list shows it. invalid marks one of the
// workspace's own whose SKILL.md does not parse, which the catalog leaves out.
export interface CatalogSkill extends SkillView {
  invalid?: string
}

const props = withDefaults(defineProps<{
  skills: CatalogSkill[]
  query?: string
  tags?: string[]
  source?: SkillSource | ''
  selectedID?: string
  loading?: boolean
  busy?: boolean
  // canToggle is false when the caller may not write the workspace's
  // SkillSettings: the switches are shown, disabled.
  canToggle?: boolean
  // togglingID is the skill whose switch is being written.
  togglingID?: string
  emptyText?: string
}>(), { query: '', tags: () => [], source: '', selectedID: '', loading: false, busy: false, canToggle: true, togglingID: '', emptyText: 'No skills yet.' })

const emit = defineEmits<{
  'update:query': [query: string]
  'update:tags': [tags: string[]]
  'update:source': [source: SkillSource | '']
  select: [skill: CatalogSkill]
  toggle: [skill: CatalogSkill, enabled: boolean]
}>()

const searchInput = ref<HTMLInputElement | null>(null)
function clearSearch() { emit('update:query', ''); searchInput.value?.focus() }

const SOURCES: { id: SkillSource | ''; label: string }[] = [
  { id: '', label: 'All' },
  { id: 'platform', label: 'Platform' },
  { id: 'addon', label: 'Add-ons' },
  { id: 'user', label: 'Yours' },
]
// Only the sources the workspace has skills of are offered.
const sources = computed(() => SOURCES.filter(option => !option.id || props.skills.some(skill => skill.source === option.id)))
const availableTags = computed(() => catalogTags(props.skills))
const filtered = computed(() => filterCatalog(props.skills, { query: props.query, tags: props.tags, source: props.source }))
const narrowed = computed(() => !!props.query.trim() || props.tags.length > 0 || !!props.source)
const countText = computed(() => (narrowed.value ? `${filtered.value.length} of ${props.skills.length}` : `${filtered.value.length} skill${filtered.value.length === 1 ? '' : 's'}`))

function toggleTag(tag: string) {
  emit('update:tags', props.tags.includes(tag) ? props.tags.filter(existing => existing !== tag) : [...props.tags, tag])
}
function clearFilters() {
  emit('update:query', '')
  emit('update:tags', [])
  emit('update:source', '')
}
function switchTitle(skill: CatalogSkill): string {
  if (!props.canToggle) return 'You may not change which skills this workspace uses.'
  return skill.enabled ? `Turn ${skill.name} off for this workspace` : `Turn ${skill.name} on for this workspace`
}
</script>

<template>
  <div class="ai-skill-catalog">
    <label class="ai-skill-catalog__search">
      <Search class="ai-skill-catalog__search-icon" :stroke-width="1.75" aria-hidden="true" />
      <input ref="searchInput" :value="query" type="search" class="k-input" placeholder="Search skills" aria-label="Search skills" @input="emit('update:query', ($event.target as HTMLInputElement).value)" />
      <button v-if="query" type="button" class="ai-skill-catalog__clear" aria-label="Clear skill search" @click="clearSearch"><X :size="14" :stroke-width="1.75" /></button>
    </label>
    <div v-if="sources.length > 2" class="ai-skill-catalog__filters" role="group" aria-label="Filter skills by source">
      <button v-for="option in sources" :key="option.id || 'all'" type="button" class="ai-choice-pill ai-skill-catalog__pill" :aria-pressed="source === option.id" @click="emit('update:source', option.id)">{{ option.label }}</button>
    </div>
    <div v-if="availableTags.length" class="ai-skill-catalog__filters" role="group" aria-label="Filter skills by tag">
      <button v-for="entry in availableTags" :key="entry.tag" type="button" class="ai-choice-pill ai-skill-catalog__pill" :aria-pressed="tags.includes(entry.tag)" :aria-label="`${entry.tag}, ${entry.count} skill${entry.count === 1 ? '' : 's'}`" @click="toggleTag(entry.tag)">
        {{ entry.tag }} <span class="ai-muted" aria-hidden="true">{{ entry.count }}</span>
      </button>
    </div>
    <div class="ai-skill-catalog__head">
      <h3>Skills</h3>
      <span>{{ countText }}</span>
    </div>
    <div v-if="loading && !skills.length" class="ai-skill-catalog__state" role="status"><Loader2 class="k-spin" :size="16" :stroke-width="1.75" aria-hidden="true" /> Loading skills…</div>
    <p v-else-if="!filtered.length" class="ai-skill-catalog__state" role="status">
      <template v-if="narrowed">No skills match. <button type="button" class="k-btn k-btn--text" @click="clearFilters">Clear the filters</button></template>
      <template v-else>{{ emptyText }}</template>
    </p>
    <ul v-else class="ai-skill-catalog__list" aria-label="Skills">
      <li v-for="skill in filtered" :key="skill.id" class="ai-skill-catalog__row" :class="{ 'is-off': !skill.enabled }">
        <button type="button" class="ai-skill-catalog__item" :disabled="busy" :aria-current="skill.id === selectedID ? 'true' : undefined" :aria-label="`${skill.name}, ${sourceLabel(skill)}, ${skill.enabled ? 'on' : 'off'}. Select to view details.`" @click="emit('select', skill)">
          <BookOpen class="ai-skill-catalog__icon" :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span class="ai-skill-catalog__text">
            <span class="ai-skill-catalog__name">{{ skill.name }}</span>
            <span class="ai-skill-catalog__description">{{ skill.description || 'No description provided.' }}</span>
            <span class="ai-skill-catalog__meta">
              <span class="k-badge k-badge--muted k-badge--label">{{ sourceLabel(skill) }}</span>
              <span v-if="skill.invalid" class="k-badge k-badge--warning k-badge--label">Does not parse</span>
              <span v-for="tag in skill.tags" :key="tag" class="ai-skill-tag">{{ tag }}</span>
              <span v-if="creditLine(skill.attribution)" class="ai-skill-credit">{{ creditLine(skill.attribution) }}</span>
            </span>
          </span>
          <ChevronRight class="ai-skill-catalog__chevron" :size="16" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button v-if="!skill.invalid" type="button" class="k-toggle ai-skill-catalog__switch" role="switch" :aria-checked="skill.enabled" :aria-label="`${skill.name} is ${skill.enabled ? 'on' : 'off'} for this workspace`" :title="switchTitle(skill)" :disabled="busy || !canToggle || togglingID === skill.id" :aria-busy="togglingID === skill.id || undefined" @click="emit('toggle', skill, !skill.enabled)">
          <span class="k-toggle__knob" />
        </button>
      </li>
    </ul>
  </div>
</template>
