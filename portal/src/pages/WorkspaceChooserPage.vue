<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  ArrowLeft,
  ArrowRight,
  Clock,
  FolderTree,
  Hexagon,
  Loader2,
  Plus,
  RefreshCw,
  Search,
  Settings,
} from 'lucide-vue-next'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { useAuthStore } from '@/stores/auth'
import { useRouteContextStore } from '@/stores/routeContext'
import { authFetch } from '@/auth/session'
import { organizationRow, organizationsURL } from '@/lib/tenancyApi'
import { isWorkspaceUsable, useTenantStore, type OrgRow, type WorkspaceRow } from '@/stores/tenant'
import { readOrganizationWorkspace } from '@/router/landingPreference'
import {
  isOrgProvisioning,
  selectWorkspaceEntry,
  WORKSPACE_PROVISIONING_POLL_MS,
  WORKSPACE_PROVISIONING_TIMEOUT_MS,
} from '@/router/workspaceEntry'
import { requestIdV7 } from '@/lib/requestId'

const tenant = useTenantStore()
const auth = useAuthStore()
const context = useRouteContextStore()
const route = useRoute()
const router = useRouter()
const orgID = computed(() => String(route.params.orgID))
const loadedOrg = ref<OrgRow | null>(null)
const org = computed(() => loadedOrg.value ?? tenant.activeOrg)
const orgDisplayName = computed(() => org.value?.displayName || 'your organization')
const rows = computed(() => tenant.workspacesByOrg[orgID.value] ?? [])
const search = ref('')
const searchInput = ref<HTMLInputElement | null>(null)
const visible = computed(() => {
  const query = search.value.trim().toLowerCase()
  if (!query) return rows.value
  return rows.value.filter(row => `${row.displayName ?? ''} ${row.uuid}`.toLowerCase().includes(query))
})
const loading = ref(false)
const error = ref('')
const hasSnapshot = ref(false)
const heading = ref<HTMLElement | null>(null)
const createError = ref('')
const navigationError = ref<{ workspace: WorkspaceRow; reload: boolean } | null>(null)
const restoreNavigationFocus = ref(false)
const opening = ref<string | null>(null)
const creating = ref(false)
const name = ref('')
const createDrawerOpen = ref(false)
const newWorkspaceToggle = ref<HTMLButtonElement | null>(null)
const drawerNameInput = ref<HTMLInputElement | null>(null)
const waiting = ref(false)
const timedOut = ref(false)
const canCreate = computed(() => org.value?.role === 'admin' || org.value?.workspaceCreation === 'members')

const isProvisioningView = computed(() => hasSnapshot.value && !rows.value.length && waiting.value && !error.value)
const isEmptyCreateView = computed(() => hasSnapshot.value && !rows.value.length && !waiting.value && !error.value && canCreate.value)
const isEmptyMemberView = computed(() => hasSnapshot.value && !rows.value.length && !waiting.value && !error.value && !canCreate.value)

const pageHeading = computed(() => {
  if (isProvisioningView.value) return 'Preparing your workspace'
  if (isEmptyCreateView.value) return 'Create a workspace'
  if (isEmptyMemberView.value) return 'No workspaces available'
  return 'Choose a workspace'
})

// UUIDv7 values created in the same window share their leading 8 hex chars.
// Detect duplicate display names case-insensitively on trimmed values and
// disambiguate with the shortest unique trailing suffix (at least 6 chars).
const duplicateSuffixById = computed(() => {
  const groups = new Map<string, WorkspaceRow[]>()
  for (const row of rows.value) {
    const key = (row.displayName ?? '').trim().toLowerCase()
    if (!key) continue
    const bucket = groups.get(key)
    if (bucket) bucket.push(row)
    else groups.set(key, [row])
  }
  const suffixes = new Map<string, string>()
  for (const group of groups.values()) {
    if (group.length < 2) continue
    const maxLen = Math.max(...group.map(row => row.uuid.length))
    let len = 6
    while (len < maxLen) {
      const seen = new Set(group.map(row => row.uuid.slice(-len).toLowerCase()))
      if (seen.size === group.length) break
      len += 2
    }
    for (const row of group) {
      suffixes.set(row.uuid, len >= row.uuid.length ? row.uuid : `…${row.uuid.slice(-len)}`)
    }
  }
  return suffixes
})

function workspaceLabel(workspace: WorkspaceRow): string {
  const trimmed = workspace.displayName?.trim()
  if (trimmed) return trimmed
  return workspace.uuid.length > 8 ? `…${workspace.uuid.slice(-6)}` : workspace.uuid
}

