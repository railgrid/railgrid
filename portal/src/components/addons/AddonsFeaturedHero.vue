<!--
  Copyright 2026 The Railgrid Authors.

  Licensed under the Apache License, Version 2.0 (the "License");
  you may not use this file except in compliance with the License.
  You may obtain a copy of the License at

      http://www.apache.org/licenses/LICENSE-2.0

  Unless required by applicable law or agreed to in writing, software
  distributed under the License is distributed on an "AS IS" BASIS,
  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
  See the License for the specific language governing permissions and
  limitations under the License.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { ArrowRight, ChevronLeft, ChevronRight, Loader2, Lock, Pause, Play, Plus } from 'lucide-vue-next'
import AddonLogo from '@/components/AddonLogo.vue'
import { addonTint, categoryForAddon, selectFeaturedAddons, type AddonTint } from '@/lib/addonsCatalog'
import type { AddonRow } from '@/lib/extensionsApi'
import StatusBadge from '@/portalkit/StatusBadge.vue'

const CADENCE_MS = 6000

const TINT_COLORS: Record<AddonTint, string> = {
  violet: 'var(--addon-tint-violet)',
  indigo: 'var(--addon-tint-indigo)',
  sky: 'var(--addon-tint-sky)',
  emerald: 'var(--addon-tint-emerald)',
  amber: 'var(--addon-tint-amber)',
  rose: 'var(--addon-tint-rose)',
}

const props = defineProps<{
  addons: readonly AddonRow[]
  canBind: boolean
  busy: string
  bindBlockedReason: (addon: AddonRow) => string | undefined
  openPath: (addon: AddonRow) => string
}>()

const emit = defineEmits<{
  bind: [addon: AddonRow]
  details: [addon: AddonRow]
}>()

const heroEl = ref<HTMLElement | null>(null)
const slidePanelId = useId()
const featured = computed(() => selectFeaturedAddons(props.addons, 6))
const hasMultiple = computed(() => featured.value.length > 1)
const selectedName = ref('')
const slideGeneration = ref(0)
const hovered = ref(false)
const focused = ref(false)
const userPaused = ref(false)
const manualAnnouncement = ref(false)
const tabHidden = ref(typeof document !== 'undefined' ? document.hidden : false)
const reducedMotion = ref(
  typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(prefers-reduced-motion: reduce)').matches
    : false,
)

let mounted = false
let timerId: ReturnType<typeof setTimeout> | null = null
let remainingMs = CADENCE_MS
let slideStartedAt = 0
let mediaQuery: MediaQueryList | null = null

const activeIndex = computed(() => {
  const idx = featured.value.findIndex((item) => item.name === selectedName.value)
  return idx >= 0 ? idx : 0
})

const active = computed<AddonRow | null>(() => {
  if (!featured.value.length) return null
  return featured.value[activeIndex.value] ?? featured.value[0]!
})

const activeTintVar = computed(() => {
  const tint = active.value ? addonTint(active.value) : 'violet'
  return TINT_COLORS[tint] ?? TINT_COLORS.violet
})

const activeBlockedReason = computed(() => (active.value ? props.bindBlockedReason(active.value) : undefined))

const isPaused = computed(() =>
  !hasMultiple.value
  || userPaused.value
  || hovered.value
  || focused.value
  || tabHidden.value
  || reducedMotion.value
  || Boolean(props.busy),
)

function clearTimer(): void {
  if (timerId !== null) {
    clearTimeout(timerId)
    timerId = null
  }
}

function scheduleTimer(ms: number): void {
  clearTimer()
  if (!mounted || isPaused.value) return
  slideStartedAt = Date.now()
  timerId = setTimeout(() => {
    timerId = null
    stepSlide(1)
  }, ms)
}

function restartCycle(): void {
  remainingMs = CADENCE_MS
  slideGeneration.value += 1
  clearTimer()
  if (!isPaused.value) scheduleTimer(CADENCE_MS)
}

function selectSlide(index: number, options?: { manual?: boolean }): void {
  if (!featured.value.length) return
  const target = ((index % featured.value.length) + featured.value.length) % featured.value.length
  const next = featured.value[target]
  if (!next) return
  manualAnnouncement.value = Boolean(options?.manual)
  selectedName.value = next.name
  restartCycle()
}

function stepSlide(delta: number, options?: { manual?: boolean }): void {
  if (!featured.value.length) return
  selectSlide(activeIndex.value + delta, options)
}

function toggleUserPause(): void {
  userPaused.value = !userPaused.value
}

