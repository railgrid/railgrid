// followRun waits on a run that was just started (runs/{name}/wait) and says
// how it went, where v1 left the person to poll the Activity page: a toast
// when it ends or parks for a person, with a link to the run.

import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../api'
import { runOutcome } from '../runs'

// The longest one wait call holds the request open (README: at most 300).
const WAIT_SECONDS = 120

export async function followRun(api: ApiClient, runID: string, label: string, view: () => void, isCurrent: () => boolean = () => true): Promise<void> {
  let run
  try {
    run = await api.waitRun(runID, WAIT_SECONDS)
  } catch {
    // The run is the record; the toast is a convenience.
    return
  }
  if (!isCurrent()) return
  const outcome = runOutcome(run)
  if (!outcome) return
  toast(outcome.tone, `${label} ${outcome.text}`, { label: 'View run', run: view })
}
