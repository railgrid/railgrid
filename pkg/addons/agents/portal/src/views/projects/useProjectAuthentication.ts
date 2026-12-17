import { computed, ref, type Ref } from 'vue'
import { toast } from '@portal/portalkit/toast'
import type { RailgridContext } from '../../types'
import {
  describeProjectAuthentication,
  getProjectAuthentication,
  setProjectAuthentication,
  type ProjectAuthentication,
} from '../../projectsApi'

export interface UseProjectAuthenticationOptions {
  getCtx: () => RailgridContext
  getProjectName: () => string
  loading: Ref<boolean>
  getAuth?: typeof getProjectAuthentication
  setAuth?: typeof setProjectAuthentication
  notify?: typeof toast
}

/** Shared Railgrid Auth state, concurrency guards, and toggle handler for project workbench panes. */
export function useProjectAuthentication(opts: UseProjectAuthenticationOptions) {
  const getAuth = opts.getAuth ?? getProjectAuthentication
  const setAuth = opts.setAuth ?? setProjectAuthentication
  const notify = opts.notify ?? toast

  const authentication = ref<ProjectAuthentication | null>(null)
  const authError = ref('')
  const togglingAuth = ref(false)

  let loadSeq = 0
  let mutationSeq = 0

  const authView = computed(() =>
    describeProjectAuthentication(authentication.value, {
      loading: opts.loading.value,
      error: authError.value,
      toggling: togglingAuth.value,
    }),
  )
  const authBadge = computed(() => authView.value.badge)
  const authSubtitle = computed(() => authView.value.subtitle)
  const canToggleAuth = computed(() => authView.value.canToggle)

  function resetAuthentication(): void {
    loadSeq++
    mutationSeq++
    togglingAuth.value = false
    authError.value = ''
    authentication.value = null
  }

  async function loadAuthentication(targetProject = opts.getProjectName()): Promise<void> {
    if (!targetProject) return
    const currentLoad = ++loadSeq
    const mutAtStart = mutationSeq
    if (!togglingAuth.value) authError.value = ''
    try {
      const res = await getAuth(opts.getCtx(), targetProject)
      if (
        opts.getProjectName() === targetProject
        && currentLoad === loadSeq
        && mutAtStart === mutationSeq
        && !togglingAuth.value
      ) {
        authentication.value = res
      }
    } catch (err) {
      if (
        opts.getProjectName() === targetProject
        && currentLoad === loadSeq
        && mutAtStart === mutationSeq
        && !togglingAuth.value
      ) {
        authentication.value = null
        authError.value = err instanceof Error ? err.message : 'Could not load Railgrid Auth status.'
      }
    }
  }

  async function toggleAuthentication(): Promise<void> {
    const targetProject = opts.getProjectName()
    if (!targetProject || !authentication.value || togglingAuth.value) return
    const nextEnabled = !authentication.value.enabled
    if (nextEnabled && !authentication.value.supported) return
    const currentMut = ++mutationSeq
    loadSeq++
    togglingAuth.value = true
    try {
      const res = await setAuth(opts.getCtx(), targetProject, nextEnabled)
      if (currentMut === mutationSeq && opts.getProjectName() === targetProject) {
        // Invalidate any GET started while this POST was in flight so its stale snapshot cannot win.
        loadSeq++
        authentication.value = res
        authError.value = ''
      }
      notify('ok', res.enabled ? 'Railgrid Auth enabled. Runtime is updating.' : 'Railgrid Auth disabled.')
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Could not update Railgrid Auth.')
    } finally {
      if (currentMut === mutationSeq && opts.getProjectName() === targetProject) {
        togglingAuth.value = false
      }
    }
  }

  return {
    authentication,
    authError,
    togglingAuth,
    authBadge,
    authSubtitle,
    canToggleAuth,
    loadAuthentication,
    resetAuthentication,
    toggleAuthentication,
  }
}