function onNameInput() {
  if (createError.value) createError.value = ''
}

async function clearSearch() {
  search.value = ''
  await nextTick()
  searchInput.value?.focus()
}

async function openCreateDrawer() {
  if (!canCreate.value || loading.value || error.value || opening.value || creating.value) return
  createDrawerOpen.value = true
  createError.value = ''
  await nextTick()
  drawerNameInput.value?.focus()
}

async function closeCreateDrawer() {
  if (creating.value) return
  createDrawerOpen.value = false
  createError.value = ''
  await nextTick()
  newWorkspaceToggle.value?.focus()
}

let generation = 0
let timer: ReturnType<typeof setTimeout> | undefined
let started = 0
let workspaceToRetry: string | null = null

async function enter(workspace: WorkspaceRow) {
  if (!isWorkspaceUsable(workspace) || loading.value || error.value || opening.value || creating.value) return
  clearTimeout(timer)
  const revision = generation
  const target = orgID.value
  const focused = typeof document === 'undefined' ? null : document.activeElement
  opening.value = workspace.uuid
  try {
    const failure = await router.replace({
      name: 'dashboard',
      params: { orgID: target, workspaceID: workspace.uuid },
    })
    if (revision === generation) navigationError.value = failure ? { workspace, reload: false } : null
  } catch {
    if (revision === generation) navigationError.value = { workspace, reload: true }
  } finally {
    if (revision === generation) {
      opening.value = null
      restoreNavigationFocus.value = !!(navigationError.value && focused && heading.value?.closest('main')?.contains(focused))
    }
  }
}

const chooserBlocked = computed(() => context.blocksRoute(route.path, !!route.meta.public))
watch([restoreNavigationFocus, chooserBlocked], async ([restore, blocked]) => {
  if (!restore || blocked) return
  const revision = generation
  restoreNavigationFocus.value = false
  await nextTick()
  if (revision === generation && !chooserBlocked.value && document.activeElement === document.body) heading.value?.focus()
})

const navigationRetryTarget = computed(() => rows.value.find(row =>
  row.uuid === navigationError.value?.workspace.uuid && isWorkspaceUsable(row),
))

function retryNavigation() {
  const workspace = navigationRetryTarget.value
  if (!workspace || opening.value || loading.value || error.value) return
  if (!navigationError.value?.reload) return enter(workspace)
  // A failed module import can be cached for the lifetime of the document.
  // Reload the chooser and retry the same workspace after checking access.
  opening.value = workspace.uuid
  const history = router.options.history
  history.replace(route.fullPath, { retryWorkspace: workspace.uuid })
  window.location.reload()
}

