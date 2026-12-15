// The Agents overlay remembers, in this browser, the chat that was last open
// in it for each workspace, person and agent, so a reload (or reopening the
// panel on another page) continues that chat instead of opening a blank one.
// It is a convenience only: the id is checked against the server when the
// chat opens, and forgotten when the chat is gone or not visible.

function storageKey(cluster: string, userKey: string, agent: string): string {
  return `railgrid:agents:overlay:thread:${encodeURIComponent(cluster)}:${encodeURIComponent(userKey)}:${encodeURIComponent(agent)}`
}

function storage(): Storage | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage
  } catch {
    return null
  }
}

export function readOverlayThread(cluster: string, userKey: string, agent: string): string {
  if (!cluster || !agent) return ''
  try {
    return storage()?.getItem(storageKey(cluster, userKey, agent))?.trim() || ''
  } catch {
    return ''
  }
}

export function writeOverlayThread(cluster: string, userKey: string, agent: string, threadID: string): void {
  if (!cluster || !agent) return
  try {
    const store = storage()
    if (!store) return
    const key = storageKey(cluster, userKey, agent)
    const clean = threadID.trim()
    if (clean) store.setItem(key, clean)
    else store.removeItem(key)
  } catch {
    // Storage full or denied: the overlay still works, it just won't restore.
  }
}

// forgetOverlayThread drops the remembered chat only if it is still `threadID`,
// so a stale failure never erases a newer choice.
export function forgetOverlayThread(cluster: string, userKey: string, agent: string, threadID: string): void {
  if (readOverlayThread(cluster, userKey, agent) === threadID.trim()) writeOverlayThread(cluster, userKey, agent, '')
}
