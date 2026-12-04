import { defineStore } from 'pinia'
import { ref, computed, watch } from 'vue'
import { useAuthStore } from './auth'

// A terminal session is one WebSocket to a path on this origin that speaks
// the portal's terminal protocol: an add-on's "ssh" verb on one of its
// objects, in kcp. The dock knows nothing else about what is behind it.
export interface TerminalSession {
  id: string
  // path is where the session's WebSocket connects, e.g.
  // /clusters/<cluster>/apis/edges.railgrid.ai/v1alpha1/linuxservers/<name>/ssh
  path: string
  displayName: string
  createdAt: Date
  isPinned: boolean
}

export type SplitLayout = 'single' | 'vertical' | 'horizontal' | 'grid'

export interface PanelState {
  height: number
  isMinimized: boolean
  isFullscreen: boolean
  splitLayout: SplitLayout
  paneSizes: number[]
}

const STORAGE_KEY = 'railgrid-terminal-panel'

const defaultPanelState = (): PanelState => ({
  height: 420,
  isMinimized: false,
  isFullscreen: false,
  splitLayout: 'single',
  paneSizes: [50, 50],
})

function loadPanelState(): PanelState {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return defaultPanelState()
    const parsed = JSON.parse(raw) as Partial<PanelState>
    return { ...defaultPanelState(), ...parsed, isFullscreen: false }
  } catch {
    return defaultPanelState()
  }
}

export const useTerminalSessionsStore = defineStore('terminalSessions', () => {
  const sessions = ref<TerminalSession[]>([])
  const activeSessionId = ref<string | null>(null)
  const isVisible = ref(false)
  const panelState = ref<PanelState>(loadPanelState())

  const auth = useAuthStore()
  watch(() => JSON.stringify(auth.user), closeAllSessions, { flush: 'sync' })

  watch(
    panelState,
    (s) => {
      try {
        localStorage.setItem(STORAGE_KEY, JSON.stringify(s))
      } catch {
        // ignore quota / private-mode errors
      }
    },
    { deep: true },
  )

  const activeSession = computed(() => sessions.value.find((s) => s.id === activeSessionId.value) ?? null)
  const hasActiveSessions = computed(() => sessions.value.length > 0)
  const pinnedSessionsCount = computed(() => sessions.value.filter((s) => s.isPinned).length)

  const visibleSessions = computed(() => {
    if (panelState.value.splitLayout === 'single') {
      return activeSession.value ? [activeSession.value] : []
    }
    return sessions.value.filter((s) => s.isPinned)
  })

  function openSession(params: { path: string; displayName: string; forceNew?: boolean }) {
    const baseId = params.path

    if (!params.forceNew) {
      const existing = sessions.value.find((s) => s.id === baseId)
      if (existing) {
        activeSessionId.value = existing.id
        isVisible.value = true
        if (panelState.value.isMinimized) panelState.value.isMinimized = false
        return existing.id
      }
    }

    const siblings = sessions.value.filter((s) => s.path === params.path)
    const number = siblings.length + 1
    const sessionId = params.forceNew ? `${baseId}#${Date.now()}` : baseId
    const display = params.displayName
    const displayName = number > 1 ? `${display} #${number}` : display

    sessions.value.push({
      id: sessionId,
      path: params.path,
      displayName,
      createdAt: new Date(),
      isPinned: true,
    })
    activeSessionId.value = sessionId
    isVisible.value = true
    if (panelState.value.isMinimized) panelState.value.isMinimized = false
    return sessionId
  }

  function closeSession(sessionId: string) {
    const i = sessions.value.findIndex((s) => s.id === sessionId)
    if (i === -1) return
    sessions.value.splice(i, 1)
    if (activeSessionId.value === sessionId) {
      if (sessions.value.length > 0) {
        const next = sessions.value[Math.min(i, sessions.value.length - 1)]
        activeSessionId.value = next.id
      } else {
        activeSessionId.value = null
        isVisible.value = false
      }
    }
  }

  function setActiveSession(sessionId: string) {
    if (sessions.value.some((s) => s.id === sessionId)) activeSessionId.value = sessionId
  }

  function closeAllSessions() {
    sessions.value = []
    activeSessionId.value = null
    isVisible.value = false
  }

  function updatePanelState(patch: Partial<PanelState>) {
    panelState.value = { ...panelState.value, ...patch }
  }

  function toggleVisibility() {
    isVisible.value = !isVisible.value
  }

  function toggleMinimize() {
    panelState.value.isMinimized = !panelState.value.isMinimized
    if (panelState.value.isMinimized) panelState.value.isFullscreen = false
  }

  function toggleFullscreen() {
    panelState.value.isFullscreen = !panelState.value.isFullscreen
    if (panelState.value.isFullscreen) panelState.value.isMinimized = false
  }

  function setSplitLayout(layout: SplitLayout) {
    panelState.value.splitLayout = layout
  }

  function cycleSplitLayout() {
    const layouts: SplitLayout[] = ['single', 'vertical', 'horizontal', 'grid']
    const idx = layouts.indexOf(panelState.value.splitLayout)
    panelState.value.splitLayout = layouts[(idx + 1) % layouts.length]
  }

  function toggleSessionPin(sessionId: string) {
    const s = sessions.value.find((x) => x.id === sessionId)
    if (s) s.isPinned = !s.isPinned
  }

  function reorderSessions(fromIndex: number, toIndex: number) {
    if (fromIndex === toIndex) return
    const arr = [...sessions.value]
    const [moved] = arr.splice(fromIndex, 1)
    arr.splice(toIndex, 0, moved)
    sessions.value = arr
  }

  return {
    sessions,
    activeSessionId,
    isVisible,
    panelState,
    activeSession,
    hasActiveSessions,
    visibleSessions,
    pinnedSessionsCount,
    openSession,
    closeSession,
    setActiveSession,
    closeAllSessions,
    updatePanelState,
    toggleVisibility,
    toggleMinimize,
    toggleFullscreen,
    setSplitLayout,
    cycleSplitLayout,
    toggleSessionPin,
    reorderSessions,
  }
})
