// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

// Resuming a parked harness requires a nonempty resolution. This instruction
// communicates the skip without supplying a product decision.
export const skippedQuestionResponse = 'The user skipped this question without answering. Continue with the task where possible. If the missing decision prevents progress, explain what remains blocked.'

export interface QuestionPresentation {
  prompt: string
  options: { label: string; description: string }[]
}

/** Codex's runner renders a single structured question with this Options block.
 * Keep arbitrary prose and multi-question prompts intact for a text answer. */
export function questionPresentation(value?: string): QuestionPresentation {
  const prompt = value?.trim() || 'The agent is waiting for an answer.'
  const [heading, choices, extra] = prompt.split('\nOptions:\n')
  const plain = { prompt, options: [] }
  if (extra !== undefined || !choices || !heading || heading.includes('\n')) return plain
  const rows = choices.split('\n')
  if (rows.length < 2 || rows.length > 8) return plain
  const options: QuestionPresentation['options'] = []
  for (const row of rows) {
    const match = /^- ([^:]+): (.+)$/.exec(row)
    if (!match) return plain
    const label = match[1].trim()
    const description = match[2].trim()
    if (!label || !description || options.some(option => option.label === label)) return plain
    options.push({ label, description })
  }
  return { prompt: heading, options }
}

export interface QuestionKeydownOptions {
  disabled: boolean
  optionsCount: number
  onSelect: (index: number) => void
  onEnter: () => void
}

export function focusQuestionCustomInput(event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (target?.tagName === 'INPUT' || target?.closest?.('button')) return
  const container = event.currentTarget as HTMLElement | null
  container?.querySelector<HTMLInputElement>('input[type="text"]')?.focus()
}

export function handleQuestionKeydown(event: KeyboardEvent, opts: QuestionKeydownOptions): void {
  if (opts.disabled || event.metaKey || event.ctrlKey || event.altKey) return
  const target = event.target as HTMLElement | null
  const isTextInput = (target?.tagName === 'INPUT' && (target as HTMLInputElement).type === 'text')
    || target?.tagName === 'TEXTAREA'
    || target?.isContentEditable
  if (isTextInput) return
  if (event.key === 'Enter') {
    if (target?.tagName === 'INPUT' && (target as HTMLInputElement).type === 'radio') {
      event.preventDefault()
      opts.onEnter()
    }
    return
  }
  if (!/^[1-9]$/.test(event.key) || opts.optionsCount < 1) return
  const num = Number(event.key)
  const container = event.currentTarget as HTMLElement | null
  if (num >= 1 && num <= opts.optionsCount) {
    event.preventDefault()
    opts.onSelect(num - 1)
    container?.querySelectorAll<HTMLInputElement>('input[type="radio"]')[num - 1]?.focus()
  } else if (num === opts.optionsCount + 1) {
    event.preventDefault()
    container?.querySelector<HTMLInputElement>('input[type="text"]')?.focus()
  }
}
