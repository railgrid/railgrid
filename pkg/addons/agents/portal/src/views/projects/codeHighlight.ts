export type CodeLanguage =
  | 'yaml'
  | 'js'
  | 'json'
  | 'html'
  | 'css'
  | 'go'
  | 'md'
  | 'shell'
  | 'python'
  | 'plain'

export type CodeTokenKind =
  | 'comment'
  | 'key'
  | 'string'
  | 'keyword'
  | 'number'
  | 'tag'
  | 'attr'
  | 'func'
  | 'punct'

export function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

function tok(kind: CodeTokenKind, raw: string): string {
  return `<span class="agents-code-tok agents-code-tok--${kind}">${escapeHtml(raw)}</span>`
}

export function detectCodeLanguage(path: string): CodeLanguage {
  const base = path.split('/').pop()?.toLowerCase() ?? ''
  if (base.endsWith('.yml') || base.endsWith('.yaml')) return 'yaml'
  if (base.endsWith('.json') || base.endsWith('.jsonc')) return 'json'
  if (
    base.endsWith('.js')
    || base.endsWith('.mjs')
    || base.endsWith('.cjs')
    || base.endsWith('.jsx')
    || base.endsWith('.ts')
    || base.endsWith('.tsx')
    || base.endsWith('.mts')
  ) {
    return 'js'
  }
  if (base.endsWith('.html') || base.endsWith('.htm') || base.endsWith('.vue') || base.endsWith('.svg') || base.endsWith('.xml')) {
    return 'html'
  }
  if (base.endsWith('.css') || base.endsWith('.scss') || base.endsWith('.less')) return 'css'
  if (base.endsWith('.go') || base === 'go.mod') return 'go'
  if (base.endsWith('.md') || base.endsWith('.mdx')) return 'md'
  if (base.endsWith('.sh') || base.endsWith('.bash') || base.endsWith('.zsh') || base === 'dockerfile' || base.startsWith('dockerfile.')) {
    return 'shell'
  }
  if (base.endsWith('.py')) return 'python'
  return 'plain'
}

const JS_KEYWORDS = new Set([
  'as', 'async', 'await', 'break', 'case', 'catch', 'class', 'const', 'continue',
  'debugger', 'default', 'delete', 'do', 'else', 'enum', 'export', 'extends',
  'false', 'finally', 'for', 'from', 'function', 'if', 'implements', 'import',
  'in', 'instanceof', 'interface', 'let', 'new', 'null', 'of', 'package',
  'private', 'protected', 'public', 'return', 'static', 'super', 'switch',
  'this', 'throw', 'true', 'try', 'type', 'typeof', 'undefined', 'var', 'void',
  'while', 'with', 'yield',
])

const GO_KEYWORDS = new Set([
  'break', 'case', 'chan', 'const', 'continue', 'default', 'defer', 'else',
  'fallthrough', 'false', 'for', 'func', 'go', 'goto', 'if', 'import',
  'interface', 'iota', 'map', 'nil', 'package', 'range', 'return', 'select',
  'struct', 'switch', 'true', 'type', 'var', 'string', 'int', 'int64', 'bool',
  'byte', 'error', 'any',
])

const PY_KEYWORDS = new Set([
  'False', 'None', 'True', 'and', 'as', 'assert', 'async', 'await', 'break',
  'class', 'continue', 'def', 'del', 'elif', 'else', 'except', 'finally', 'for',
  'from', 'global', 'if', 'import', 'in', 'is', 'lambda', 'nonlocal', 'not',
  'or', 'pass', 'raise', 'return', 'try', 'while', 'with', 'yield', 'self',
])

const SHELL_KEYWORDS = new Set([
  'case', 'do', 'done', 'elif', 'else', 'esac', 'export', 'fi', 'for', 'function',
  'if', 'in', 'local', 'readonly', 'return', 'then', 'until', 'while',
  'FROM', 'RUN', 'CMD', 'LABEL', 'EXPOSE', 'ENV', 'ADD', 'COPY', 'ENTRYPOINT',
  'VOLUME', 'USER', 'WORKDIR', 'ARG',
])

