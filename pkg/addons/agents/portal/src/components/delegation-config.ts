// What the delegates and self-configuration sections read and write of an
// Agent's spec, kept apart from the component so it is tested on its own.

import type { Agent, AgentSelfConfiguration, SelfConfigApproval, SelfConfigScope } from '../types'

export const SELF_CONFIG_SCOPES: { name: SelfConfigScope; label: string }[] = [
  { name: 'Prompt', label: 'Its system prompt and description' },
  { name: 'Triggers', label: 'Its triggers and schedules: tasks, filters, timing, and creating or deleting them' },
  { name: 'Memory', label: 'Its memory settings' },
]

export const SELF_CONFIG_APPROVAL_OPTIONS: { value: SelfConfigApproval; label: string }[] = [
  { value: 'Unattended', label: 'Changes made with nobody watching' },
  { value: 'Always', label: 'Every change' },
  { value: 'Never', label: 'No change — apply them directly' },
]

export function delegateNames(agent: Agent): string[] {
  return (agent.spec?.delegates || []).map(d => d.name).filter(Boolean)
}

// delegatesNext is the delegates after turning one on or off, in order.
export function delegatesNext(agent: Agent, delegate: string, on: boolean): string[] {
  const current = delegateNames(agent)
  return on ? [...new Set([...current, delegate])] : current.filter(name => name !== delegate)
}

// selfConfigOf is the stored block spelled out: empty scopes on the object
// means every scope, which the checkboxes show as all checked.
export function selfConfigOf(agent: Agent | undefined): { enabled: boolean; scopes: SelfConfigScope[]; approval: SelfConfigApproval } {
  const sc = agent?.spec?.selfConfiguration
  const scopes = sc?.scopes?.map(scope => scope.name) ?? []
  return {
    enabled: Boolean(sc?.enabled),
    scopes: scopes.length ? scopes : SELF_CONFIG_SCOPES.map(scope => scope.name),
    approval: sc?.approval || 'Unattended',
  }
}

// selfConfigBlock is the whole block after change, or null for one that may
// not be saved (enabled with no scope). Scopes are always written out, so a
// scope added later is not granted to this agent without anyone choosing it.
export function selfConfigBlock(agent: Agent, change: Partial<ReturnType<typeof selfConfigOf>>): AgentSelfConfiguration | null {
  const next = { ...selfConfigOf(agent), ...change }
  if (next.enabled && next.scopes.length === 0) return null
  return {
    enabled: next.enabled,
    scopes: SELF_CONFIG_SCOPES.filter(scope => next.scopes.includes(scope.name)).map(scope => ({ name: scope.name })),
    approval: next.approval,
  }
}

// validateSpawnLimit checks a limit field: blank, or a whole number from 1
// to max.
export function validateSpawnLimit(raw: string, max: number): string {
  const v = raw.trim()
  if (!v) return ''
  if (!/^\d+$/.test(v) || Number(v) < 1 || Number(v) > max) return `Enter a whole number from 1 to ${max}, or leave blank.`
  return ''
}