async function load(revision = generation, targetWorkspace: string | null = null) {
  const target = orgID.value
  loading.value = true
  try {
    // Read lifecycle first: a completed response must precede the workspace
    // list, otherwise a concurrent pre-creation list could look permanently empty.
    const response = await authFetch(organizationsURL(target))
    if (revision !== generation) return
    if (!response.ok) throw new Error('Unable to check organization readiness. Try again.')
    const latest = organizationRow(await response.json())
    if (revision !== generation) return
    if (latest.uuid !== target) throw new Error('This organization is unavailable.')
    await tenant.fetchWorkspaces(target, { selectDefault: false })
    if (revision !== generation) return
    loadedOrg.value = latest
  } catch (e) {
    if (revision !== generation) return
    loading.value = false
    waiting.value = false
    error.value = e instanceof Error ? e.message : 'Unable to check organization readiness. Try again.'
    return
  }
  if (revision !== generation) return
  loading.value = false
  if (tenant.workspaceLoadStateByOrg[target] !== 'ready') {
    error.value = 'Unable to load workspaces. Check your connection and try again.'
    waiting.value = false
    return
  }
  hasSnapshot.value = true
  error.value = ''
  if (!navigationRetryTarget.value) navigationError.value = null
  const explicitTarget = targetWorkspace ?? workspaceToRetry
  workspaceToRetry = null
  const workspace = selectWorkspaceEntry(rows.value, readOrganizationWorkspace(auth.user, target), explicitTarget)
  if (workspace) {
    waiting.value = false
    timedOut.value = false
    await enter(workspace)
    return
  }
  waiting.value = isOrgProvisioning(org.value, rows.value)
  // Poll only while provisioning, and stop after a minute or leaving this page.
  timedOut.value = waiting.value && Date.now() - started >= WORKSPACE_PROVISIONING_TIMEOUT_MS
  if (waiting.value && !timedOut.value) {
    timer = setTimeout(() => { void load(revision, targetWorkspace) }, WORKSPACE_PROVISIONING_POLL_MS)
  }
}
async function retry(targetWorkspace?: string) {
  if (loading.value || creating.value || opening.value) return
  const focused = typeof document === 'undefined' ? null : document.activeElement
  clearTimeout(timer)
  timedOut.value = false
  started = Date.now()
  const revision = ++generation
  await load(revision, targetWorkspace ?? null)
  await nextTick()
  if (revision === generation && focused && !focused.isConnected && document.activeElement === document.body) heading.value?.focus()
}
// One attempt's retry key: kept while the same name is tried again, so a
// retry after a lost answer finds the workspace the first try made.
let attempt: { name: string; requestId: string } | undefined
async function create() {
  if (!name.value.trim() || !canCreate.value || creating.value || loading.value || error.value || opening.value) return
  const revision = generation
  const target = orgID.value
  creating.value = true
  try {
    const trimmed = name.value.trim()
    if (attempt?.name !== trimmed) attempt = { name: trimmed, requestId: requestIdV7() }
    const created = await tenant.createWorkspace(target, trimmed, { selectCreated: false, requestId: attempt.requestId })
    if (created) attempt = undefined
    if (revision !== generation) return
    if (!created) throw new Error('Unable to create the workspace. Try again.')
    createError.value = ''
    name.value = ''
    createDrawerOpen.value = false
    creating.value = false
    await retry(created.uuid)
  } catch (e) {
    if (revision === generation) createError.value = e instanceof Error ? e.message : 'Unable to create workspace.'
  } finally { if (revision === generation) creating.value = false }
}
watch(orgID, () => {
  clearTimeout(timer)
  search.value = ''
  name.value = ''
  createDrawerOpen.value = false
  loadedOrg.value = null
  hasSnapshot.value = false
  loading.value = false
  error.value = ''
  createError.value = ''
  navigationError.value = null
  restoreNavigationFocus.value = false
  opening.value = null
  creating.value = false
  waiting.value = false
  const history = router.options.history
  const retryWorkspace = history.state.retryWorkspace
  workspaceToRetry = typeof retryWorkspace === 'string' ? retryWorkspace : null
  if (workspaceToRetry) history.replace(route.fullPath, { retryWorkspace: null })
  if (
    !workspaceToRetry &&
    tenant.workspaceLoadStateByOrg[orgID.value] === 'ready' &&
    tenant.activeOrg?.uuid === orgID.value &&
    !tenant.activeOrg.initialWorkspacePending
  ) {
    generation++
    loadedOrg.value = tenant.activeOrg
    hasSnapshot.value = true
    return
  }
  void retry()
}, { immediate: true })
onBeforeUnmount(() => { generation++; clearTimeout(timer) })
</script>

