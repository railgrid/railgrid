import { isSessionIDConflict } from './api'

// createSessionForDraft creates the session a new chat's first message goes
// to, under the id the chat minted for its draft (so files attached before the
// first message already belong to it).
//
// If that id already names a session, create-session answers 409 "conflict":
// the draft id was spent by an earlier send. The chat must not be stuck on
// it, so a fresh id is minted (mint also hands it to the composer for the
// next try) and, when nothing ties the message to the old id (no attached
// files) and the caller is still current, creation is tried once more with it.
export async function createSessionForDraft<T extends { id: string }>(
  create: (id: string) => Promise<T>,
  draftID: string,
  opts: { mint: () => string; canRetry: () => boolean },
): Promise<{ created: T; retried: boolean }> {
  try {
    return { created: await create(draftID), retried: false }
  } catch (error) {
    if (!isSessionIDConflict(error)) throw error
    const fresh = opts.mint()
    if (!opts.canRetry()) throw error
    return { created: await create(fresh), retried: true }
  }
}