function onSegmentKeydown(index: number, event: KeyboardEvent): void {
  const total = featured.value.length
  if (total <= 1) return
  let target = -1
  if (event.key === 'ArrowRight') target = (index + 1) % total
  else if (event.key === 'ArrowLeft') target = (index - 1 + total) % total
  else if (event.key === 'Home') target = 0
  else if (event.key === 'End') target = total - 1
  if (target < 0) return
  event.preventDefault()
  selectSlide(target, { manual: true })
  const tabs = heroEl.value?.querySelectorAll<HTMLButtonElement>('[role="tab"]')
  tabs?.[target]?.focus()
}

function onMouseEnter(): void {
  hovered.value = true
}

function onMouseLeave(): void {
  hovered.value = false
}

function onFocusIn(event: FocusEvent): void {
  const target = event.target as HTMLElement | null
  let isFocusVisible = true
  if (target && typeof target.matches === 'function') {
    try {
      isFocusVisible = target.matches(':focus-visible')
    } catch {
      isFocusVisible = true
    }
  }
  focused.value = isFocusVisible
}

function syncFocusState(): void {
  if (!focused.value || typeof document === 'undefined' || !heroEl.value) return
  const activeEl = document.activeElement
  if (!activeEl || !heroEl.value.contains(activeEl)) {
    focused.value = false
  }
}

function onFocusOut(event: FocusEvent): void {
  const related = event.relatedTarget as Node | null
  if (related && heroEl.value?.contains(related)) return
  focused.value = false
}

function onVisibilityChange(): void {
  tabHidden.value = typeof document !== 'undefined' ? document.hidden : false
}

function onMotionChange(event: MediaQueryListEvent): void {
  reducedMotion.value = event.matches
}

watch(
  featured,
  (list) => {
    if (!list.length) {
      selectedName.value = ''
      hovered.value = false
      focused.value = false
      clearTimer()
      return
    }
    if (!list.some((item) => item.name === selectedName.value)) {
      selectedName.value = list[0]!.name
      restartCycle()
    }
  },
  { immediate: true },
)

watch(isPaused, (paused, wasPaused) => {
  if (paused) {
    if (timerId !== null) {
      remainingMs = Math.max(250, remainingMs - (Date.now() - slideStartedAt))
      clearTimer()
    }
  } else if (wasPaused) {
    scheduleTimer(remainingMs)
  }
})

watch(reducedMotion, (reduced, wasReduced) => {
  if (wasReduced && !reduced) restartCycle()
})

watch(hasMultiple, (multiple, wasMultiple) => {
  if (!wasMultiple && multiple) restartCycle()
})

watch(
  [
    () => props.busy,
    () => active.value?.name,
    () => active.value?.bound,
    () => active.value?.hasUI,
    () => Boolean(activeBlockedReason.value),
    () => props.canBind,
    reducedMotion,
    hasMultiple,
    () => featured.value.map((item) => item.name).join('\0'),
  ],
  async () => {
    await nextTick()
    if (!mounted) return
    syncFocusState()
  },
)

onMounted(() => {
  mounted = true
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onVisibilityChange)
  }
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    mediaQuery = window.matchMedia('(prefers-reduced-motion: reduce)')
    reducedMotion.value = mediaQuery.matches
    mediaQuery.addEventListener?.('change', onMotionChange)
  }
  if (!isPaused.value) scheduleTimer(remainingMs)
})

onBeforeUnmount(() => {
  mounted = false
  clearTimer()
  if (typeof document !== 'undefined') {
    document.removeEventListener('visibilitychange', onVisibilityChange)
  }
  mediaQuery?.removeEventListener?.('change', onMotionChange)
})

defineExpose({ selectSlide, stepSlide, toggleUserPause, selectedName, isPaused, userPaused, manualAnnouncement })
</script>

