// Whether a person may type to an Agent yet, and if not, the one line that
// says what it is waiting for. The controller reports each step as a
// condition (pkg/addons/agents/apis/v1alpha1/conditions.go) and folds them
// into Ready; the chat composer and "Run now" stay disabled until Ready is
// True and the Agent's ServiceAccount has its permissions (PermissionsReady),
// so a first message cannot fail on a permission error.
//
// The rules:
//   - no Agent read yet: loading;
//   - Ready and PermissionsReady both True, about this generation: ready;
//   - otherwise the first condition, in step order, that is False for a
//     reason a person must fix (BLOCKING_REASONS) is shown with its message
//     and where to fix it; failing that, the first step that is not True is
//     shown as what it is waiting for. IdentityReady and PermissionsReady
//     count when missing (a fresh Agent reports nothing yet); the other
//     steps once they are reported; and with every step True but Ready not,
//     "Finishing setup…".

import type { Agent, Condition } from './types'

export type ReadinessFix = 'config' | 'models'

export interface AgentReadiness {
  ready: boolean
  // loading: the Agent is not read yet; waiting: the controller is still
  // setting it up; blocked: a person must change something first.
  state: 'loading' | 'waiting' | 'blocked' | 'ready'
  // line is the one sentence the composer shows while not ready.
  line: string
  // condition is the type the line is about, when one is.
  condition?: string
  // reason is the raw condition reason when blocked (e.g. NotFound, ModelNotReady).
  reason?: string
  // fix is where a blocked Agent is fixed, with the link's label.
  fix?: ReadinessFix
  fixLabel?: string
}

// The steps, in the order a fresh Agent passes them.
export const AGENT_STEPS: ReadonlyArray<{ type: string; waiting: string }> = [
  { type: 'IdentityReady', waiting: 'Setting up the agent’s identity…' },
  { type: 'PermissionsReady', waiting: 'Setting up permissions…' },
  { type: 'ModelUsable', waiting: 'Checking the agent’s model…' },
  { type: 'ToolConnectionsUsable', waiting: 'Checking the agent’s tool connections…' },
  { type: 'SkillsResolved', waiting: 'Resolving the agent’s skills…' },
  { type: 'ChannelsResolved', waiting: 'Resolving the agent’s channels…' },
  { type: 'BackendReady', waiting: 'Waiting for the agent’s runtime…' },
  { type: 'Validated', waiting: 'Checking the agent’s configuration…' },
]

const REQUIRED_STEPS = new Set(['IdentityReady', 'PermissionsReady'])

// Reasons a person must act on: waiting does not clear them.
export const BLOCKING_REASONS = new Set([
  'InvalidSpec', 'NotFound', 'ModelNotReady', 'NotAHarnessCredential', 'HarnessNotReady',
  'HarnessHostAuthDisabled', 'HarnessHostAuthRequired',
  'ChannelConflict', 'SecretMissing', 'SecretIncomplete', 'UnknownAgentRef',
])

function find(agent: Agent, type: string): Condition | undefined {
  return agent.status?.conditions?.find(c => c.type === type)
}

// stale: the condition was written for an older spec than the one there now.
function stale(agent: Agent, c: Condition | undefined): boolean {
  const generation = agent.metadata.generation
  return !!c?.observedGeneration && !!generation && c.observedGeneration < generation
}

function fixFor(type: string, reason: string, isHarness = false): { fix: ReadinessFix; fixLabel: string } {
  // A Model that is there but not usable is fixed on the ai add-on's models
  // page; naming another one (or none) is the agent's configuration. Harness
  // agents do not use Model CRs, so their ModelUsable blockers point to config.
  if (!isHarness && type === 'ModelUsable' && (reason === 'NotFound' || reason === 'ModelNotReady')) {
    return { fix: 'models', fixLabel: 'Open models' }
  }
  return { fix: 'config', fixLabel: 'Open configuration' }
}

export function agentReadiness(agent: Agent | null | undefined): AgentReadiness {
  if (!agent) return { ready: false, state: 'loading', line: 'Loading the agent…' }
  const ready = find(agent, 'Ready')
  const permissions = find(agent, 'PermissionsReady')
  if (ready?.status === 'True' && permissions?.status === 'True' && !stale(agent, ready) && !stale(agent, permissions)) {
    return { ready: true, state: 'ready', line: '' }
  }
  for (const step of AGENT_STEPS) {
    const c = find(agent, step.type)
    if (c && c.status === 'False' && !stale(agent, c) && BLOCKING_REASONS.has(c.reason ?? '')) {
      return {
        ready: false, state: 'blocked', condition: step.type,
        reason: c.reason,
        line: c.message?.trim() || `${step.type}: ${c.reason}`,
        ...fixFor(step.type, c.reason ?? '', agent.spec.runtime?.type === 'Harness'),
      }
    }
  }
  for (const step of AGENT_STEPS) {
    const c = find(agent, step.type)
    if (!c || c.status !== 'True' || stale(agent, c)) {
      // Identity and permissions are what every Agent waits on; the other
      // steps count once the controller reports them (some may be folded
      // into PermissionsReady).
      if (!c && !REQUIRED_STEPS.has(step.type)) continue
      return { ready: false, state: 'waiting', condition: step.type, line: step.waiting }
    }
  }
  return { ready: false, state: 'waiting', condition: 'Ready', line: 'Finishing setup…' }
}

