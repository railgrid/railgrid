// The turn's plan: App Studio's assistantPlan.ts, fed by the journal's
// x.apps.plan events (the ADK runtime's write_todos, adk.PlanEvent). Each
// update replaces the last.

import type { Plan, PlanStep } from './types'

// The server bounds a plan at 32 steps of 200 runes; v1's 50 x 120 bytes
// would refuse a plan v2 accepts, so the bounds follow the server.
const maxPlanSteps = 32
const maxPlanLabelRunes = 200

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isPlanLabel(value: unknown, required: boolean): value is string {
  return typeof value === 'string' && [...value].length <= maxPlanLabelRunes && (!required || value.trim().length > 0)
}

function isPlanStepStatus(value: unknown): value is PlanStep['status'] {
  return value === 'pending' || value === 'in_progress' || value === 'completed'
}

export function parseAssistantPlan(value: unknown): Plan | undefined {
  if (!isRecord(value) || !Array.isArray(value.steps) || value.steps.length === 0 || value.steps.length > maxPlanSteps) return undefined
  let inProgress = 0
  const steps: PlanStep[] = []
  for (const raw of value.steps) {
    if (!isRecord(raw) || !isPlanLabel(raw.content, true) || !isPlanLabel(raw.activeForm ?? '', false) || !isPlanStepStatus(raw.status)) return undefined
    if (raw.status === 'in_progress' && ++inProgress > 1) return undefined
    const step: PlanStep = { content: raw.content, status: raw.status }
    if (typeof raw.activeForm === 'string' && raw.activeForm) step.activeForm = raw.activeForm
    steps.push(step)
  }
  return { steps }
}

export function assistantPlanProgress(plan: Plan): { completed: number; total: number; activeLabel: string } {
  const active = plan.steps.find(step => step.status === 'in_progress')
  return {
    completed: plan.steps.filter(step => step.status === 'completed').length,
    total: plan.steps.length,
    activeLabel: active?.activeForm || active?.content || '',
  }
}

export function assistantPlanSummary(plan: Plan): string {
  const { completed, total, activeLabel } = assistantPlanProgress(plan)
  const progress = `${completed} of ${total} steps`
  if (completed === total) return progress
  const building = `Building · ${progress}`
  return activeLabel ? `${building} · ${activeLabel}` : building
}
