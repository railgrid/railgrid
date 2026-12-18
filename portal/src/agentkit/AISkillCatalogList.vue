<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { Check, ChevronRight, Loader2, Plug, Search, X } from 'lucide-vue-next'
import type { AgentKitSkill } from './composer'
import { assistantSkillTags, filterAssistantSkills, toggleSkillTagQuery } from './composerSkillsSearch'
import { ensureAgentUIStyles } from './styles'

ensureAgentUIStyles()

export interface AgentKitSkillCatalogSourceOption {
  id: string
  label: string
}

const props = withDefaults(defineProps<{
  skills: AgentKitSkill[]
  query?: string
  tags?: string[]
  source?: string
  sources?: AgentKitSkillCatalogSourceOption[]
  selectedID?: string
  loading?: boolean
  busy?: boolean
  showStatus?: boolean
  detailPresentation?: 'inline' | 'dialog'
  variant?: 'catalog' | 'workbench'
  searchable?: boolean
  showHeader?: boolean
  title?: string
  headingLevel?: 'h2' | 'h3'
  emptyText?: string
  incomplete?: boolean
}>(), {
  query: '',
  tags: undefined,
  source: '',
  sources: undefined,
  selectedID: '',
  loading: false,
  busy: false,
  detailPresentation: 'inline',
  variant: 'catalog',
  showStatus: true,
  searchable: true,
  showHeader: true,
  title: 'Installed',
  headingLevel: 'h3',
  emptyText: 'No skills are available yet.',
  incomplete: false,
})

const emit = defineEmits<{
  'update:query': [query: string]
  'update:tags': [tags: string[]]
  'update:source': [source: string]
  select: [skill: AgentKitSkill]
}>()

const searchInput = ref<HTMLInputElement | null>(null)
function clearSearch() { emit('update:query', ''); searchInput.value?.focus() }

const filteredSkills = computed(() => {
  const base = filterAssistantSkills(props.skills, props.query)
  const withSource = props.source
    ? base.filter((skill) => (skill as { source?: string }).source === props.source || skill.scope === props.source)
    : base
  if (!props.tags?.length) return withSource
  const requiredTags = props.tags.map((tag) => tag.toLowerCase())
  return withSource.filter((skill) => {
    const skillTags = (skill.tags ?? []).map((t) => t.toLowerCase())
    return requiredTags.every((tag) => skillTags.includes(tag))
  })
})
const tags = computed(() => assistantSkillTags(props.skills))
const tagCounts = computed(() => {
  const counts = new Map<string, number>()
  for (const skill of props.skills) {
    const seen = new Set<string>()
    for (const rawTag of skill.tags ?? []) {
      const normalized = rawTag.toLowerCase()
      if (!normalized || seen.has(normalized)) continue
      seen.add(normalized)
      counts.set(normalized, (counts.get(normalized) ?? 0) + 1)
    }
  }
  return counts
})
const activeTags = computed(() => {
  if (props.tags !== undefined) return new Set(props.tags.map((tag) => tag.toLowerCase()))
  return new Set(props.query.toLowerCase().split(/\s+/).filter((term) => term.length > 1 && term.startsWith('#')).map((term) => term.slice(1)))
})
const narrowed = computed(() => !!props.query.trim() || Boolean(props.tags?.length) || !!props.source)
function onTagClick(tag: string): void {
  const normalized = tag.toLowerCase()
  const next = (props.tags ?? []).some((existing) => existing.toLowerCase() === normalized)
    ? (props.tags ?? []).filter((existing) => existing.toLowerCase() !== normalized)
    : [...(props.tags ?? []), normalized]
  emit('update:tags', next)
}
const displayQuery = computed(() => {
  const characters = Array.from(props.query.trim())
  return characters.length > 80 ? `${characters.slice(0, 80).join('')}…` : characters.join('')
})
const countText = computed(() => {
  if (props.incomplete) return `${filteredSkills.value.length} ${narrowed.value ? 'shown' : 'listed'}`
  return `${filteredSkills.value.length} skill${filteredSkills.value.length === 1 ? '' : 's'}`
})
const emptyMessage = computed(() => {
  if (!props.incomplete) return props.emptyText
  if (props.query.trim()) return `No listed skills match “${displayQuery.value}”. Clear the search to review listed skills.`
  return 'No skills were listed in this response. Review the warnings or retry.'
})
</script>

