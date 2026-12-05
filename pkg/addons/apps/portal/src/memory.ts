// The project's memory (spec.memory: goals, requirements, constraints) as
// the settings form edits it: one item per line.

import type { ProjectMemory } from './types'

export interface MemoryDrafts {
  goals: string
  requirements: string
  constraints: string
}

export function memoryToDrafts(memory: ProjectMemory | null | undefined): MemoryDrafts {
  return {
    goals: (memory?.goals ?? []).join('\n'),
    requirements: (memory?.requirements ?? []).join('\n'),
    constraints: (memory?.constraints ?? []).join('\n'),
  }
}

function lines(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of text.split(/\r?\n/)) {
    const item = raw.replace(/^\s*[-*•]\s+/, '').trim()
    if (!item || seen.has(item)) continue
    seen.add(item)
    out.push(item)
  }
  return out
}

// memoryFromDrafts is the spec.memory the drafts mean. The kind requires all
// three lists, so an empty one is [] rather than absent.
export function memoryFromDrafts(drafts: MemoryDrafts): Required<ProjectMemory> {
  return { goals: lines(drafts.goals), requirements: lines(drafts.requirements), constraints: lines(drafts.constraints) }
}
