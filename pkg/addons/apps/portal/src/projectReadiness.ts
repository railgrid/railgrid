// Whether a person may type to a Project's assistant yet, and if not, the
// one line that says what it is waiting for. The Project's controller gives
// it a ServiceAccount (IdentityReady), assigns it a model (ModelAssigned:
// spec.model, else the Studio's default, else the workspace's default Model,
// else the first Ready one; the choice is status.model), grants the
// ServiceAccount `use` of it (PermissionsReady) and folds them into Ready.
// The assistant's composer and model picker stay disabled until Ready is
// True, so a first message cannot fail on a permission error.
//
// The rules:
//   - no Project object read yet: loading;
//   - Ready True, about this generation: ready;
//   - ModelAssigned False is always a person's to fix (the workspace has no
//     usable Model, or spec.model names one that is not there), shown first;
//     so is another step False for a reason in BLOCKING_REASONS;
//   - otherwise the first step, in order, that is not True; a missing step
//     counts (a fresh Project reports nothing yet), and with every step True
//     but Ready not, "Finishing setup…".

export interface ProjectCondition {
  type: string
  status: string
  reason?: string
  message?: string
  observedGeneration?: number
}

// The slice of the Project object this reads (api/index.ts ProjectCR).
export interface ProjectReadinessObject {
  metadata?: { generation?: number; resourceVersion?: string }
  spec?: { model?: string }
  status?: { model?: string; conditions?: ProjectCondition[] }
}

export type ProjectReadinessFix = 'models' | 'settings'

export interface ProjectReadiness {
  ready: boolean
  state: 'loading' | 'waiting' | 'blocked' | 'ready'
  line: string
  condition?: string
  fix?: ProjectReadinessFix
  fixLabel?: string
}

export const PROJECT_STEPS: ReadonlyArray<{ type: string; waiting: string }> = [
  { type: 'IdentityReady', waiting: 'Setting up the project’s identity…' },
  { type: 'PermissionsReady', waiting: 'Setting up permissions…' },
  { type: 'ModelAssigned', waiting: 'Assigning a model…' },
]

export const BLOCKING_REASONS = new Set(['InvalidSpec', 'NotFound', 'NoModel', 'NoUsableModel', 'ModelNotFound'])

function find(project: ProjectReadinessObject, type: string): ProjectCondition | undefined {
  return project.status?.conditions?.find((c) => c.type === type)
}

function stale(project: ProjectReadinessObject, c: ProjectCondition | undefined): boolean {
  const generation = project.metadata?.generation
  return !!c?.observedGeneration && !!generation && c.observedGeneration < generation
}

function blocked(project: ProjectReadinessObject, type: string, c: ProjectCondition): ProjectReadiness {
  const chosen = project.spec?.model?.trim()
  const line = c.message?.trim()
    || (type === 'ModelAssigned'
      ? chosen ? `The project’s model “${chosen}” cannot be used.` : 'This workspace has no model the project can use.'
      : `${type}: ${c.reason}`)
  // A chosen model that cannot be used is changed in project settings; no
  // usable model at all is the ai add-on's models page.
  const fix: ProjectReadinessFix = type === 'ModelAssigned' && chosen ? 'settings' : 'models'
  return { ready: false, state: 'blocked', condition: type, line, fix, fixLabel: fix === 'settings' ? 'Open project settings' : 'Open models' }
}

export function projectReadiness(project: ProjectReadinessObject | null | undefined): ProjectReadiness {
  if (!project) return { ready: false, state: 'loading', line: 'Loading the project…' }
  const ready = find(project, 'Ready')
  if (ready?.status === 'True' && !stale(project, ready)) return { ready: true, state: 'ready', line: '' }
  for (const step of PROJECT_STEPS) {
    const c = find(project, step.type)
    if (!c || c.status !== 'False' || stale(project, c)) continue
    if (step.type === 'ModelAssigned' || BLOCKING_REASONS.has(c.reason ?? '')) return blocked(project, step.type, c)
  }
  for (const step of PROJECT_STEPS) {
    const c = find(project, step.type)
    if (!c || c.status !== 'True' || stale(project, c)) return { ready: false, state: 'waiting', condition: step.type, line: step.waiting }
  }
  return { ready: false, state: 'waiting', condition: 'Ready', line: 'Finishing setup…' }
}

// The source a Project was created with, and its sandbox, as the Project's
// controllers report them. They never hold the assistant back (they are not
// part of Ready), but a person is told when one is still under way or needs
// them:
//   - RepositoryClaimed False: the repository to import cannot be had (another
//     project holds it, it is gone);
//   - SourceSeeded: the scaffold or the imported tree is being laid down
//     (reason Seeding), or failed;
//   - DevelopmentSynced False: the sandbox does not run the working copy yet,
//     or refused it.
export const SETUP_STEPS: ReadonlyArray<{ type: string; waiting: string }> = [
  { type: 'RepositoryClaimed', waiting: 'Claiming the repository to import…' },
  { type: 'SourceSeeded', waiting: 'Laying down the project’s source…' },
  { type: 'DevelopmentSynced', waiting: 'Syncing the development sandbox…' },
]

