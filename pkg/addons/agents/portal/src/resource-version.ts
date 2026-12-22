import type { Agent } from './types'

export function isNewerResourceVersion(candidate: string, current: string): boolean {
  if (!candidate) return false
  if (!current) return true
  if (/^\d+$/.test(candidate) && /^\d+$/.test(current)) {
    try { return BigInt(candidate) > BigInt(current) } catch { /* fall through */ }
  }
  return candidate !== current
}

export function pickFreshAgent(stored: Agent | undefined, patched: Agent): Agent {
  if (!stored) return patched
  const sGen = stored.metadata.generation
  const pGen = patched.metadata.generation
  if (typeof sGen === 'number' && typeof pGen === 'number' && sGen !== pGen) {
    return pGen > sGen ? patched : stored
  }
  const sVer = stored.metadata.resourceVersion || ''
  const pVer = patched.metadata.resourceVersion || ''
  if (!sVer) return patched
  if (!pVer) return stored
  return isNewerResourceVersion(pVer, sVer) ? patched : stored
}
