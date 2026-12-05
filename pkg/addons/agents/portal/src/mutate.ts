// One mutation helper (v1's): optimistic local edit → request → toast →
// slice refresh, rolling the optimistic edit back when the request fails.
// Views describe what they want changed; the mechanics live here.

import { toast } from '@portal/portalkit/toast'
import type { AppStore, SliceKey } from './store'

export interface MutateOptions<T> {
  // run performs the write. Its resolved value is returned to the caller.
  run: () => Promise<T>
  // success message; omit for silent success.
  success?: string
  // failure prefixes the server's message, e.g. "Save failed".
  failure: string
  // optimistic applies the change locally before the request; rollback undoes
  // it if the request fails. Both are local only.
  optimistic?: () => void
  rollback?: () => void
  // onFailure sees the failure; true means the caller shows its own feedback.
  onFailure?: (error: unknown) => boolean | void
  // reload names the store slices to refresh once the write lands.
  reload?: SliceKey[]
  // Keep a row action busy until its replacement snapshot has been fetched.
  awaitReload?: boolean
  // action attaches a follow-up button to the success toast (e.g. "View run").
  action?: { label: string; run: () => void }
}

// mutate returns the write's result, or undefined if it failed.
export async function mutate<T>(store: AppStore, opts: MutateOptions<T>): Promise<T | undefined> {
  opts.optimistic?.()
  try {
    const res = await opts.run()
    if (opts.success) toast('ok', opts.success, opts.action)
    const reads = opts.reload?.map(key => store.refresh(key)) ?? []
    if (opts.awaitReload) await Promise.all(reads)
    return res
  } catch (e) {
    const handled = opts.onFailure?.(e) === true
    opts.rollback?.()
    if (!handled) toast('error', `${opts.failure}: ${(e as Error).message}`)
    // A rejected write may still have partly applied: read again.
    for (const key of opts.reload || []) void store.refresh(key)
    return undefined
  }
}
