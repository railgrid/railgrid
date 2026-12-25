// Starter prompts for opening the Agents overlay or agent composer to author,
// improve, or customize a workspace Skill with the built-in system:build-skill
// guide.

export function buildNewSkillDraft(): string {
  return 'Use the system:build-skill skill to help me design and create a new workspace skill.'
}

export function improveWorkspaceSkillDraft(skillName: string, displayName?: string): string {
  const cleanName = skillName.trim()
  const label = displayName?.trim()
  const suffix = label && label !== cleanName ? ` (${label})` : ''
  return `Use the system:build-skill skill to review and improve the workspace skill workspace:${cleanName}${suffix}.`
}

export function customizeReadOnlySkillDraft(skillID: string, displayName?: string): string {
  const cleanID = skillID.trim()
  const label = displayName?.trim()
  const suffix = label ? ` (${label})` : ''
  return `Use the system:build-skill skill to create a customized workspace copy of ${cleanID}${suffix}.`
}
