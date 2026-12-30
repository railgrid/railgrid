// Renders skill SKILL.md markdown behind the console's shared sanitizer for
// the AI add-on's Skills library reader. Leading YAML frontmatter is stripped
// before parsing so its `---` delimiters are never rendered as horizontal rules.

import { sanitizedDocumentMarkdown } from '@portal/agentkit/markdown'
import { stripSkillFrontmatter } from './skill-document'

export function renderSkillMarkdown(source: string): string {
  const body = stripSkillFrontmatter(source ?? '')
  if (!body.trim()) return ''
  return sanitizedDocumentMarkdown(body)
}