function readQuoted(line: string, start: number, quote: string): number {
  let i = start + 1
  while (i < line.length) {
    if (line[i] === '\\') {
      i += 2
      continue
    }
    if (line[i] === quote) return i + 1
    i++
  }
  return line.length
}

function highlightYamlLine(line: string): string {
  const trimmed = line.trimStart()
  if (trimmed.startsWith('#')) {
    const indent = line.slice(0, line.length - trimmed.length)
    return `${escapeHtml(indent)}${tok('comment', trimmed)}`
  }

  let out = ''
  let i = 0

  // Leading whitespace + optional list dash (`- `)
  const leadDash = /^(\s*)(-\s+)/.exec(line)
  if (leadDash) {
    out += escapeHtml(leadDash[1]) + tok('punct', leadDash[2])
    i = leadDash[0].length
  } else {
    const leadWs = /^(\s*)/.exec(line)?.[1] ?? ''
    out += escapeHtml(leadWs)
    i = leadWs.length
  }

  // Inline key match (`key:` or `"key":`) before value
  const rest = line.slice(i)
  const keyMatch = /^((?:["'][^"']+["']|[A-Za-z0-9_.\-/]+))(\s*:)(?=\s|$)/.exec(rest)
  if (keyMatch) {
    out += tok('key', keyMatch[1]) + tok('punct', keyMatch[2])
    i += keyMatch[0].length
  }

  while (i < line.length) {
    const ch = line[i]
    if (ch === '#' && (i === 0 || /\s/.test(line[i - 1]))) {
      out += tok('comment', line.slice(i))
      break
    }
    if (ch === '"' || ch === "'") {
      const end = readQuoted(line, i, ch)
      out += tok('string', line.slice(i, end))
      i = end
      continue
    }
    if (/[\[\]{},]/.test(ch)) {
      out += tok('punct', ch)
      i++
      continue
    }
    if (/\s/.test(ch)) {
      out += ch
      i++
      continue
    }
    // Check standalone literal / number token
    const lit = /^(?:true|false|null|~|-?\d+(?:\.\d+)?[a-zA-Z]*)\b/.exec(line.slice(i))
    if (lit && (i === 0 || /[\s\[,:]/.test(line[i - 1]))) {
      out += tok('number', lit[0])
      i += lit[0].length
      continue
    }
    // Read plain scalar chunk up to quote, punct, or comment
    let j = i
    while (j < line.length && line[j] !== '"' && line[j] !== "'" && !/[\[\]{},]/.test(line[j]) && !(line[j] === '#' && /\s/.test(line[j - 1]))) {
      j++
    }
    out += escapeHtml(line.slice(i, j))
    i = j
  }

  return out
}

function highlightJsonLine(line: string): string {
  let out = ''
  let i = 0
  while (i < line.length) {
    const ch = line[i]
    if (ch === '"') {
      const end = readQuoted(line, i, '"')
      const literal = line.slice(i, end)
      const after = line.slice(end).trimStart()
      out += after.startsWith(':') ? tok('key', literal) : tok('string', literal)
      i = end
      continue
    }
    if (/[{}[\]:,]/.test(ch)) {
      out += tok('punct', ch)
      i++
      continue
    }
    const numOrBool = /^(?:true|false|null|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/.exec(line.slice(i))
    if (numOrBool && (i === 0 || /[\s:\[,{]/.test(line[i - 1]))) {
      out += tok('number', numOrBool[0])
      i += numOrBool[0].length
      continue
    }
    out += escapeHtml(ch)
    i++
  }
  return out
}

function highlightCodeLikeLine(
  line: string,
  keywords: Set<string>,
  opts: { hashComments?: boolean; slashComments?: boolean; state: { inBlockComment: boolean } },
): string {
  let out = ''
  let i = 0

  while (i < line.length) {
    if (opts.state.inBlockComment) {
      const end = line.indexOf('*/', i)
      if (end === -1) {
        out += tok('comment', line.slice(i))
        return out
      }
      out += tok('comment', line.slice(i, end + 2))
      i = end + 2
      opts.state.inBlockComment = false
      continue
    }

    const ch = line[i]
    if (opts.slashComments && ch === '/' && line[i + 1] === '/') {
      out += tok('comment', line.slice(i))
      break
    }
    if (opts.slashComments && ch === '/' && line[i + 1] === '*') {
      const end = line.indexOf('*/', i + 2)
      if (end === -1) {
        out += tok('comment', line.slice(i))
        opts.state.inBlockComment = true
        break
      }
      out += tok('comment', line.slice(i, end + 2))
      i = end + 2
      continue
    }
    if (opts.hashComments && ch === '#') {
      out += tok('comment', line.slice(i))
      break
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      const end = readQuoted(line, i, ch)
      out += tok('string', line.slice(i, end))
      i = end
      continue
    }
    if (/\d/.test(ch) && (i === 0 || !/[A-Za-z0-9_$]/.test(line[i - 1]))) {
      const num = /^(?:0x[0-9a-fA-F]+|\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/.exec(line.slice(i))
      if (num) {
        out += tok('number', num[0])
        i += num[0].length
        continue
      }
    }
    if (/[A-Za-z_$]/.test(ch)) {
      const ident = /^[A-Za-z0-9_$]+/.exec(line.slice(i))![0]
      if (keywords.has(ident)) {
        out += tok('keyword', ident)
      } else if (line[i + ident.length] === '(') {
        out += tok('func', ident)
      } else {
        out += escapeHtml(ident)
      }
      i += ident.length
      continue
    }
    if (/[{}()[\].,:;?+/*=<>!&|-]/.test(ch)) {
      out += tok('punct', ch)
      i++
      continue
    }
    out += escapeHtml(ch)
    i++
  }

  return out
}

function highlightHtmlLine(line: string, state: { inHtmlComment: boolean }): string {
  let out = ''
  let i = 0
  while (i < line.length) {
    if (state.inHtmlComment) {
      const end = line.indexOf('-->', i)
      if (end === -1) {
        out += tok('comment', line.slice(i))
        return out
      }
      out += tok('comment', line.slice(i, end + 3))
      i = end + 3
      state.inHtmlComment = false
      continue
    }
    if (line.startsWith('<!--', i)) {
      const end = line.indexOf('-->', i + 4)
      if (end === -1) {
        out += tok('comment', line.slice(i))
        state.inHtmlComment = true
        break
      }
      out += tok('comment', line.slice(i, end + 3))
      i = end + 3
      continue
    }
    if (line[i] === '<') {
      const tagOpen = /^<\/?[A-Za-z0-9_:-]+/.exec(line.slice(i))
      if (tagOpen) {
        out += tok('tag', tagOpen[0])
        i += tagOpen[0].length
        while (i < line.length && line[i] !== '>') {
          const ch = line[i]
          if (ch === '"' || ch === "'") {
            const end = readQuoted(line, i, ch)
            out += tok('string', line.slice(i, end))
            i = end
            continue
          }
          const attr = /^[@:v-]?[A-Za-z0-9_.:-]+(?=\s*=|\s|>|\/)/.exec(line.slice(i))
          if (attr && (i === 0 || /\s/.test(line[i - 1]))) {
            out += tok('attr', attr[0])
            i += attr[0].length
            continue
          }
          if (ch === '/' || ch === '=') {
            out += tok('punct', ch)
            i++
            continue
          }
          out += escapeHtml(ch)
          i++
        }
        if (line[i] === '>') {
          out += tok('tag', '>')
          i++
        }
        continue
      }
    }
    out += escapeHtml(line[i])
    i++
  }
  return out
}

function highlightCssLine(line: string, state: { inBlockComment: boolean }): string {
  let out = ''
  let i = 0
  while (i < line.length) {
    if (state.inBlockComment) {
      const end = line.indexOf('*/', i)
      if (end === -1) {
        out += tok('comment', line.slice(i))
        return out
      }
      out += tok('comment', line.slice(i, end + 2))
      i = end + 2
      state.inBlockComment = false
      continue
    }
    if (line.startsWith('/*', i)) {
      const end = line.indexOf('*/', i + 2)
      if (end === -1) {
        out += tok('comment', line.slice(i))
        state.inBlockComment = true
        break
      }
      out += tok('comment', line.slice(i, end + 2))
      i = end + 2
      continue
    }
    if (line[i] === '"' || line[i] === "'") {
      const end = readQuoted(line, i, line[i])
      out += tok('string', line.slice(i, end))
      i = end
      continue
    }
    const atRule = /^@[A-Za-z-]+/.exec(line.slice(i))
    if (atRule && (i === 0 || /\s/.test(line[i - 1]))) {
      out += tok('keyword', atRule[0])
      i += atRule[0].length
      continue
    }
    const prop = /^((?:--)?[A-Za-z][A-Za-z0-9-]*|-[A-Za-z0-9-]+)(\s*:)/.exec(line.slice(i))
    if (prop && (i === 0 || /[\s{;]/.test(line[i - 1]))) {
      out += tok('key', prop[1]) + tok('punct', prop[2])
      i += prop[0].length
      continue
    }
    const num = /^-?\d+(?:\.\d+)?(?:px|rem|em|%|vh|vw|ms|s|deg)?/.exec(line.slice(i))
    if (num && (i === 0 || /[\s:(,]/.test(line[i - 1]))) {
      out += tok('number', num[0])
      i += num[0].length
      continue
    }
    if (/[{}();:,]/.test(line[i])) {
      out += tok('punct', line[i])
      i++
      continue
    }
    out += escapeHtml(line[i])
    i++
  }
  return out
}

function highlightMarkdownLine(line: string): string {
  const heading = /^(#{1,6}\s+)(.*)$/.exec(line)
  if (heading) {
    return `${tok('keyword', heading[1])}${tok('key', heading[2])}`
  }
  let out = ''
  let i = 0
  while (i < line.length) {
    if (line[i] === '`') {
      const end = line.indexOf('`', i + 1)
      if (end !== -1) {
        out += tok('string', line.slice(i, end + 1))
        i = end + 1
        continue
      }
    }
    out += escapeHtml(line[i])
    i++
  }
  return out
}

export function highlightCodeLines(content: string, path: string): string[] {
  const lang = detectCodeLanguage(path)
  const lines = content.replace(/\r\n/g, '\n').split('\n')
  const state = { inBlockComment: false, inHtmlComment: false }

  return lines.map((line) => {
    if (!line) return ''
    switch (lang) {
      case 'yaml':
        return highlightYamlLine(line)
      case 'json':
        return highlightJsonLine(line)
      case 'js':
        return highlightCodeLikeLine(line, JS_KEYWORDS, { slashComments: true, state })
      case 'go':
        return highlightCodeLikeLine(line, GO_KEYWORDS, { slashComments: true, state })
      case 'python':
        return highlightCodeLikeLine(line, PY_KEYWORDS, { hashComments: true, state })
      case 'shell':
        return highlightCodeLikeLine(line, SHELL_KEYWORDS, { hashComments: true, state })
      case 'html':
        return highlightHtmlLine(line, state)
      case 'css':
        return highlightCssLine(line, state)
      case 'md':
        return highlightMarkdownLine(line)
      default:
        return escapeHtml(line)
    }
  })
}