<template>
  <section
    v-if="active"
    ref="heroEl"
    :aria-roledescription="hasMultiple ? 'carousel' : undefined"
    :aria-label="hasMultiple ? 'Featured add-ons' : 'Featured add-on'"
    class="addons-carousel relative mb-8 flex min-h-[222px] flex-col justify-between overflow-hidden rounded-lg border border-border-default bg-surface-raised px-4 pb-3.5 pt-5 sm:px-7 sm:pb-4 sm:pt-6"
    :style="{ '--carousel-tint': activeTintVar, '--carousel-cadence': `${CADENCE_MS}ms` }"
    @mouseenter="onMouseEnter"
    @mouseleave="onMouseLeave"
    @focusin="onFocusIn"
    @focusout="onFocusOut"
  >
    <!-- Pure subtle radial tint wash keyed to the active add-on -->
    <div class="addons-carousel__wash pointer-events-none absolute inset-0 z-0" aria-hidden="true" />

    <div
      :id="hasMultiple ? slidePanelId : undefined"
      :role="hasMultiple ? 'tabpanel' : undefined"
      :aria-roledescription="hasMultiple ? 'slide' : undefined"
      :aria-label="hasMultiple ? `${activeIndex + 1} of ${featured.length}: ${active.displayName}` : undefined"
      :aria-live="hasMultiple ? (isPaused || manualAnnouncement ? 'polite' : 'off') : undefined"
      class="relative z-10 max-w-[560px]"
    >
      <Transition name="addons-slide" mode="out-in" @after-leave="syncFocusState">
        <div :key="active.name" class="flex min-h-[132px] flex-col justify-between gap-4">
          <div>
            <div class="flex min-w-0 items-center gap-3.5">
              <AddonLogo :logo="active.logo" size="lg" :tint="addonTint(active)" :active="active.bound" />
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <h2 class="truncate text-lg font-semibold tracking-tight text-text-primary sm:text-xl">
                    {{ active.displayName }}
                  </h2>
                  <StatusBadge v-if="active.bound" status="Enabled" tone="success" />
                  <span
                    v-else
                    class="rounded-sm bg-accent-subtle px-1.5 py-0.5 text-xs font-medium leading-tight text-accent-ink"
                  >
                    Featured
                  </span>
                </div>
                <p class="mt-0.5 text-xs text-text-muted">{{ categoryForAddon(active).name }}</p>
              </div>
            </div>

            <p class="mt-3 line-clamp-2 max-w-[54ch] text-sm leading-relaxed text-text-secondary">
              {{ active.description || `Explore ${active.displayName} capabilities for this workspace.` }}
            </p>

            <p
              v-if="!active.bound && activeBlockedReason"
              class="mt-1.5 text-xs font-medium text-warning"
            >
              {{ activeBlockedReason }}
            </p>
          </div>

          <div class="flex flex-wrap items-center gap-2.5">
            <router-link
              v-if="active.bound && active.hasUI"
              :to="openPath(active)"
              class="k-btn k-btn--primary inline-flex items-center gap-1.5"
            >
              <span>Open {{ active.displayName }}</span>
              <ArrowRight class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
            </router-link>

            <button
              v-else-if="canBind && !active.bound && activeBlockedReason"
              type="button"
              class="k-btn k-btn--ghost inline-flex items-center gap-1.5"
              disabled
              :title="activeBlockedReason"
            >
              <Lock class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
              <span>Locked</span>
            </button>

            <button
              v-else-if="canBind && !active.bound"
              type="button"
              class="k-btn k-btn--primary inline-flex items-center gap-1.5"
              data-track="bind_addon"
              data-track-placement="spotlight"
              :disabled="!!busy"
              :aria-busy="busy === active.name || undefined"
              @click="emit('bind', active)"
            >
              <Loader2 v-if="busy === active.name" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
              <Plus v-else class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
              <span>{{ busy === active.name ? 'Enabling…' : 'Enable' }}</span>
            </button>

            <button
              type="button"
              class="k-btn k-btn--ghost"
              @click="emit('details', active)"
            >
              Details
            </button>
          </div>
        </div>
      </Transition>
    </div>

    <div
      v-if="hasMultiple"
      class="relative z-10 mt-5 flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle pt-3.5 sm:gap-4"
    >
      <div
        class="flex flex-nowrap items-center gap-0.5 sm:gap-1.5"
        role="tablist"
        aria-label="Choose featured add-on"
      >
        <button
          v-for="(item, idx) in featured"
          :key="item.name"
          type="button"
          role="tab"
          class="addons-carousel__seg flex cursor-pointer items-center justify-center py-2.5 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-selected="idx === activeIndex"
          :aria-controls="slidePanelId"
          :aria-label="`Show ${item.displayName}`"
          :tabindex="idx === activeIndex ? 0 : -1"
          :title="item.displayName"
          @click="selectSlide(idx, { manual: true })"
          @keydown="onSegmentKeydown(idx, $event)"
        >
          <span
            class="addons-carousel__track block h-[3px] overflow-hidden rounded-xs"
            :class="[
              idx === activeIndex ? 'is-active w-[28px] sm:w-[46px]' : 'w-[14px] sm:w-[22px]',
            ]"
          >
            <span
              :key="idx === activeIndex ? `${item.name}-${slideGeneration}` : item.name"
              class="addons-carousel__fill block h-full rounded-xs bg-accent"
              :class="{
                'is-running': idx === activeIndex && !reducedMotion,
                'is-paused': idx === activeIndex && isPaused && !reducedMotion,
                'is-reduced': idx === activeIndex && reducedMotion,
              }"
            />
          </span>
        </button>
      </div>

      <div class="flex shrink-0 items-center gap-1">
        <span class="mr-1.5 hidden font-mono text-xs text-text-muted tabular-nums sm:inline">
          {{ activeIndex + 1 }} / {{ featured.length }}
        </span>
        <button
          v-if="!reducedMotion"
          type="button"
          class="addons-carousel__ctrl flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-border-subtle bg-surface-raised text-text-secondary transition-colors hover:border-border-default hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-label="userPaused ? 'Start automatic rotation' : 'Pause automatic rotation'"
          :title="userPaused ? 'Resume rotation' : 'Pause rotation'"
          @click="toggleUserPause"
        >
          <Play v-if="userPaused" class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
          <Pause v-else class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="addons-carousel__ctrl flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-border-subtle bg-surface-raised text-text-secondary transition-colors hover:border-border-default hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Previous featured add-on"
          @click="stepSlide(-1, { manual: true })"
        >
          <ChevronLeft class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="addons-carousel__ctrl flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-border-subtle bg-surface-raised text-text-secondary transition-colors hover:border-border-default hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          aria-label="Next featured add-on"
          @click="stepSlide(1, { manual: true })"
        >
          <ChevronRight class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
        </button>
      </div>
    </div>
  </section>
