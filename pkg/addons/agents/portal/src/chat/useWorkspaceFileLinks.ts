import { computed, onScopeDispose, ref, shallowRef, watch } from 'vue'
import {
  extractFileReferenceCandidates,
  fileBasename,
  parseFileReference,
  type FileLinkIndex,
  type ResolvedWorkspaceFile,
} from '@portal/agentkit/fileLinks'
import type { ApiClient } from '../api'
import { listProjectFiles } from '../projectsApi'
import type { ChatMessage, SessionWorkspaceGitStatus } from '../types'

const RESOLVE_DEBOUNCE_MS = 150
const RESOLVE_BATCH_SIZE = 100
const SANDBOX_ROOT_PREFIXES = ['/workspace/', '/app/', '/project/']
const TOOL_PATH_KEYS = new Set([
  'path',
  'file',
  'file_path',
  'filepath',
  'Path',
  'TargetFile',
  'AbsolutePath',
  'SearchPath',
])

function normalizeRelative(raw: string): string {
  let out = raw.replace(/\\/g, '/').trim()
  while (out.startsWith('./')) out = out.slice(2)
  out = out.replace(/^\/+/, '').replace(/\/+$/, '')
  return out
}

function stripSandboxPrefix(raw: string): string {
  const normalized = raw.replace(/\\/g, '/').trim()
  for (const prefix of SANDBOX_ROOT_PREFIXES) {
    if (normalized.startsWith(prefix)) {
      return normalizeRelative(normalized.slice(prefix.length))
    }
  }
  return normalizeRelative(normalized)
}

function buildBasenameMap(files: Iterable<ResolvedWorkspaceFile>): Map<string, ResolvedWorkspaceFile | null> {
  const byBase = new Map<string, ResolvedWorkspaceFile | null>()
  const seen = new Map<string, string>()
  for (const file of files) {
    const base = fileBasename(file.path)
    if (!base) continue
    const id = `${file.folderId ?? ''}\0${file.path}`
    const prev = byBase.get(base)
    if (prev === undefined) {
      byBase.set(base, file)
      seen.set(base, id)
    } else if (prev !== null && seen.get(base) !== id) {
      byBase.set(base, null)
    }
  }
  return byBase
}

function normalizeToolFilePath(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed || trimmed.length > 1024) return null
  if (/^file:\/\//i.test(trimmed)) {
    return parseFileReference(trimmed, { decodePercent: true })?.rawPath ?? null
  }
  if (/^(?:https?|mailto|javascript|data|blob|conversation|railgrid-attachment|ftp|ssh|tel|about|chrome):/i.test(trimmed)) {
    return null
  }
  if (/[\x00-\x1f\x7f]/.test(trimmed) || trimmed.includes('?') || trimmed.startsWith('//') || trimmed.endsWith('/')) {
    return null
  }
  const direct = parseFileReference(trimmed)
  if (direct?.rawPath) return direct.rawPath
  // Handle structured tool arguments whose path contains spaces (e.g. "/Users/dev/My Project/App.vue").
  let val = trimmed.replace(/\\/g, '/')
  if (!val.startsWith('/')) {
    while (val.startsWith('./')) val = val.slice(2)
  }
  if (!val || val === '.' || val === '..' || val.split('/').some(seg => seg === '..')) return null
  return val
}

function extractToolFilePaths(rawArgs: string | undefined): string[] {
  if (!rawArgs) return []
  let parsed: unknown
  try {
    parsed = JSON.parse(rawArgs)
  } catch {
    return []
  }
  if (!parsed || typeof parsed !== 'object') return []
  const out: string[] = []
  const record = parsed as Record<string, unknown>
  for (const key of Object.keys(record)) {
    if (!TOOL_PATH_KEYS.has(key)) continue
    const val = record[key]
    if (typeof val !== 'string') continue
    const clean = normalizeToolFilePath(val)
    if (clean) out.push(clean)
  }
  return out
}

export interface UseWorkspaceFileLinksOptions {
  api: () => ApiClient
  agent: () => string
  sessionID: () => string
  activeProject: () => string
  hasEdgeWorkspace: () => boolean
  messages: () => readonly ChatMessage[]
  refreshToken: () => number
}

