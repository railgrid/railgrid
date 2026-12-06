// A delegated run's lineage, as the add-on labels it (engine/delegation.go,
// runs.ParentLabels).

import type { Run } from '../types'

export const RUN_PARENT_RUN_LABEL = 'agents.ai.railgrid.ai/parent-run'

// childRunsOf is the runs, of those listed by the parent-run label, that the
// run named parent handed over (a long name is cut to fit a label, so the
// spec decides), oldest first.
export function childRunsOf(parent: string, runs: readonly Run[]): Run[] {
  return runs
    .filter(run => run.spec.parentRunRef?.name === parent)
    .sort((a, b) => (a.metadata.creationTimestamp || '').localeCompare(b.metadata.creationTimestamp || '') || a.metadata.name.localeCompare(b.metadata.name))
}
