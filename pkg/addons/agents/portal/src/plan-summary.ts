const DEFAULT_MAX_SUMMARY_CHARS = 280

function stripMarkdown(raw: string): string {
  const codeSpans: string[] = []
  let text = raw
    // Drop fenced code blocks entirely so summaries stay readable prose.
    .replace(/```[\s\S]*?```/g, ' ')
    // Replace markdown links [label](url) with just label.
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    // Strip heading markers and blockquote prefixes.
    .replace(/^\s{0,3}(?:#{1,6}|>)\s+/gm, '')
    // Strip leading bullet or numbered list markers.
    .replace(/^\s*(?:[-*+]|\d+\.)\s+/gm, '')

  // Choose a placeholder prefix guaranteed absent after fence/link stripping.
  let token = '\u0000RG_CODE_'
  while (text.includes(token)) token += 'X'
  // Protect inline code spans across emphasis stripping so identifiers stay intact.
  text = text.replace(/`([^`]+)`/g, (_m, inner: string) => {
    const idx = codeSpans.push(inner) - 1
    return `${token}${idx}\u0000`
  })

  // Loop emphasis stripping so nested **bold *italic*** and __bold _italic___
  // resolve cleanly while leaving spaced multiplication stars and snake_case intact.
  for (let pass = 0; pass < 3; pass++) {
    const next = text
      .replace(/\*\*\*([^*\s](?:[^*]*[^*\s])?)\*\*\*/g, '$1')
      .replace(/\*\*([^*\s](?:[^*]*[^*\s])?)\*\*/g, '$1')
      .replace(/\*([^*\s](?:[^*]*[^*\s])?)\*/g, '$1')
      .replace(/(?<!\w)___([^_\s](?:[^_]*[^_\s])?)___(?!\w)/g, '$1')
      .replace(/(?<!\w)__([^_\s](?:[^_]*[^_\s])?)__(?!\w)/g, '$1')
      .replace(/(?<!\w)_([^_\s](?:[^_]*[^_\s])?)_(?=(?:__)?(?!\w))/g, '$1')
    if (next === text) break
    text = next
  }

  text = text
    .replace(new RegExp(`${token}(\\d+)\\u0000`, 'g'), (_m, idx: string) => codeSpans[Number(idx)] ?? '')
    // Collapse whitespace.
    .replace(/\s+/g, ' ')
    .trim()

  return text
}

function truncateAtWord(text: string, maxChars: number): string {
  if (text.length <= maxChars) return text
  const slice = text.slice(0, maxChars - 1)
  const lastSpace = slice.lastIndexOf(' ')
  const cut = lastSpace > Math.floor(maxChars * 0.55) ? slice.slice(0, lastSpace) : slice
  return `${cut.trimEnd()}…`
}

/**
 * Produces a concise plain-text summary for the Implementation Plan review card
 * from the latest completed assistant plan markdown and/or structured ACP steps.
 */
export function extractPlanSummary(
  markdown: string,
  steps?: readonly { content: string }[],
  maxChars = DEFAULT_MAX_SUMMARY_CHARS,
): string {
  const cleaned = stripMarkdown(markdown || '')
  if (cleaned) return truncateAtWord(cleaned, maxChars)
  const stepText = (steps ?? [])
    .map(step => step.content.trim())
    .filter(Boolean)
    .slice(0, 4)
    .join(' · ')
  if (stepText) return truncateAtWord(stepText, maxChars)
  return ''
}