// The reasons a setup step stays False until a person acts.
export const SETUP_FAILURES = new Set(['ClaimedByAnotherProject', 'ClaimedByEarlierProject', 'RepositoryNotFound', 'ConnectionMismatch', 'RepositoryNotClaimed', 'SeedFailed', 'TemplateNotFound', 'SyncRefused', 'SyncFailed', 'NoSandbox'])

// The pending reasons, which only wait.
const SETUP_PENDING = new Set(['Seeding', 'WaitingForSandbox'])

export interface ProjectSetup {
  state: 'ok' | 'waiting' | 'failed'
  line: string
  condition?: string
}

export function projectSetup(project: ProjectReadinessObject | null | undefined): ProjectSetup {
  if (!project) return { state: 'ok', line: '' }
  for (const step of SETUP_STEPS) {
    const c = find(project, step.type)
    if (!c || c.status !== 'False' || stale(project, c)) continue
    if (SETUP_FAILURES.has(c.reason ?? '')) return { state: 'failed', condition: step.type, line: c.message?.trim() || `${step.type}: ${c.reason}` }
  }
  for (const step of SETUP_STEPS) {
    const c = find(project, step.type)
    if (c && c.status === 'False' && SETUP_PENDING.has(c.reason ?? '')) return { state: 'waiting', condition: step.type, line: c.message?.trim() || step.waiting }
  }
  return { state: 'ok', line: '' }
}

// projectModel is the model a thread with none of its own runs on: what
// the controller assigned.
export function projectModel(project: ProjectReadinessObject | null | undefined): string {
  return project?.status?.model?.trim() ?? ''
}

// isNotReadyAnswer: the turn path refused because the Project is not ready
// (409 "not ready: <reason>"); another 409 (a turn already running) is not.
export function isNotReadyAnswer(error: unknown): boolean {
  const e = error as { status?: number; reason?: string; code?: string; message?: string } | null
  if (!e || e.status !== 409) return false
  if (e.reason === 'not_ready' || e.reason === 'NotReady' || e.code === 'not_ready') return true
  return /\bnot[ _]ready\b/i.test(e.message ?? '')
}

export function notReadyText(error: unknown): string {
  const message = ((error as { message?: string } | null)?.message ?? '').trim()
  return message || 'The project is not ready yet.'
}

// A Refusal holds a ready-looking Project as not ready after a 409, until
// the object changes or a few seconds pass.
export interface Refusal {
  message: string
  resourceVersion: string
  until: number
}

export function refusalHolds(refusal: Refusal, resourceVersion: string | undefined, now: number): boolean {
  return now < refusal.until && (resourceVersion ?? '') === refusal.resourceVersion
}

export function applyRefusal(verdict: ProjectReadiness, refusal: Refusal | null, resourceVersion: string | undefined): ProjectReadiness {
  if (!refusal || !verdict.ready || (resourceVersion ?? '') !== refusal.resourceVersion) return verdict
  return { ready: false, state: 'waiting', condition: 'Ready', line: refusal.message }
}

// ---- the request a project was created from -----------------------------------
//
// It is held until the Project is ready and then sent as the first turn of
// a new thread; a turn refused as not ready puts it back on hold, at most
// MAX_HELD_REFUSALS times, after which it stays in the composer for the
// person to send.

export const MAX_HELD_REFUSALS = 3

export type InitialMessageStep = 'idle' | 'send' | 'hold'

// initialMessageStep decides, once the workbench has loaded its threads and
// models, what to do with an initial message not yet taken.
export function initialMessageStep(input: { message?: string; taken: boolean; loaded: boolean; ready: boolean }): InitialMessageStep {
  if (input.taken || !input.loaded || !input.message?.trim()) return 'idle'
  return input.ready ? 'send' : 'hold'
}

// heldMessageDue: a held message is sent when the Project turns ready and
// nothing else is being sent.
export function heldMessageDue(input: { held: string; ready: boolean; sending: boolean; refusals: number }): boolean {
  return !!input.held.trim() && input.ready && !input.sending && input.refusals < MAX_HELD_REFUSALS
}

const DELAYS = [1000, 1500, 2000, 3000, 5000, 8000, 12000, 15000]
export function readinessPollDelay(attempt: number): number {
  return DELAYS[Math.min(Math.max(attempt, 0), DELAYS.length - 1)]
}