export function useWorkspaceFileLinks(opts: UseWorkspaceFileLinksOptions) {
  // ---- Cloud Project sandbox mode ----
  const projectFiles = shallowRef<ResolvedWorkspaceFile[]>([])
  let projectSerial = 0
  let loadedProjectKey = ''

  watch(
    [() => opts.api().cluster, () => opts.activeProject().trim(), () => opts.refreshToken()],
    ([cluster, projectName, token]) => {
      if (!projectName) {
        projectSerial++
        loadedProjectKey = ''
        projectFiles.value = []
        return
      }
      const key = `${cluster}\0${projectName}\0${token}`
      if (key === loadedProjectKey) return
      loadedProjectKey = key
      const serial = ++projectSerial
      const api = opts.api()
      void listProjectFiles(api.ctx, projectName)
        .then(res => {
          if (serial !== projectSerial || opts.activeProject().trim() !== projectName || opts.api().cluster !== cluster) return
          const list: ResolvedWorkspaceFile[] = []
          for (const entry of res.files ?? []) {
            if (entry.dir || !entry.path) continue
            const clean = normalizeRelative(entry.path)
            if (clean) list.push({ path: clean })
          }
          projectFiles.value = list
        })
        .catch(() => {
          if (serial !== projectSerial) return
          projectFiles.value = []
        })
    },
    { immediate: true },
  )

  const projectIndex = computed<FileLinkIndex | undefined>(() => {
    const projectName = opts.activeProject().trim()
    if (!projectName || projectFiles.value.length === 0) return undefined
    const exactMap = new Map<string, ResolvedWorkspaceFile>()
    for (const file of projectFiles.value) {
      exactMap.set(file.path, file)
    }
    const basenameMap = buildBasenameMap(projectFiles.value)
    return {
      resolve(rawPath: string): ResolvedWorkspaceFile | null {
        const stripped = stripSandboxPrefix(rawPath)
        if (!stripped) return null
        const exact = exactMap.get(stripped)
        if (exact) return exact
        if (!stripped.includes('/')) {
          return basenameMap.get(stripped) ?? null
        }
        return null
      },
    }
  })

  // ---- Edge / harness local workspace mode ----
  const edgeStatus = shallowRef<SessionWorkspaceGitStatus | null>(null)
  const edgeResolvedCache = new Map<string, ResolvedWorkspaceFile | null>()
  const staleEdgeInputs = new Set<string>()
  const edgeCacheVersion = ref(0)
  const inFlightEdgeInputs = new Set<string>()
  let edgeStatusSerial = 0
  let edgeResolveSerial = 0
  let edgeSessionKey = ''
  let lastEdgeRefreshToken = 0
  let resolveTimer: ReturnType<typeof setTimeout> | undefined
  let disposed = false

  function clearResolveTimer(): void {
    if (resolveTimer !== undefined) {
      clearTimeout(resolveTimer)
      resolveTimer = undefined
    }
  }

  onScopeDispose(() => {
    disposed = true
    clearResolveTimer()
  })

  const edgeModeActive = computed(() =>
    !opts.activeProject().trim() && opts.hasEdgeWorkspace() && Boolean(opts.sessionID().trim()),
  )

  function collectEdgeCandidates(): string[] {
    const seen = new Set<string>()
    const out: string[] = []
    const add = (raw: string) => {
      const trimmed = raw.trim()
      if (!trimmed || seen.has(trimmed)) return
      seen.add(trimmed)
      out.push(trimmed)
    }
    for (const msg of opts.messages()) {
      if (msg.role !== 'assistant' || msg.streaming) continue
      if (msg.content) {
        for (const cand of extractFileReferenceCandidates(msg.content)) add(cand)
      }
      for (const block of msg.progress?.trace ?? []) {
        if (block.kind === 'commentary' && block.content) {
          for (const cand of extractFileReferenceCandidates(block.content)) add(cand)
        } else if (block.kind === 'tool' && !block.tool.pending && !block.tool.error) {
          for (const p of extractToolFilePaths(block.tool.args)) add(p)
        }
      }
      for (const tool of msg.tools ?? []) {
        if (!tool.pending && !tool.error) {
          for (const p of extractToolFilePaths(tool.args)) add(p)
        }
      }
    }
    return out
  }

  async function flushEdgeResolve(): Promise<void> {
    if (disposed || !edgeModeActive.value) return
    const agent = opts.agent().trim()
    const sessionID = opts.sessionID().trim()
    if (!agent || !sessionID) return
    const expectedKey = `${opts.api().cluster}\0${agent}\0${sessionID}`

    const pending = collectEdgeCandidates().filter(
      cand => (!edgeResolvedCache.has(cand) || staleEdgeInputs.has(cand)) && !inFlightEdgeInputs.has(cand),
    )
    if (pending.length === 0) return

    const serial = edgeResolveSerial
    const api = opts.api()
    for (let i = 0; i < pending.length; i += RESOLVE_BATCH_SIZE) {
      const chunk = pending.slice(i, i + RESOLVE_BATCH_SIZE)
      for (const input of chunk) inFlightEdgeInputs.add(input)
      try {
        const res = await api.sessionWorkspaceFilesResolve(agent, sessionID, chunk)
        if (disposed || serial !== edgeResolveSerial || edgeSessionKey !== expectedKey) return
        const matched = new Map<string, ResolvedWorkspaceFile>()
        for (const m of res.matches ?? []) {
          matched.set(m.input, {
            path: m.path,
            folderId: m.folderId,
            ...(m.hostPath ? { hostPath: m.hostPath } : {}),
          })
        }
        for (const input of chunk) {
          edgeResolvedCache.set(input, matched.get(input) ?? null)
          staleEdgeInputs.delete(input)
        }
        edgeCacheVersion.value++
      } catch {
        // Leave unresolved on transient failure and stop sending subsequent
        // chunks to an offline/failing runner until a later refresh retries.
        break
      } finally {
        if (serial === edgeResolveSerial && edgeSessionKey === expectedKey) {
          for (const input of chunk) inFlightEdgeInputs.delete(input)
        }
      }
    }
  }

  function scheduleEdgeResolve(): void {
    if (disposed || !edgeModeActive.value) return
    clearResolveTimer()
    resolveTimer = setTimeout(() => {
      resolveTimer = undefined
      void flushEdgeResolve()
    }, RESOLVE_DEBOUNCE_MS)
  }

  watch(
    [edgeModeActive, () => opts.api().cluster, () => opts.agent().trim(), () => opts.sessionID().trim(), () => opts.refreshToken()],
    ([active, cluster, agent, sessionID, token]) => {
      clearResolveTimer()
      if (!active || !agent || !sessionID) {
        edgeStatusSerial++
        edgeResolveSerial++
        edgeSessionKey = ''
        lastEdgeRefreshToken = 0
        edgeStatus.value = null
        edgeResolvedCache.clear()
        staleEdgeInputs.clear()
        inFlightEdgeInputs.clear()
        edgeCacheVersion.value++
        return
      }
      const key = `${cluster}\0${agent}\0${sessionID}`
      const sessionChanged = key !== edgeSessionKey
      const refreshed = !sessionChanged && token !== lastEdgeRefreshToken
      if (sessionChanged) {
        edgeSessionKey = key
        edgeResolveSerial++
        edgeStatus.value = null
        edgeResolvedCache.clear()
        staleEdgeInputs.clear()
        inFlightEdgeInputs.clear()
        edgeCacheVersion.value++
      } else if (refreshed) {
        // Drop negative misses immediately and mark positive entries stale for
        // background re-verification (so deleted files stop linking without flicker).
        for (const [k, v] of edgeResolvedCache.entries()) {
          if (v === null) edgeResolvedCache.delete(k)
          else staleEdgeInputs.add(k)
        }
        edgeCacheVersion.value++
      }
      lastEdgeRefreshToken = token

      const serial = ++edgeStatusSerial
      const api = opts.api()
      void api.sessionWorkspaceGitStatus(agent, sessionID)
        .then(res => {
          if (disposed || serial !== edgeStatusSerial || edgeSessionKey !== key) return
          edgeStatus.value = res
          edgeCacheVersion.value++
        })
        .catch(() => {
          if (disposed || serial !== edgeStatusSerial) return
          edgeStatus.value = null
        })

      scheduleEdgeResolve()
    },
    { immediate: true },
  )

  const messageSignature = computed(() => {
    if (!edgeModeActive.value) return ''
    return opts.messages()
      .filter(m => m.role === 'assistant' && !m.streaming)
      .map(m => `${m.id}:${m.content.length}:${m.progress?.trace?.length ?? 0}:${m.tools?.length ?? 0}`)
      .join('|')
  })

  watch(messageSignature, () => {
    if (edgeModeActive.value) scheduleEdgeResolve()
  })

  const edgeIndex = computed<FileLinkIndex | undefined>(() => {
    if (!edgeModeActive.value) return undefined
    edgeCacheVersion.value
    const gitFiles = new Map<string, ResolvedWorkspaceFile>()
    const knownFiles: ResolvedWorkspaceFile[] = []
    const folderRoots: Array<{ folderId: string; root: string }> = []

    for (const folder of edgeStatus.value?.folders ?? []) {
      if (folder.path) {
        folderRoots.push({ folderId: folder.folderId, root: folder.path.replace(/\\/g, '/').replace(/\/+$/, '') })
      }
      for (const file of folder.files ?? []) {
        if (!file.path || (file.status ?? '').includes('D')) continue
        const clean = normalizeRelative(file.path)
        const hostPath = folder.path ? `${folder.path.replace(/\\/g, '/').replace(/\/+$/, '')}/${clean}` : undefined
        const resolved: ResolvedWorkspaceFile = {
          path: clean,
          folderId: folder.folderId,
          ...(hostPath ? { hostPath } : {}),
        }
        knownFiles.push(resolved)
        if (!gitFiles.has(clean)) gitFiles.set(clean, resolved)
        gitFiles.set(`${folder.folderId}/${clean}`, resolved)
      }
    }

    const resolvedByCanonical = new Map<string, ResolvedWorkspaceFile>()
    for (const val of edgeResolvedCache.values()) {
      if (!val) continue
      knownFiles.push(val)
      if (!resolvedByCanonical.has(val.path)) resolvedByCanonical.set(val.path, val)
      if (val.folderId) resolvedByCanonical.set(`${val.folderId}/${val.path}`, val)
      if (val.hostPath) resolvedByCanonical.set(val.hostPath.replace(/\\/g, '/'), val)
    }

    const basenameMap = buildBasenameMap(knownFiles)

    return {
      resolve(rawPath: string): ResolvedWorkspaceFile | null {
        const trimmed = rawPath.trim()
        if (!trimmed) return null
        if (edgeResolvedCache.has(trimmed)) {
          const hit = edgeResolvedCache.get(trimmed)
          if (hit) return hit
        }
        const normalized = trimmed.replace(/\\/g, '/')
        const hostCanon = resolvedByCanonical.get(normalized)
        if (hostCanon) return hostCanon
        for (const { folderId, root } of folderRoots) {
          if (normalized.startsWith(`${root}/`)) {
            const rel = normalizeRelative(normalized.slice(root.length + 1))
            const gitHit = gitFiles.get(`${folderId}/${rel}`)
            if (gitHit) return gitHit
            const canonHit = resolvedByCanonical.get(`${folderId}/${rel}`)
            if (canonHit) return canonHit
          }
        }
        const rel = normalizeRelative(normalized)
        const gitHit = gitFiles.get(rel)
        if (gitHit) return gitHit
        const canonHit = resolvedByCanonical.get(rel)
        if (canonHit) return canonHit
        if (!rel.includes('/')) {
          return basenameMap.get(rel) ?? null
        }
        return null
      },
    }
  })

  const fileLinkIndex = computed<FileLinkIndex | undefined>(() =>
    projectIndex.value ?? edgeIndex.value,
  )

  return { fileLinkIndex }
}