</template>

<style scoped>
.addons-carousel {
  --carousel-wash-strong: 20%;
  --carousel-wash-soft: 6%;
}

html.light .addons-carousel {
  --carousel-wash-strong: 12%;
  --carousel-wash-soft: 4%;
}

@media (max-width: 639px) {
  .addons-carousel {
    --carousel-wash-strong: 8%;
    --carousel-wash-soft: 3%;
  }

  html.light .addons-carousel {
    --carousel-wash-strong: 10%;
    --carousel-wash-soft: 3.5%;
  }
}

.addons-carousel__wash {
  background:
    radial-gradient(
      ellipse 58% 108% at 94% 38%,
      color-mix(in srgb, var(--carousel-tint) var(--carousel-wash-strong), transparent) 0%,
      color-mix(in srgb, var(--carousel-tint) var(--carousel-wash-soft), transparent) 38%,
      transparent 68%
    ),
    radial-gradient(
      ellipse 38% 72% at 78% 84%,
      color-mix(in srgb, var(--carousel-tint) var(--carousel-wash-soft), transparent) 0%,
      transparent 66%
    );
  transition: opacity 220ms ease;
}

.addons-carousel__seg {
  min-height: 24px;
  min-width: 24px;
}

.addons-carousel__track {
  background-color: color-mix(in srgb, var(--color-text-muted) 75%, transparent);
  transition: width 220ms ease, background-color 140ms ease;
}

.addons-carousel__track.is-active {
  background-color: color-mix(in srgb, var(--color-accent) 26%, transparent);
}

.addons-carousel__seg:hover .addons-carousel__track {
  background-color: var(--color-text-muted);
}

.addons-carousel__seg:hover .addons-carousel__track.is-active {
  background-color: color-mix(in srgb, var(--color-accent) 36%, transparent);
}

.addons-carousel__fill {
  width: 0%;
}

.addons-carousel__fill.is-running {
  animation: addons-carousel-progress var(--carousel-cadence, 6000ms) linear forwards;
}

.addons-carousel__fill.is-paused {
  animation-play-state: paused;
}

.addons-carousel__fill.is-running.is-paused {
  min-width: 6px;
}

.addons-carousel__fill.is-reduced {
  width: 100%;
  animation: none;
}

@media (pointer: coarse), (any-pointer: coarse) {
  .addons-carousel__ctrl {
    min-height: 44px;
    min-width: 44px;
  }

  .addons-carousel__seg {
    min-height: 44px;
    min-width: 24px;
  }
}

@keyframes addons-carousel-progress {
  from { width: 0%; }
  to { width: 100%; }
}

.addons-slide-enter-active,
.addons-slide-leave-active {
  transition: opacity 160ms ease, transform 160ms ease;
}

.addons-slide-enter-from,
.addons-slide-leave-to {
  opacity: 0;
  transform: translateY(3px);
}

@media (prefers-reduced-motion: reduce) {
  .addons-carousel__track,
  .addons-carousel__wash,
  .addons-slide-enter-active,
  .addons-slide-leave-active {
    transition: none;
  }

  .addons-carousel__fill.is-running {
    width: 100%;
    animation: none;
  }
}
</style>
