<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowLeft, Boxes, ChevronRight, ClipboardList, Hash, Loader2, MessageSquarePlus, Plug, Search, Terminal, TriangleAlert } from 'lucide-vue-next'
import AISkillIcon from './AISkillIcon.vue'
import { useAnchoredPopover } from '../portalkit/useAnchoredPopover'
import { resolveSkillVisual } from './skillIcons'
import { agentKitResourceSelectionKey, buildAgentKitDirectPaletteSections, filterAgentKitSlashCommands, type AgentKitContextResource, type AgentKitResourceDiscoveryResult, type AgentKitResourceGroup, type AgentKitResourceInstance, type AgentKitResourceProvider, type AgentKitSkill, type AgentKitSlashCommand } from './composer'
import { filterAssistantSkills } from './composerSkillsSearch'

type PaletteView = 'commands' | 'skills' | 'providers' | 'resources'
const emptyClass = 'k-ai-command-palette__empty'
const optionClass = 'k-agentkit-touch-target k-ai-command-palette__option'

const props = withDefaults(defineProps<{
  open: boolean
  anchor?: HTMLElement | null
  commandQuery: string
  preserveComposerFocus?: boolean
  commands: AgentKitSlashCommand[]
  resourceProviders: AgentKitResourceProvider[]
  discoverResources: (provider: AgentKitResourceProvider) => Promise<AgentKitResourceDiscoveryResult>
  skills: AgentKitSkill[]
  selectedSkillIDs: string[]
  selectedResources: AgentKitContextResource[]
  manageSkillsLabel?: string
}>(), {
  commands: () => [
    { id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' },
    { id: 'resource', label: 'Resource', description: 'Reference a provider resource' },
  ],
  resourceProviders: () => [],
  discoverResources: async () => ({ groups: [], warnings: [] }),
})

const emit = defineEmits<{
  close: [restoreFocus?: boolean]
  selectSkill: [skill: AgentKitSkill]
  selectResource: [resource: AgentKitContextResource]
  selectMode: [mode: string]
  invokeCommand: [command: AgentKitSlashCommand]
  manageSkills: []
}>()

const view = ref<PaletteView>('commands')
const query = ref('')
const activeIndex = ref(0)
const searchRef = ref<HTMLInputElement | null>(null)
const listboxRef = ref<HTMLElement | null>(null)
const desktopViewport = ref(false)
const selectedProviderName = ref('')
const hoveredSkillIndex = ref<number | null>(null)
const previewVisible = ref(false)
const previewStyle = ref<Record<string, string>>({})
const resourceGroups = ref<AgentKitResourceGroup[]>([])
const resourceWarnings = ref<string[]>([])
const resourceLoading = ref(false)
let resourceLoadSerial = 0
let focusing = false
let committing = false
let focusSerial = 0
let alive = true
let paletteOpener: HTMLElement | null = null
let externalFocusOwner: HTMLElement | null = null
const externalOwnerAttributes = new Map<string, string | null>()
const listboxID = crypto.randomUUID()
const externalARIAAttributes = ['role', 'aria-multiline', 'aria-autocomplete', 'aria-controls', 'aria-expanded', 'aria-haspopup', 'aria-activedescendant'] as const
const {
  open: positionTrackingOpen,
  triggerRef: anchorRef,
  panelRef,
  panelStyle,
  updatePosition,
} = useAnchoredPopover({ width: 420, gap: 6, viewportMargin: 8, align: 'start', placement: 'top', matchTriggerWidth: true })
const anchoredPanelStyle = computed<Record<string, string>>(() => ({
  position: panelStyle.value.position || 'fixed',
  top: panelStyle.value.top || '',
  left: panelStyle.value.left || '',
  ...(panelStyle.value.width ? { width: panelStyle.value.width } : {}),
  maxWidth: panelStyle.value.maxWidth || '',
}))

const providers = computed(() => {
  const normalized = query.value.trim().toLowerCase()
  if (!normalized) return props.resourceProviders
  return props.resourceProviders.filter((provider) => `${provider.displayName} ${provider.name}`.toLowerCase().includes(normalized))
})
const selectedProvider = computed(() => props.resourceProviders.find((provider) => provider.name === selectedProviderName.value))
const actionCommands = computed(() => props.commands.filter((command) => command.action === true))
const hasSkillCommand = computed(() => props.commands.some((command) => command.id === 'skill'))
const directSkillsMode = computed(() => props.commands.length > 0 && props.commands.every((command) => command.id === 'skill' || command.action === true))
const commands = computed(() => filterAgentKitSlashCommands(props.commandQuery, props.commands))
const effectiveSkillQuery = computed(() => (directSkillsMode.value && props.preserveComposerFocus ? props.commandQuery : query.value))
const filteredActionCommands = computed(() => (directSkillsMode.value ? filterAgentKitSlashCommands(effectiveSkillQuery.value, actionCommands.value) : []))
const skills = computed(() => (hasSkillCommand.value || !directSkillsMode.value
  ? filterAssistantSkills(props.skills.filter((skill) => skill.enabled !== false), effectiveSkillQuery.value)
  : []))
const directPaletteSections = computed(() => buildAgentKitDirectPaletteSections(
  actionCommands.value,
  filteredActionCommands.value,
  skills.value,
))
const resources = computed(() => {
  const normalized = query.value.trim().toLowerCase()
  return resourceGroups.value.flatMap((group) => group.items.map((item) => ({ item, kind: group.type.kind })))
    .filter(({ item, kind }) => !normalized || `${kind} ${item.resourceRef.name}`.toLowerCase().includes(normalized))
})
const optionCount = computed(() => {
  if (view.value === 'commands') return commands.value.length
  if (view.value === 'skills') return directPaletteSections.value.entries.length
  if (view.value === 'providers') return providers.value.length
  return resources.value.length
})
const activeOptionID = computed(() => optionCount.value ? optionID(activeIndex.value) : undefined)
const previewSkillIndex = computed(() => {
  if (!props.open || view.value !== 'skills' || !desktopViewport.value) return null
  if (hoveredSkillIndex.value !== null && skills.value[hoveredSkillIndex.value]) return hoveredSkillIndex.value
  const activeSkillOffset = activeIndex.value - directPaletteSections.value.skillStartIndex
  return activeSkillOffset >= 0 && activeSkillOffset < skills.value.length && skills.value[activeSkillOffset]
    ? activeSkillOffset
    : null
})
const previewSkill = computed(() => previewSkillIndex.value !== null ? skills.value[previewSkillIndex.value] ?? null : null)
const selectedResourceKeys = computed(() => new Set(props.selectedResources.map(agentKitResourceSelectionKey)))
// Keep the live region mounted while the palette is open so changes are
// announced, including the asynchronous transition from loading to empty.
const readStatus = computed(() => {
  if (view.value === 'commands' && !commands.value.length) return 'No commands match.'
  if (view.value === 'skills' && !optionCount.value) return actionCommands.value.length ? 'No matching results.' : 'No enabled skills match.'
  if (view.value === 'providers' && !providers.value.length) return 'No Ready providers publish usable actions.'
  if (view.value === 'resources') {
    if (resourceLoading.value) return 'Loading resources…'
    if (!resources.value.length) return 'No accessible resources match.'
  }
  return ''
})

watch(() => props.open, (open) => {
  if (!open) {
    positionTrackingOpen.value = false
    releaseExternalFocusOwner()
    paletteOpener = null
    return
  }
  paletteOpener = document.activeElement instanceof HTMLElement ? document.activeElement : null
  anchorRef.value = props.anchor?.isConnected ? props.anchor : paletteOpener
  positionTrackingOpen.value = true
  view.value = directSkillsMode.value ? 'skills' : 'commands'
  query.value = ''
  activeIndex.value = 0
  hoveredSkillIndex.value = null
  previewVisible.value = false
  selectedProviderName.value = ''
  resourceGroups.value = []
  resourceWarnings.value = []
  resourceLoadSerial++
  resourceLoading.value = false
  void focusCurrentOwner()
})
watch(() => props.anchor, anchor => {
  if (!props.open || !anchor?.isConnected) return
  anchorRef.value = anchor
  void nextTick(updatePosition)
})
watch([view, query, () => props.commandQuery, optionCount], () => {
  hoveredSkillIndex.value = null
  activeIndex.value = 0
  while (activeIndex.value < optionCount.value - 1 && optionDisabled(activeIndex.value)) activeIndex.value++
})
watch(activeOptionID, () => syncExternalActiveOption())

function updatePreviewPosition() {
  if (!props.open || view.value !== 'skills' || !desktopViewport.value || previewSkillIndex.value === null || !previewSkill.value) {
    previewVisible.value = false
    return
  }
  const panelRect = panelRef.value?.getBoundingClientRect()
  if (!panelRect || panelRect.width === 0) {
    previewVisible.value = false
    return
  }
  const PREVIEW_WIDTH = 280
  const GAP = 8
  const MARGIN = 12
  const ESTIMATED_HEIGHT = 220
  const rightSpace = window.innerWidth - panelRect.right - GAP - MARGIN
  const leftSpace = panelRect.left - GAP - MARGIN
  let left: number | null = null
  if (rightSpace >= PREVIEW_WIDTH) left = panelRect.right + GAP
  else if (leftSpace >= PREVIEW_WIDTH) left = panelRect.left - GAP - PREVIEW_WIDTH
  if (left === null) {
    previewVisible.value = false
    return
  }
  const rowEl = document.getElementById(optionID(directPaletteSections.value.skillStartIndex + previewSkillIndex.value))
  const anchorTop = rowEl?.getBoundingClientRect().top ?? panelRect.top
  const maxTop = Math.max(MARGIN, window.innerHeight - ESTIMATED_HEIGHT - MARGIN)
  const top = Math.max(MARGIN, Math.min(anchorTop, maxTop))
  previewStyle.value = {
    top: `${Math.round(top)}px`,
    left: `${Math.round(left)}px`,
    width: `${PREVIEW_WIDTH}px`,
  }
  previewVisible.value = true
}

watch(
  [() => props.open, view, previewSkillIndex, previewSkill, desktopViewport, panelStyle],
  () => {
    void nextTick(updatePreviewPosition)
  },
  { flush: 'post' },
)

function releaseExternalFocusOwner() {
  if (!externalFocusOwner) return
  externalFocusOwner.removeEventListener('keydown', handleKeydown, true)
  externalFocusOwner.removeEventListener('focusout', handleFocusOut)
  for (const attribute of externalARIAAttributes) {
    const previous = externalOwnerAttributes.get(attribute)
    if (previous === null || previous === undefined) externalFocusOwner.removeAttribute(attribute)
    else externalFocusOwner.setAttribute(attribute, previous)
  }
  externalOwnerAttributes.clear()
  externalFocusOwner = null
}

function syncExternalActiveOption() {
  if (!externalFocusOwner) return
  if (activeOptionID.value) externalFocusOwner.setAttribute('aria-activedescendant', activeOptionID.value)
  else externalFocusOwner.removeAttribute('aria-activedescendant')
}

function bindExternalFocusOwner(owner: HTMLElement) {
  releaseExternalFocusOwner()
  externalFocusOwner = owner
  for (const attribute of externalARIAAttributes) externalOwnerAttributes.set(attribute, owner.getAttribute(attribute))
  owner.setAttribute('role', 'combobox')
  owner.removeAttribute('aria-multiline')
  owner.setAttribute('aria-autocomplete', 'list')
  owner.setAttribute('aria-controls', listboxID)
  owner.setAttribute('aria-expanded', 'true')
  owner.setAttribute('aria-haspopup', 'listbox')
  syncExternalActiveOption()
  owner.addEventListener('keydown', handleKeydown, true)
  owner.addEventListener('focusout', handleFocusOut)
}

async function focusCurrentOwner() {
  const serial = ++focusSerial
  focusing = true
  releaseExternalFocusOwner()
  await nextTick()
  focusing = false
  if (!alive || !props.open || serial !== focusSerial) return
  const externalDirectSkills = directSkillsMode.value && props.preserveComposerFocus && view.value === 'skills'
  if (view.value !== 'commands' && !externalDirectSkills) {
    searchRef.value?.focus({ preventScroll: true })
    return
  }
  if (props.preserveComposerFocus && paletteOpener?.isConnected) {
    bindExternalFocusOwner(paletteOpener)
    paletteOpener.focus({ preventScroll: true })
    return
  }
  listboxRef.value?.focus({ preventScroll: true })
}

function hoverOption(index: number) {
  hoveredSkillIndex.value = null
  if (!optionDisabled(index)) activeIndex.value = index
}
function hoverSkillOption(skillIndex: number, optionIndex: number) {
  hoveredSkillIndex.value = skillIndex
  if (!optionDisabled(optionIndex)) activeIndex.value = optionIndex
}
function skillBadge(skill: AgentKitSkill): string {
  return resolveSkillVisual(skill).badge || ''
}

function optionID(index: number): string { return `${listboxID}-${view.value}-${index}` }

function optionDisabled(index: number): boolean {
  if (view.value === 'skills') {
    const entry = directPaletteSections.value.entries[index]
    if (!entry || entry.kind !== 'skill') return false
    return props.selectedSkillIDs.includes(entry.skill.id) || props.selectedSkillIDs.length >= 8
  }
  if (view.value === 'resources') {
    const resource = resources.value[index]?.item
    return !resource || selectedResourceKeys.value.has(agentKitResourceSelectionKey(resource)) || props.selectedResources.length >= 8
  }
  return false
}

function moveActive(delta: number) {
  hoveredSkillIndex.value = null
  const count = optionCount.value
  if (!count) return
  let next = activeIndex.value
  for (let attempts = 0; attempts < count; attempts++) {
    next = (next + delta + count) % count
    if (!optionDisabled(next)) break
  }
  activeIndex.value = next
  nextTick(() => document.getElementById(activeOptionID.value ?? '')?.scrollIntoView({ block: 'nearest' }))
}

function enterView(next: PaletteView) {
  view.value = next
  query.value = ''
  void focusCurrentOwner()
}

function commitSelection(commit: () => void, restoreFocus = true) {
  committing = true
  focusing = true
  try { commit(); emit('close', restoreFocus) }
  finally { focusing = false; committing = false }
}

function chooseCommand(command: AgentKitSlashCommand) {
  if (command.id === 'skill') return enterView('skills')
  if (command.id === 'resource') return enterView('providers')
  if (command.inline) return commitSelection(() => emit('invokeCommand', command), true)
  if (command.action) return commitSelection(() => emit('invokeCommand', command), false)
  commitSelection(() => emit('selectMode', command.id))
}

async function chooseProvider(providerName: string) {
  const provider = props.resourceProviders.find((candidate) => candidate.name === providerName)
  if (!provider) return
  selectedProviderName.value = provider.name
  enterView('resources')
  const serial = ++resourceLoadSerial
  resourceLoading.value = true
  resourceGroups.value = []
  resourceWarnings.value = []
  let result: AgentKitResourceDiscoveryResult
  try { result = await props.discoverResources(provider) }
  catch { result = { groups: [], warnings: ['Resources unavailable. Go back to retry.'] } }
  if (serial !== resourceLoadSerial || selectedProviderName.value !== provider.name) return
  resourceGroups.value = result.groups
  resourceWarnings.value = result.warnings
  resourceLoading.value = false
}

function chooseSkill(skill: AgentKitSkill) {
  if (props.selectedSkillIDs.includes(skill.id) || props.selectedSkillIDs.length >= 8) return
  commitSelection(() => emit('selectSkill', skill))
}

function chooseResource(resource: AgentKitResourceInstance) {
  if (selectedResourceKeys.value.has(agentKitResourceSelectionKey(resource)) || props.selectedResources.length >= 8) return
  commitSelection(() => emit('selectResource', { provider: resource.provider, resourceRef: resource.resourceRef }))
}

function activateCurrent() {
  if (optionDisabled(activeIndex.value)) return
  if (view.value === 'commands') return commands.value[activeIndex.value] && chooseCommand(commands.value[activeIndex.value])
  if (view.value === 'skills') {
    const entry = directPaletteSections.value.entries[activeIndex.value]
    if (!entry) return
    if (entry.kind === 'command') chooseCommand(entry.command)
    else chooseSkill(entry.skill)
    return
  }
  if (view.value === 'providers') return providers.value[activeIndex.value] && void chooseProvider(providers.value[activeIndex.value].name)
  if (resources.value[activeIndex.value]) chooseResource(resources.value[activeIndex.value].item)
}

function back() {
  resourceLoadSerial++
  resourceLoading.value = false
  if (view.value === 'resources') return enterView('providers')
  if (view.value === 'skills' && directSkillsMode.value) return emit('close')
  if (view.value === 'skills' || view.value === 'providers') return enterView('commands')
  emit('close')
}

function handleFocusOut(event: FocusEvent) {
  const target = event.relatedTarget
  if (!props.open || committing || target instanceof Node && (panelRef.value?.contains(target) || target === externalFocusOwner)) return
  // A null target can be the transient gap while a view is being replaced.
  // A concrete outside target is a deliberate move, even during that gap.
  if (focusing && !(target instanceof Node)) return
  focusSerial++
  emit('close', false)
}

function isEditableKeyboardOwner(target: EventTarget | null): boolean {
  return target instanceof HTMLElement && (
    target instanceof HTMLInputElement
    || target instanceof HTMLTextAreaElement
    || target.isContentEditable
  )
}

function handleKeydown(event: KeyboardEvent) {
  if (!props.open || event.isComposing || event.keyCode === 229) return
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    event.preventDefault()
    event.stopPropagation()
    moveActive(event.key === 'ArrowDown' ? 1 : -1)
  } else if (event.key === 'Home' || event.key === 'End') {
    // Home and End move the caret in the filter and slash composer. Only use
    // them for listbox navigation when the non-editable listbox owns focus.
    if (isEditableKeyboardOwner(event.currentTarget)) return
    event.preventDefault()
    event.stopPropagation()
    activeIndex.value = event.key === 'Home' ? 0 : Math.max(0, optionCount.value - 1)
    if (optionDisabled(activeIndex.value)) moveActive(event.key === 'Home' ? 1 : -1)
  } else if (event.key === 'Enter') {
    event.preventDefault()
    event.stopPropagation()
    activateCurrent()
  } else if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    back()
  }
}