export interface SetupStep {
  type: string
  label: string
  state: 'done' | 'current' | 'pending' | 'blocked'
  message?: string
}

const STEP_LABELS: Record<string, string> = {
  IdentityReady: 'Identity', PermissionsReady: 'Permissions', ModelUsable: 'Model',
  ToolConnectionsUsable: 'Tool connections', SkillsResolved: 'Skills', ChannelsResolved: 'Channels',
  BackendReady: 'Runtime', Validated: 'Configuration',
}

// agentSetupSteps is the checklist a not-ready Agent's chat shows: identity
// and permissions always (they are what a fresh Agent waits on), the other
// steps as the controller reports them.
export function agentSetupSteps(agent: Agent | null | undefined): SetupStep[] {
  const verdict = agentReadiness(agent)
  const steps: SetupStep[] = []
  for (const step of AGENT_STEPS) {
    const c = agent ? find(agent, step.type) : undefined
    if (!c && !REQUIRED_STEPS.has(step.type)) continue
    const label = STEP_LABELS[step.type] ?? step.type
    if (verdict.condition === step.type) {
      steps.push({ type: step.type, label, state: verdict.state === 'blocked' ? 'blocked' : 'current', message: verdict.line })
    } else if (c?.status === 'True' && !(agent && stale(agent, c))) {
      steps.push({ type: step.type, label, state: 'done' })
    } else {
      steps.push({ type: step.type, label, state: 'pending' })
    }
  }
  return steps
}

// isNotReadyAnswer: the turn path refused because the Agent is not ready
// (409 "not ready: <reason>"); a turn already running is a 409 too, with
// its own code, and is not this.
export function isNotReadyAnswer(error: unknown): boolean {
  const e = error as { status?: number; code?: string; message?: string } | null
  if (!e || e.status !== 409) return false
  if (e.code === 'not_ready' || e.code === 'NotReady') return true
  return /\bnot[ _]ready\b/i.test(e.message ?? '')
}

// notReadyText is the refusal as it is shown in place.
export function notReadyText(error: unknown): string {
  const message = ((error as { message?: string } | null)?.message ?? '').trim()
  return message || 'The agent is not ready yet.'
}

// A Refusal is a 409 "not ready" the server answered while the page read
// the Agent as ready: it holds the composer until the Agent changes (a new
// resourceVersion) or, if it never does, for a few seconds.
export interface Refusal {
  message: string
  resourceVersion: string
  until: number
}

export function refusalHolds(refusal: Refusal, resourceVersion: string | undefined, now: number): boolean {
  return now < refusal.until && (resourceVersion ?? '') === refusal.resourceVersion
}

export function applyRefusal<T extends { ready: boolean; state: string; line: string; condition?: string }>(verdict: T, refusal: Refusal | null, resourceVersion: string | undefined): T {
  if (!refusal || !verdict.ready || (resourceVersion ?? '') !== refusal.resourceVersion) return verdict
  return { ...verdict, ready: false, state: 'waiting', line: refusal.message, condition: 'Ready' }
}

// The follow's backoff: quick at first, while the controller is creating
// the identity and its role, then settling at 15s.
const DELAYS = [1000, 1500, 2000, 3000, 5000, 8000, 12000, 15000]
export function readinessPollDelay(attempt: number): number {
  return DELAYS[Math.min(Math.max(attempt, 0), DELAYS.length - 1)]
}

export function pickHealthyFallbackAgent(agents: readonly Agent[], preferredName?: string): string {
  const ready = agents.filter(a => agentReadiness(a).ready)
  if (!ready.length) return ''
  const preferred = preferredName?.trim()
  if (preferred && ready.some(a => a.metadata.name === preferred)) return preferred
  if (ready.some(a => a.metadata.name === 'assistant')) return 'assistant'
  if (ready.some(a => a.metadata.name === 'workspace-assistant')) return 'workspace-assistant'
  return ready[0]?.metadata.name || ''
}
