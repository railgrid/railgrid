import { escapeHtml, highlightCodeLines } from './codeHighlight'

export interface CodeDiffRow {
  kind: 'hunk' | 'add' | 'del' | 'context' | 'meta'
  oldLine: number | null
  newLine: number | null
  sign: '+' | '-' | ' ' | ''
  html: string
  raw: string
}

const HUNK_HEADER_RE = /^@@\s+-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@/

function isDiffPreambleLine(line: string): boolean {
  return (
    line.startsWith('diff --git ')
    || line.startsWith('index ')
    || line.startsWith('--- ')
    || line.startsWith('+++ ')
    || line.startsWith('new file mode ')
    || line.startsWith('deleted file mode ')
    || line.startsWith('old mode ')
    || line.startsWith('new mode ')
    || line.startsWith('similarity index ')
    || line.startsWith('rename from ')
    || line.startsWith('rename to ')
  )
}

export function parseUnifiedDiff(unifiedDiff: string, filePath: string): CodeDiffRow[] {
  if (!unifiedDiff) return []
  const rawLines = unifiedDiff.replace(/\r\n/g, '\n').split('\n')
  // Drop single trailing empty line produced by trailing newline in diff output.
  if (rawLines.length > 0 && rawLines[rawLines.length - 1] === '') {
    rawLines.pop()
  }

  const intermediate: Array<{
    kind: CodeDiffRow['kind']
    oldLine: number | null
    newLine: number | null
    sign: CodeDiffRow['sign']
    codeIndex: number | null
    raw: string
  }> = []
  const codeLines: string[] = []

  let oldLine = 0
  let newLine = 0
  let inHunk = false
  const isMultiFile = rawLines.filter(l => l.startsWith('diff --git ')).length > 1

  for (const line of rawLines) {
    if (line.startsWith('diff --git ')) {
      inHunk = false
      if (isMultiFile) {
        intermediate.push({
          kind: 'meta',
          oldLine: null,
          newLine: null,
          sign: '',
          codeIndex: null,
          raw: line,
        })
      }
      continue
    }

    const hunkMatch = HUNK_HEADER_RE.exec(line)
    if (hunkMatch) {
      oldLine = Number.parseInt(hunkMatch[1], 10)
      newLine = Number.parseInt(hunkMatch[2], 10)
      inHunk = true
      intermediate.push({
        kind: 'hunk',
        oldLine: null,
        newLine: null,
        sign: '',
        codeIndex: null,
        raw: line,
      })
      continue
    }

    if (!inHunk && isDiffPreambleLine(line)) {
      continue
    }

    if (line.startsWith('\\ ')) {
      intermediate.push({
        kind: 'meta',
        oldLine: null,
        newLine: null,
        sign: '',
        codeIndex: null,
        raw: line,
      })
      continue
    }

    if (inHunk && line.startsWith('+')) {
      const code = line.slice(1)
      const codeIndex = codeLines.length
      codeLines.push(code)
      intermediate.push({
        kind: 'add',
        oldLine: null,
        newLine: newLine++,
        sign: '+',
        codeIndex,
        raw: line,
      })
      continue
    }

    if (inHunk && line.startsWith('-')) {
      const code = line.slice(1)
      const codeIndex = codeLines.length
      codeLines.push(code)
      intermediate.push({
        kind: 'del',
        oldLine: oldLine++,
        newLine: null,
        sign: '-',
        codeIndex,
        raw: line,
      })
      continue
    }

    if (inHunk && (line.startsWith(' ') || line === '')) {
      const code = line.startsWith(' ') ? line.slice(1) : ''
      const codeIndex = codeLines.length
      codeLines.push(code)
      intermediate.push({
        kind: 'context',
        oldLine: oldLine++,
        newLine: newLine++,
        sign: ' ',
        codeIndex,
        raw: line,
      })
      continue
    }

    // Fallback for unexpected header/meta lines inside diff output.
    intermediate.push({
      kind: 'meta',
      oldLine: null,
      newLine: null,
      sign: '',
      codeIndex: null,
      raw: line,
    })
  }

  const highlighted = codeLines.length > 0
    ? highlightCodeLines(codeLines.join('\n'), filePath)
    : []

  return intermediate.map(item => ({
    kind: item.kind,
    oldLine: item.oldLine,
    newLine: item.newLine,
    sign: item.sign,
    raw: item.raw,
    html: item.codeIndex !== null
      ? (highlighted[item.codeIndex] || '\u200b')
      : escapeHtml(item.raw),
  }))
}