let viewportQuery: MediaQueryList | null = null
function onViewportChange(event: MediaQueryListEvent | MediaQueryList): void {
  desktopViewport.value = event.matches
}

onMounted(() => {
  if (typeof window.matchMedia === 'function') {
    viewportQuery = window.matchMedia('(min-width: 768px)')
    onViewportChange(viewportQuery)
    viewportQuery.addEventListener?.('change', onViewportChange)
  } else {
    desktopViewport.value = false
  }
  if (props.open) {
    paletteOpener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    anchorRef.value = props.anchor?.isConnected ? props.anchor : paletteOpener
    positionTrackingOpen.value = true
    view.value = directSkillsMode.value ? 'skills' : 'commands'
    void focusCurrentOwner()
  }
})
onBeforeUnmount(() => {
  alive = false
  viewportQuery?.removeEventListener?.('change', onViewportChange)
  resourceLoadSerial++
  releaseExternalFocusOwner()
})
</script>

<template>
  <Teleport to="body">
    <div v-if="open" class="k-ai-command-palette-backdrop" @mousedown.self="emit('close')">
    <section
      ref="panelRef"
      :style="desktopViewport ? anchoredPanelStyle : undefined"
      class="k-ai-command-palette-panel"
      @focusout="handleFocusOut"
      @keydown.esc="handleKeydown"
      :role="preserveComposerFocus && (view === 'commands' || directSkillsMode) ? undefined : 'dialog'"
      :aria-label="preserveComposerFocus && (view === 'commands' || directSkillsMode) ? undefined : 'Assistant slash commands'"
    >
      <header v-if="!(preserveComposerFocus && (view === 'commands' || directSkillsMode))" class="k-ai-command-palette__header">
        <button v-if="view !== 'commands' && !directSkillsMode" type="button" class="k-agentkit-touch-target k-ai-command-palette__back" aria-label="Back" @click="back">
          <ArrowLeft class="k-ai-command-palette__back-icon" :stroke-width="1.75" />
        </button>
        <div class="k-ai-command-palette__heading-wrap">
          <div class="k-ai-command-palette__heading">
            {{ view === 'commands' ? 'Commands' : view === 'skills' ? 'Attach a skill' : view === 'providers' ? 'Choose a provider' : selectedProvider?.displayName || 'Choose a resource' }}
          </div>
        </div>
      </header>

      <div v-if="view !== 'commands' && !(directSkillsMode && preserveComposerFocus)">
        <label class="k-ai-command-palette__filter">
          <span class="k-ai-sr-only">Filter</span>
          <span class="k-ai-search k-ai-search--compact">
            <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
            <input
              ref="searchRef"
              v-model="query"
              role="combobox"
              aria-autocomplete="list"
              :aria-controls="listboxID"
              aria-expanded="true"
              aria-haspopup="listbox"
              :aria-activedescendant="activeOptionID"
              class="k-input k-ai-search__input"
              :placeholder="view === 'skills' ? 'Filter skills…' : view === 'providers' ? 'Providers' : 'Resources'"
              @keydown="handleKeydown"
            />
          </span>
        </label>
      </div>

      <span class="k-ai-sr-only" role="status" aria-live="polite">{{ readStatus }}</span>
      <div
        :id="listboxID"
        ref="listboxRef"
        class="k-ai-command-palette__list"
        role="listbox"
        :aria-label="view === 'commands' ? 'Assistant commands' : view === 'skills' ? 'Enabled skills' : view === 'providers' ? 'Providers' : 'Resources'"
        :tabindex="(view === 'commands' || (directSkillsMode && view === 'skills')) && !preserveComposerFocus ? 0 : -1"
        :aria-activedescendant="(view === 'commands' || (directSkillsMode && view === 'skills')) && !preserveComposerFocus ? activeOptionID : undefined"
        @mouseleave="hoveredSkillIndex = null"
        @keydown="handleKeydown"
      >
        <template v-if="view === 'commands'">
          <p v-if="!commands.length" :class="emptyClass" aria-hidden="true">No commands match.</p>
          <button v-for="(command, index) in commands" :id="optionID(index)" :key="command.id" type="button" role="option" tabindex="-1" :aria-selected="activeIndex === index" :class="[optionClass, { 'is-active': activeIndex === index }]" @mousedown.prevent @mouseenter="hoverOption(index)" @click="chooseCommand(command)">
            <Plug v-if="command.id === 'skill'" class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <Boxes v-else-if="command.id === 'resource'" class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <Terminal v-else-if="command.icon === 'harness'" class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <ClipboardList v-else class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <span class="k-ai-command-palette__option-title">{{ command.id }}</span>
            <span class="k-ai-command-palette__option-desc">{{ command.description }}</span>
            <span v-if="command.active" class="k-ai-command-palette__option-badge k-ai-command-palette__option-badge--accent">Active</span>
            <span v-else-if="command.badge" class="k-ai-command-palette__option-badge">{{ command.badge }}</span>
            <ChevronRight v-if="command.id === 'skill' || command.id === 'resource'" class="k-ai-command-palette__option-chevron" :stroke-width="1.75" />
          </button>
        </template>

        <template v-else-if="view === 'skills'">
          <div
            v-if="directPaletteSections.showRailgridHeader"
            class="k-ai-command-palette__section-label"
            data-testid="palette-section-railgrid"
          >Railgrid</div>
          <button
            v-for="(command, index) in directPaletteSections.railgridCommands"
            :id="optionID(index)"
            :key="`cmd:railgrid:${command.id}`"
            type="button"
            role="option"
            tabindex="-1"
            :aria-selected="activeIndex === index"
            :class="[optionClass, { 'is-active': activeIndex === index }]"
            @mousedown.prevent
            @mouseenter="hoverOption(index)"
            @click="chooseCommand(command)"
          >
            <MessageSquarePlus v-if="command.icon === 'side-question'" class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <Terminal v-else-if="command.icon === 'harness'" class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <ClipboardList v-else class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <span class="k-ai-command-palette__option-title k-ai-command-palette__option-title--accent">{{ command.label }}</span>
            <span class="k-ai-command-palette__option-desc">{{ command.description }}</span>
            <span v-if="command.active" class="k-ai-command-palette__option-badge k-ai-command-palette__option-badge--accent">Active</span>
            <span v-else-if="command.badge" class="k-ai-command-palette__option-badge">{{ command.badge }}</span>
          </button>
          <button
            v-for="(skill, index) in directPaletteSections.skills"
            :id="optionID(directPaletteSections.skillStartIndex + index)"
            :key="skill.id"
            type="button"
            role="option"
            tabindex="-1"
            :aria-selected="activeIndex === directPaletteSections.skillStartIndex + index"
            :aria-disabled="optionDisabled(directPaletteSections.skillStartIndex + index)"
            :disabled="optionDisabled(directPaletteSections.skillStartIndex + index)"
            :class="[optionClass, { 'is-active': activeIndex === directPaletteSections.skillStartIndex + index }]"
            @mousedown.prevent
            @mouseenter="hoverSkillOption(index, directPaletteSections.skillStartIndex + index)"
            @click="chooseSkill(skill)"
          >
            <AISkillIcon :skill="skill" :size="15" class="k-ai-command-palette__option-skill-icon" />
            <span class="k-ai-command-palette__option-title">{{ skill.name }}</span>
            <span class="k-ai-command-palette__option-desc">{{ skill.description || skill.scope }}</span>
            <span v-if="selectedSkillIDs.includes(skill.id)" class="k-ai-command-palette__option-badge k-ai-command-palette__option-badge--accent">Added</span>
            <span v-else-if="skill.pinned" class="k-ai-command-palette__option-badge">Pinned</span>
            <span v-else-if="skillBadge(skill)" class="k-ai-command-palette__option-badge">{{ skillBadge(skill) }}</span>
          </button>
          <div
            v-if="directPaletteSections.showHarnessHeader"
            class="k-ai-command-palette__section-label"
            :class="{ 'k-ai-command-palette__section-label--divided': directPaletteSections.showRailgridHeader }"
            data-testid="palette-section-harness"
          >{{ directPaletteSections.harnessLabel }}</div>
          <button
            v-for="(command, index) in directPaletteSections.harnessCommands"
            :id="optionID(directPaletteSections.harnessStartIndex + index)"
            :key="`cmd:harness:${command.id}`"
            type="button"
            role="option"
            tabindex="-1"
            :aria-selected="activeIndex === directPaletteSections.harnessStartIndex + index"
            :class="[optionClass, { 'is-active': activeIndex === directPaletteSections.harnessStartIndex + index }]"
            @mousedown.prevent
            @mouseenter="hoverOption(directPaletteSections.harnessStartIndex + index)"
            @click="chooseCommand(command)"
          >
            <Terminal class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" />
            <span class="k-ai-command-palette__option-title k-ai-command-palette__option-title--accent">{{ command.label }}</span>
            <span class="k-ai-command-palette__option-desc">{{ command.description }}</span>
            <span v-if="command.inputHint" class="k-ai-command-palette__option-badge">{{ command.inputHint }}</span>
            <span v-else-if="command.badge && command.badge !== directPaletteSections.harnessLabel" class="k-ai-command-palette__option-badge">{{ command.badge }}</span>
          </button>
          <p v-if="!directPaletteSections.entries.length" :class="emptyClass" aria-hidden="true">No matching results</p>
        </template>

        <template v-else-if="view === 'providers'">
          <button v-for="(provider, index) in providers" :id="optionID(index)" :key="provider.name" type="button" role="option" tabindex="-1" :aria-selected="activeIndex === index" :class="[optionClass, { 'is-active': activeIndex === index }]" @mousedown.prevent @mouseenter="hoverOption(index)" @click="chooseProvider(provider.name)">
            <span class="k-ai-command-palette__provider-icon"><Boxes class="k-ai-command-palette__option-icon" :stroke-width="1.75" aria-hidden="true" /></span>
            <span class="k-ai-command-palette__provider-meta"><span class="k-ai-command-palette__provider-name">{{ provider.displayName || provider.name }}</span><span class="k-ai-command-palette__provider-count">{{ provider.resourceTypes.length }} resource {{ provider.resourceTypes.length === 1 ? 'type' : 'types' }}</span></span>
            <ChevronRight class="k-ai-command-palette__option-chevron" :stroke-width="1.75" />
          </button>
          <p v-if="!providers.length" :class="emptyClass" aria-hidden="true">No Ready providers publish usable actions.</p>
        </template>

        <template v-else>
          <div v-if="resourceLoading" aria-hidden="true" class="k-ai-command-palette__loading"><Loader2 class="k-ai-command-palette__loading-icon k-ai-spin" :stroke-width="1.75" aria-hidden="true" />Loading resources…</div>
          <template v-else>
            <template v-for="({ item, kind }, index) in resources" :key="agentKitResourceSelectionKey(item)">
              <div v-if="index === 0 || resources[index - 1]?.kind !== kind" class="k-ai-command-palette__section-label">{{ kind }}</div>
              <button :id="optionID(index)" type="button" role="option" tabindex="-1" :aria-selected="activeIndex === index" :aria-disabled="optionDisabled(index)" :disabled="optionDisabled(index)" :class="[optionClass, { 'is-active': activeIndex === index }]" @mousedown.prevent @mouseenter="hoverOption(index)" @click="chooseResource(item)">
                <Hash class="k-ai-command-palette__resource-icon" :stroke-width="1.75" aria-hidden="true" />
                <span class="k-ai-command-palette__resource-meta"><span class="k-ai-command-palette__resource-name">{{ item.resourceRef.name }}</span><span class="k-ai-command-palette__resource-api">{{ item.resourceRef.apiVersion }}</span></span>
                <span v-if="selectedResourceKeys.has(agentKitResourceSelectionKey(item))" class="k-ai-command-palette__added">Added</span>
              </button>
            </template>
            <p v-if="!resources.length" :class="emptyClass" aria-hidden="true">No accessible resources match.</p>
            <div v-for="warning in resourceWarnings" :key="warning" role="status" class="k-ai-command-palette__warning"><TriangleAlert class="k-ai-command-palette__warning-icon" :stroke-width="1.75" />{{ warning }}</div>
          </template>
        </template>
      </div>
      <footer v-if="view === 'skills' && hasSkillCommand && manageSkillsLabel" class="k-ai-command-palette__footer">
        <button
          type="button"
          class="k-ai-command-palette__footer-btn"
          @mousedown.prevent
          @click="emit('close'); emit('manageSkills')"
        >
          {{ manageSkillsLabel }}
        </button>
      </footer>
    </section>
    <aside
      v-if="previewVisible && previewSkill"
      class="k-ai-command-palette-preview"
      :style="previewStyle"
      aria-hidden="true"
    >
      <div class="k-ai-command-palette-preview__head">
        <AISkillIcon :skill="previewSkill" :size="16" />
        <span class="k-ai-command-palette-preview__name">{{ previewSkill.name }}</span>
      </div>
      <div class="k-ai-command-palette-preview__meta">
        {{ resolveSkillVisual(previewSkill).sourceLabel }}<template v-if="previewSkill.pinned"> · Pinned</template><template v-if="selectedSkillIDs.includes(previewSkill.id)"> · Added</template><template v-if="previewSkill.tags?.length"> · {{ previewSkill.tags.join(', ') }}</template>
      </div>
      <p class="k-ai-command-palette-preview__desc">{{ previewSkill.description || 'No description provided.' }}</p>
    </aside>
    </div>
  </Teleport>
</template>