<template>
  <div class="flex min-h-screen w-full flex-col overflow-x-hidden bg-surface">
    <header class="mx-auto flex w-full max-w-4xl items-center justify-between gap-3 px-5 py-5 sm:px-8">
      <router-link to="/organizations" class="k-btn k-btn--text k-back-action text-[13px]">
        <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        <span>Change organization</span>
      </router-link>
      <div class="flex shrink-0 items-center gap-2 text-text-muted">
        <span class="flex h-6 w-6 items-center justify-center rounded-md border border-border-subtle bg-surface-raised text-accent">
          <Hexagon class="h-3.5 w-3.5" :stroke-width="1.5" aria-hidden="true" />
        </span>
        <span class="type-display text-[12px] font-semibold tracking-[0.22em] text-text-primary">RAILGRID</span>
      </div>
    </header>

    <main class="flex flex-1 items-start justify-center px-4 py-8 sm:px-6 sm:py-12">
      <section class="w-full max-w-lg" aria-labelledby="workspace-chooser-heading">
        <div class="mb-5">
          <h1
            id="workspace-chooser-heading"
            ref="heading"
            tabindex="-1"
            class="break-words text-2xl font-semibold tracking-tight text-text-primary"
          >
            {{ pageHeading }}
          </h1>
          <p class="mt-1.5 text-[13px] leading-relaxed text-text-secondary text-pretty">
            <template v-if="isProvisioningView">
              Setting up <strong class="font-medium text-text-primary">{{ orgDisplayName }}</strong>.
            </template>
            <template v-else-if="isEmptyCreateView">
              There are no workspaces in <strong class="font-medium text-text-primary">{{ orgDisplayName }}</strong>. Create one to open your tools and resources.
            </template>
            <template v-else-if="isEmptyMemberView">
              There are no workspaces you can open in <strong class="font-medium text-text-primary">{{ orgDisplayName }}</strong>.
            </template>
            <template v-else>
              Open a workspace in <strong class="font-medium text-text-primary">{{ orgDisplayName }}</strong> to use its tools and resources.
            </template>
          </p>
        </div>

        <InlineNotification
          v-if="error"
          class="mb-4"
          :tone="hasSnapshot ? 'warning' : 'error'"
          title="Could not load workspaces"
          :message="`${hasSnapshot ? 'Showing your last loaded workspaces. ' : ''}${error}`"
          action-label="Try again"
          action-busy-label="Trying again…"
          :action-busy="loading"
          @action="retry()"
        />
        <InlineNotification
          v-if="navigationError"
          class="mb-4"
          tone="error"
          :title="`Could not open ${navigationError.workspace.displayName || navigationError.workspace.uuid}`"
          :action-label="navigationRetryTarget ? 'Try again' : ''"
          action-busy-label="Opening…"
          :action-busy="!!opening || loading || !!error"
          @action="retryNavigation"
        />

        <template v-if="hasSnapshot">
          <div v-if="rows.length" class="k-card overflow-hidden" :aria-busy="loading">
            <div v-if="rows.length > 5" class="relative border-b border-border-subtle">
              <Search
                class="pointer-events-none absolute left-3.5 top-1/2 h-4 w-4 -translate-y-1/2 text-text-muted"
                :stroke-width="1.75"
                aria-hidden="true"
              />
              <input
                ref="searchInput"
                v-model="search"
                type="search"
                class="w-full bg-transparent py-3 pl-10 pr-4 text-[13px] text-text-primary placeholder:text-text-muted focus:outline-none focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
                aria-label="Search workspaces"
                :placeholder="`Search ${rows.length} workspaces…`"
              />
            </div>

            <ul v-if="visible.length" class="p-1" aria-label="Workspaces">
              <li v-for="workspace in visible" :key="workspace.uuid">
                <button
                  type="button"
                  class="k-menu-item ws-chooser-row min-h-[60px] w-full gap-3 px-3 py-2.5"
                  :class="!isWorkspaceUsable(workspace) ? 'ws-chooser-row--preparing' : ''"
                  :disabled="!isWorkspaceUsable(workspace) || loading || !!error || !!opening || creating"
                  @click="enter(workspace)"
                >
                  <span
                    class="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-accent-subtle text-accent"
                    aria-hidden="true"
                  >
                    <FolderTree class="h-4 w-4" :stroke-width="1.75" />
                  </span>
                  <span class="min-w-0 flex-1 text-left">
                    <span class="flex min-w-0 items-center gap-2">
                      <span
                        class="truncate text-[14px] font-medium"
                        :class="isWorkspaceUsable(workspace) ? 'text-text-primary' : 'text-text-secondary'"
                      >
                        {{ workspaceLabel(workspace) }}
                      </span>
                      <span
                        v-if="duplicateSuffixById.get(workspace.uuid)"
                        class="shrink-0 font-mono text-[11px] text-text-muted tabular-nums"
                      >
                        {{ duplicateSuffixById.get(workspace.uuid) }}
                      </span>
                    </span>
                  </span>
                  <span
                    v-if="opening === workspace.uuid"
                    class="flex shrink-0 items-center gap-1.5 text-[12px] font-semibold text-accent-ink"
                  >
                    <Loader2 class="h-3.5 w-3.5 k-spin" :stroke-width="2" aria-hidden="true" />
                    <span class="hidden sm:inline">Opening…</span>
                  </span>
                  <span
                    v-else-if="isWorkspaceUsable(workspace)"
                    class="flex shrink-0 items-center gap-1.5 text-[12px] font-semibold text-accent-ink"
                  >
                    <span class="hidden sm:inline">Open workspace</span>
                    <ArrowRight class="ws-chooser-arrow h-3.5 w-3.5 transition-transform" :stroke-width="2" aria-hidden="true" />
                  </span>
                  <span
                    v-else
                    class="flex shrink-0 items-center gap-1.5 text-[12px] font-medium text-warning"
                  >
                    <Loader2 class="h-3.5 w-3.5 k-spin" :stroke-width="2" aria-hidden="true" />
                    <span>Preparing…</span>
                  </span>
                </button>
              </li>
            </ul>

            <div v-else class="flex flex-col items-center justify-center gap-3 px-6 py-8 text-center">
              <p class="text-[13px] text-text-secondary">
                No workspaces match &ldquo;{{ search }}&rdquo;.
              </p>
              <button type="button" class="k-btn k-btn--ghost k-btn--sm" @click="clearSearch">
                Clear search
              </button>
            </div>

            <div
              v-if="waiting && !error"
              role="status"
              class="flex flex-wrap items-center justify-between gap-3 border-t border-border-subtle bg-surface/45 px-4 py-3 text-[12px] text-text-secondary"
            >
              <span class="flex min-w-0 items-center gap-2">
                <Loader2 v-if="!timedOut || loading" class="h-3.5 w-3.5 shrink-0 k-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
                <Clock v-else class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
                <span>
                  {{ timedOut && !loading ? 'Taking longer than expected. Check again to resume waiting.' : 'Preparing your workspace. We’ll open it automatically when it’s ready.' }}
                </span>
              </span>
              <button
                type="button"
                class="k-btn k-btn--ghost k-btn--sm shrink-0"
                :aria-disabled="loading ? 'true' : undefined"
                :aria-busy="loading ? 'true' : undefined"
                @click="retry()"
              >
                <Loader2 v-if="loading" class="h-3 w-3 k-spin" :stroke-width="1.75" aria-hidden="true" />
                <RefreshCw v-else class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ loading ? 'Checking…' : 'Check again' }}</span>
              </button>
            </div>

            <form
              v-if="canCreate && createDrawerOpen"
              class="border-t border-border-subtle"
              :aria-busy="creating"
              @submit.prevent="create"
              @keydown.esc.prevent="closeCreateDrawer"
            >
              <div class="k-create-body">
                <label for="drawer-workspace-name" class="flex flex-col gap-1.5">
                  <span class="text-xs font-semibold text-text-primary">New workspace name</span>
                  <input
                    id="drawer-workspace-name"
                    ref="drawerNameInput"
                    v-model="name"
                    type="text"
                    class="k-input w-full"
                    required
                    placeholder="e.g. Preview"
                    autocomplete="off"
                    :disabled="creating || loading || !!error"
                    :aria-invalid="createError ? 'true' : undefined"
                    :aria-describedby="createError ? 'drawer-workspace-create-error' : undefined"
                    @input="onNameInput"
                  />
                </label>
                <InlineNotification
                  v-if="createError"
                  id="drawer-workspace-create-error"
                  tone="error"
                  title="Could not create workspace"
                  :message="createError"
                />
              </div>
              <div class="k-create-actions">
                <button
                  type="button"
                  class="k-btn k-btn--ghost"
                  :disabled="creating"
                  @click="closeCreateDrawer"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  class="k-btn k-btn--primary ws-chooser-submit"
                  :class="creating ? 'ws-chooser-submit--busy' : ''"
                  :disabled="creating || loading || !!error || !name.trim()"
                >
                  <Loader2 v-if="creating" class="h-3.5 w-3.5 k-spin" :stroke-width="1.75" aria-hidden="true" />
                  <Plus v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                  <span>{{ creating ? 'Creating…' : 'Create workspace' }}</span>
                </button>
              </div>
            </form>

            <div
              v-else-if="canCreate"
              class="flex items-center justify-end border-t border-border-subtle bg-surface/45 px-4 py-3"
            >
              <button
                ref="newWorkspaceToggle"
                type="button"
                class="k-btn k-btn--ghost k-btn--sm"
                :disabled="loading || !!error || !!opening || creating"
                @click="openCreateDrawer"
              >
                <Plus class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
                <span>New workspace</span>
              </button>
            </div>
          </div>

          <div v-else-if="waiting && !error" class="k-card overflow-hidden">
            <div role="status" class="flex flex-col items-center px-6 py-10 text-center">
              <div
                class="mb-4 flex h-11 w-11 items-center justify-center rounded-md border"
                :class="!timedOut || loading
                  ? 'border-accent/30 bg-accent-subtle text-accent'
                  : 'border-border-default bg-surface-overlay text-text-secondary'"
                aria-hidden="true"
              >
                <Loader2 v-if="!timedOut || loading" class="h-5 w-5 k-spin" :stroke-width="1.75" />
                <Clock v-else class="h-5 w-5" :stroke-width="1.75" />
              </div>
              <p class="max-w-sm text-[13px] leading-relaxed text-text-secondary text-pretty">
                <template v-if="timedOut && !loading">
                  This is taking longer than expected. Check again to resume waiting.
                </template>
                <template v-else>
                  Usually takes under a minute. We’ll open it automatically when it’s ready.
                </template>
              </p>
              <button
                type="button"
                class="k-btn k-btn--ghost mt-5"
                :aria-disabled="loading ? 'true' : undefined"
                :aria-busy="loading ? 'true' : undefined"
                @click="retry()"
              >
                <Loader2 v-if="loading" class="h-3.5 w-3.5 k-spin" :stroke-width="1.75" aria-hidden="true" />
                <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ loading ? 'Checking…' : 'Check again' }}</span>
              </button>
            </div>
          </div>

          <form
            v-else-if="canCreate"
            class="k-create-surface"
            :aria-busy="creating"
            @submit.prevent="create"
          >
            <div class="k-create-body">
              <p v-if="error" class="text-[13px] font-medium text-text-primary">
                Couldn’t refresh workspaces — no workspaces in the last update.
              </p>
              <label for="workspace-name" class="flex flex-col gap-1.5">
                <span class="text-xs font-semibold text-text-primary">Workspace name</span>
                <input
                  id="workspace-name"
                  v-model="name"
                  type="text"
                  class="k-input w-full"
                  required
                  placeholder="e.g. Development"
                  autocomplete="off"
                  autofocus
                  :disabled="creating || loading || !!error"
                  :aria-invalid="createError ? 'true' : undefined"
                  :aria-describedby="createError ? 'workspace-create-error' : undefined"
                  @input="onNameInput"
                />
              </label>
              <InlineNotification
                v-if="createError"
                id="workspace-create-error"
                tone="error"
                title="Could not create workspace"
                :message="createError"
              />
            </div>
            <div class="k-create-actions">
              <button
                type="submit"
                class="k-btn k-btn--primary ws-chooser-submit"
                :class="creating ? 'ws-chooser-submit--busy' : ''"
                :disabled="creating || loading || !!error || !name.trim()"
              >
                <Loader2 v-if="creating" class="h-3.5 w-3.5 k-spin" :stroke-width="1.75" aria-hidden="true" />
                <Plus v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                <span>{{ creating ? 'Creating…' : 'Create workspace' }}</span>
              </button>
            </div>
          </form>

          <div v-else class="k-card overflow-hidden">
            <div class="flex flex-col items-center px-6 py-10 text-center">
              <div
                class="mb-4 flex h-11 w-11 items-center justify-center rounded-md border border-border-default bg-surface-overlay text-text-secondary"
                aria-hidden="true"
              >
                <FolderTree class="h-5 w-5" :stroke-width="1.6" />
              </div>
              <p v-if="error" class="mb-1.5 text-[14px] font-semibold text-text-primary">
                Couldn’t refresh workspaces — no workspaces in the last update.
              </p>
              <p class="max-w-sm text-[13px] leading-relaxed text-text-secondary text-pretty">
                Ask an organization admin to create a workspace or give you access.
              </p>
            </div>
          </div>
        </template>

        <div class="mt-4 flex items-center">
          <router-link
            :to="`/${orgID}/settings/organizations`"
            class="ws-chooser-settings-link -ml-1.5 inline-flex min-h-8 items-center gap-1.5 rounded-md px-1.5 text-[12px] font-medium text-text-muted transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <Settings class="h-3.5 w-3.5 shrink-0" :stroke-width="1.75" aria-hidden="true" />
            <span>Organization settings</span>
          </router-link>
        </div>
      </section>
    </main>
  </div>
</template>

<style scoped>
.ws-chooser-row:disabled {
  opacity: 0.72;
  cursor: wait;
}

.ws-chooser-row--preparing:disabled {
  opacity: 1;
  cursor: wait;
}

.ws-chooser-row:hover:not(:disabled) .ws-chooser-arrow {
  transform: translateX(2px);
}

.ws-chooser-submit:disabled:not(.ws-chooser-submit--busy) {
  opacity: 1;
  background: var(--color-surface-overlay);
  border-color: var(--color-border-default);
  color: var(--color-text-secondary);
  box-shadow: none;
}

.ws-chooser-submit--busy:disabled {
  opacity: 0.85;
}

@media (pointer: coarse), (any-pointer: coarse) {
  .ws-chooser-settings-link {
    min-height: 44px;
  }
}
</style>