<template>
  <div class="k-ai-skill-catalog">
    <label v-if="searchable" class="k-ai-search k-ai-search--clearable">
      <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
      <input
        ref="searchInput"
        :value="query"
        type="search"
        class="k-input k-ai-search__input"
        placeholder="Search skills"
        aria-label="Search skills"
        @input="emit('update:query', ($event.target as HTMLInputElement).value)"
      />
      <button
        v-if="query"
        type="button"
        class="k-agentkit-touch-target k-ai-search__clear"
        aria-label="Clear skill search"
        @click="clearSearch"
      >
        <X class="k-ai-skill-catalog__clear-icon" :stroke-width="1.75" />
      </button>
    </label>

    <div v-if="sources && sources.length > 2" class="k-ai-skill-catalog__filters" role="group" aria-label="Filter skills by source">
      <button
        v-for="option in sources"
        :key="option.id || 'all'"
        type="button"
        class="k-ai-skill-catalog__pill"
        :class="{ 'is-active': source === option.id }"
        :aria-pressed="source === option.id"
        @click="emit('update:source', option.id)"
      >{{ option.label }}</button>
    </div>

    <div v-if="tags.length && (searchable || props.tags !== undefined)" class="k-ai-skill-catalog__filters" role="group" aria-label="Filter skills by tag">
      <button
        v-for="tag in tags"
        :key="tag"
        type="button"
        class="k-ai-skill-catalog__pill"
        :class="{ 'is-active': activeTags.has(tag) }"
        :aria-pressed="activeTags.has(tag)"
        :aria-label="props.tags !== undefined ? `${tag}, ${tagCounts.get(tag) ?? 0} skill${(tagCounts.get(tag) ?? 0) === 1 ? '' : 's'}` : undefined"
        @click="props.tags !== undefined ? onTagClick(tag) : emit('update:query', toggleSkillTagQuery(query, tag))"
      >
        {{ tag }}
        <span v-if="props.tags !== undefined" class="k-ai-skill-catalog__pill-count" aria-hidden="true">{{ tagCounts.get(tag) ?? 0 }}</span>
      </button>
    </div>

    <span class="k-ai-sr-only" role="status" aria-live="polite">{{ loading && skills.length ? 'Refreshing skills…' : '' }}</span>
    <div class="k-ai-skill-catalog__region" :aria-busy="loading ? 'true' : undefined">
      <div v-if="showHeader" class="k-ai-skill-catalog__head">
        <component :is="headingLevel" class="k-ai-skill-catalog__head-title">{{ title }}</component>
        <span class="k-ai-skill-catalog__head-count">{{ countText }}</span>
      </div>
      <div v-if="loading && !skills.length" class="k-ai-skill-catalog__state" :class="variant === 'catalog' ? 'k-ai-skill-catalog__state--catalog' : ''" role="status">
        <Loader2 class="k-ai-skill-catalog__state-spinner k-ai-spin" :stroke-width="1.75" aria-hidden="true" />
        Loading skills…
      </div>
      <div v-else-if="!filteredSkills.length" class="k-ai-skill-catalog__state k-ai-skill-catalog__state--empty" :class="variant === 'catalog' ? 'k-ai-skill-catalog__state--catalog' : ''" role="status">
        <Plug v-if="variant === 'catalog'" class="k-ai-skill-catalog__state-icon" :stroke-width="1.5" aria-hidden="true" />
        <span class="k-ai-skill-catalog__state-text">
          <slot name="empty" :narrowed="narrowed">
            {{ query.trim() && !incomplete
              ? `No skills match “${displayQuery}”. Clear the search to see all skills.`
              : narrowed && !incomplete
                ? 'No skills match the active filters.'
                : emptyMessage }}
          </slot>
        </span>
      </div>
      <ul v-else class="k-ai-skill-catalog__list" :class="variant === 'workbench' ? 'k-ai-skill-catalog__list--workbench' : 'k-ai-skill-catalog__list--catalog'" aria-label="Installed skills">
        <li
          v-for="skill in filteredSkills"
          :key="skill.id"
          :class="$slots['row-after'] ? ['k-ai-skill-catalog__row', { 'is-off': skill.enabled === false }] : 'k-ai-skill-catalog__item-wrap'"
        >
          <button
            type="button"
            class="k-agentkit-touch-target k-ai-skill-catalog__item"
            :class="variant === 'workbench' ? 'k-ai-skill-catalog__item--workbench' : 'k-ai-skill-catalog__item--catalog'"
            :disabled="busy"
            :data-skill-open="skill.id"
            :aria-current="skill.id === selectedID ? 'true' : undefined"
            :aria-label="`${skill.name}${skill.pinned ? ', Pinned' : ''}${showStatus ? (skill.enabled === false ? ', Disabled' : ', Enabled') : ''}. Select to view details.`"
            :aria-haspopup="detailPresentation === 'dialog' ? 'dialog' : undefined"
            @click="emit('select', skill)"
          >
            <span class="k-ai-skill-catalog__icon" :class="variant === 'workbench' ? 'k-ai-skill-catalog__icon--workbench' : 'k-ai-skill-catalog__icon--catalog'">
              <slot name="item-icon" :skill="skill">
                <Plug class="k-ai-skill-catalog__icon-svg" :stroke-width="1.75" aria-hidden="true" />
              </slot>
            </span>
            <span class="k-ai-skill-catalog__body">
              <span class="k-ai-skill-catalog__name">{{ skill.name }}</span>
              <span class="k-ai-skill-catalog__description">{{ skill.description || 'No description provided.' }}</span>
              <span class="k-ai-skill-catalog__meta">
                <slot name="item-meta" :skill="skill">
                  <span>{{ skill.scope }}</span><span aria-hidden="true">·</span>
                  <code class="k-ai-skill-catalog__code" :title="skill.packageName || skill.id">{{ skill.packageName || skill.id }}</code>
                  <template v-if="skill.pinned"><span aria-hidden="true">·</span><span>Pinned</span></template>
                  <template v-if="skill.tags?.length"><span aria-hidden="true">·</span><span class="k-ai-skill-catalog__tags">{{ skill.tags.join(', ') }}</span></template>
                </slot>
              </span>
            </span>
            <template v-if="variant === 'workbench'">
              <span v-if="showStatus" class="k-ai-skill-catalog__status-text" aria-hidden="true">{{ skill.enabled === false ? 'Disabled' : 'Enabled' }}</span>
              <ChevronRight class="k-ai-skill-catalog__chevron" :stroke-width="1.75" aria-hidden="true" />
            </template>
            <Check v-else-if="showStatus && skill.enabled !== false" class="k-ai-skill-catalog__status-icon" :stroke-width="1.75" aria-label="Enabled" />
            <span v-else-if="showStatus" class="k-ai-skill-catalog__status-dot" aria-label="Disabled" />
          </button>
          <slot name="row-after" :skill="skill" />
        </li>
      </ul>
    </div>
  </div>
</template>
