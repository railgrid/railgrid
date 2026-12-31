// An organization's own add-on's pages: whether this person's console may
// load them, as the hub answers it on the workspace's AddonBinding
// (status.ui, pkg/virtual-workspaces/extensions/addonbindingui.go), and what
// the add-on page does when the answer changes.
//
// The hub decides who runs the add-on's code: its authors, and the members
// of a workspace whose admin approved the exact build. A development add-on
// runs for its authors alone. The console only follows the answer; it never
// loads an organization's script from anywhere but the granted address, and
// pins it to the digest the hub reported (addonScript.ts).
//
// A development add-on is rebuilt often. The page asks again every
// POLL_INTERVAL_MS while it is visible (and when it becomes visible); a new
// digest is a new build, which the page loads as a new element and swaps in
// (a custom element cannot be redefined, so a new build has its own name).

export const POLL_INTERVAL_MS = 15_000
export const UNAVAILABLE_POLL_INTERVAL_MS = 3_000
export const UNAVAILABLE_ESCALATE_MS = 60_000

export type AddonUIAccess = 'Allowed' | 'ApprovalRequired' | 'AuthorsOnly' | 'Disabled' | 'Unavailable'

export interface AddonUIStatus {
  access: AddonUIAccess
  digest: string
  script: string
  author: boolean
  development: boolean
  canApprove: boolean
  message: string
}

const ACCESS = new Set<AddonUIAccess>(['Allowed', 'ApprovalRequired', 'AuthorsOnly', 'Disabled', 'Unavailable'])

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

// addonUIStatus reads status.ui off an AddonBinding as the extensions API
// serves it. null when there is none (a core add-on, or one without pages)
// or it is not one the console understands.
export function addonUIStatus(binding: unknown): AddonUIStatus | null {
  if (!isRecord(binding) || !isRecord(binding.status) || !isRecord(binding.status.ui)) return null
  const ui = binding.status.ui
  if (typeof ui.access !== 'string' || !ACCESS.has(ui.access as AddonUIAccess)) return null
  const text = (value: unknown) => (typeof value === 'string' ? value : '')
  return {
    access: ui.access as AddonUIAccess,
    digest: text(ui.digest),
    script: text(ui.script),
    author: ui.author === true,
    development: ui.development === true,
    canApprove: ui.canApprove === true,
    message: text(ui.message),
  }
}

// BuildChange is what the page does with a new answer, given the build it
// shows (its digest, or '' for none):
//
//   keep         the same build, still allowed: nothing
//   load         a build to load and show (the first, or a new one)
//   unavailable  the hub could not reach the server while a build is shown:
//                keep the current build mounted and retry quickly
//   stop         no build may be shown now: detach what is shown and say why
export type BuildChange = 'keep' | 'load' | 'unavailable' | 'stop'

export function buildChange(shown: string, next: AddonUIStatus | null): BuildChange {
  if (!next) return 'stop'
  if (next.access === 'Unavailable') return shown ? 'unavailable' : 'stop'
  if (next.access !== 'Allowed' || !next.digest || !next.script) return 'stop'
  return next.digest === shown ? 'keep' : 'load'
}

export function isUnavailableEscalated(unavailableSince: number | null, now = Date.now()): boolean {
  return unavailableSince !== null && now - unavailableSince >= UNAVAILABLE_ESCALATE_MS
}

export function nextPollIntervalMs(access: AddonUIAccess | undefined, escalated: boolean, serverStopped: boolean): number {
  return access === 'Unavailable' && !escalated && !serverStopped ? UNAVAILABLE_POLL_INTERVAL_MS : POLL_INTERVAL_MS
}

// approveAddonUIRequest approves one build of the add-on's pages for the
// workspace: the digest the admin was shown.
export function approveAddonUIRequest(digest: string): RequestInit {
  return {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/merge-patch+json' },
    body: JSON.stringify({ spec: { ui: { approvedDigest: digest } } }),
  }
}
