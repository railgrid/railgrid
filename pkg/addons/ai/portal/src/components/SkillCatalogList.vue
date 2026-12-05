<!-- Ported from v1's canonical provider-sdk/agentkit-vue/AISkillCatalogList.vue
     ("workbench" variant): a searchable list of skills, one selectable. Its
     Tailwind utilities are classes in style.css. -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { BookOpen, ChevronRight, Loader2, Search, X } from 'lucide-vue-next'

export interface CatalogSkill {
  id: string
  name: string
  description?: string
  packageName: string
}

const props = withDefaults(defineProps<{
  skills: CatalogSkill[]
  query?: string
  selectedID?: string
  loading?: boolean
  busy?: boolean
  title?: string
  emptyText?: string
}>(), { query: '', selectedID: '', loading: false, busy: false, title: 'Workspace skills', emptyText: 'No skills yet.' })

const emit = defineEmits<{ 'update:query': [query: string]; select: [skill: CatalogSkill] }>()

const searchInput = ref<HTMLInputElement | null>(null)
function clearSearch() { emit('update:query', ''); searchInput.value?.focus() }

const filtered = computed(() => {
  const needle = props.query.trim().toLowerCase()
  if (!needle) return props.skills
  return props.skills.filter(skill => [skill.name, skill.description ?? '', skill.packageName].some(value => value.toLowerCase().includes(needle)))
})
const countText = computed(() => `${filtered.value.length} skill${filtered.value.length === 1 ? '' : 's'}`)
</script>

<template>
  <div class="ai-skill-catalog">
    <label class="ai-skill-catalog__search">
      <Search class="ai-skill-catalog__search-icon" :stroke-width="1.75" aria-hidden="true" />
      <input ref="searchInput" :value="query" type="search" class="k-input" placeholder="Search skills" aria-label="Search skills" @input="emit('update:query', ($event.target as HTMLInputElement).value)" />
      <button v-if="query" type="button" class="ai-skill-catalog__clear" aria-label="Clear skill search" @click="clearSearch"><X :size="14" :stroke-width="1.75" /></button>
    </label>
    <div class="ai-skill-catalog__head">
      <h3>{{ title }}</h3>
      <span>{{ countText }}</span>
    </div>
    <div v-if="loading && !skills.length" class="ai-skill-catalog__state" role="status"><Loader2 class="k-spin" :size="16" :stroke-width="1.75" aria-hidden="true" /> Loading skills…</div>
    <p v-else-if="!filtered.length" class="ai-skill-catalog__state" role="status">{{ query.trim() ? `No skills match “${query.trim().slice(0, 80)}”. Clear the search to see all skills.` : emptyText }}</p>
    <ul v-else class="ai-skill-catalog__list" aria-label="Skills">
      <li v-for="skill in filtered" :key="skill.id">
        <button type="button" class="ai-skill-catalog__item" :disabled="busy" :aria-current="skill.id === selectedID ? 'true' : undefined" :aria-label="`${skill.name}. Select to view details.`" @click="emit('select', skill)">
          <BookOpen class="ai-skill-catalog__icon" :size="16" :stroke-width="1.75" aria-hidden="true" />
          <span class="ai-skill-catalog__text">
            <span class="ai-skill-catalog__name">{{ skill.name }}</span>
            <span class="ai-skill-catalog__description">{{ skill.description || 'No description provided.' }}</span>
            <code class="ai-skill-catalog__package">{{ skill.packageName }}</code>
          </span>
          <ChevronRight class="ai-skill-catalog__chevron" :size="16" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </li>
    </ul>
  </div>
</template>
