import type { ProjectFileEntry } from '../../projectsApi'

export interface CodeTreeNode {
  name: string
  path: string
  dir: boolean
  size?: number
  children: CodeTreeNode[]
}

export interface CodeTreeRow {
  node: CodeTreeNode
  depth: number
  parentPath: string
}

export interface FileIconDescriptor {
  kind: 'folder' | 'badge' | 'icon'
  glyph?: string
  tone:
    | 'yaml'
    | 'git'
    | 'go'
    | 'js'
    | 'ts'
    | 'vue'
    | 'json'
    | 'html'
    | 'css'
    | 'md'
    | 'docker'
    | 'shell'
    | 'py'
    | 'folder-github'
    | 'folder-src'
    | 'folder-config'
    | 'folder-docs'
    | 'folder-test'
    | 'folder-default'
    | 'default'
}

export function buildCodeTree(files: ProjectFileEntry[]): CodeTreeNode[] {
  const root: CodeTreeNode = { name: '', path: '', dir: true, children: [] }
  const dirIndex = new Map<string, CodeTreeNode>([['', root]])

  const leaves = files
    .filter(f => !f.dir && typeof f.path === 'string' && f.path.trim().length > 0)
    .map(f => ({ ...f, path: f.path.replace(/^\/+/, '').replace(/\/+$/, '') }))
    .filter(f => f.path.length > 0)

  for (const file of leaves) {
    const parts = file.path.split('/').filter(Boolean)
    let parentPath = ''
    for (let i = 0; i < parts.length; i++) {
      const part = parts[i]
      const segPath = parentPath ? `${parentPath}/${part}` : part
      const isLeaf = i === parts.length - 1
      if (isLeaf) {
        const parent = dirIndex.get(parentPath)
        if (parent && !parent.children.some(child => !child.dir && child.path === segPath)) {
          parent.children.push({
            name: part,
            path: segPath,
            dir: false,
            size: file.size,
            children: [],
          })
        }
      } else if (!dirIndex.has(segPath)) {
        const node: CodeTreeNode = {
          name: part,
          path: segPath,
          dir: true,
          children: [],
        }
        dirIndex.get(parentPath)?.children.push(node)
        dirIndex.set(segPath, node)
      }
      parentPath = segPath
    }
  }

  const sortNodes = (nodes: CodeTreeNode[]): CodeTreeNode[] => {
    nodes.sort((a, b) => {
      if (a.dir !== b.dir) return a.dir ? -1 : 1
      return a.name.localeCompare(b.name, undefined, { sensitivity: 'base' })
    })
    for (const node of nodes) {
      if (node.dir) sortNodes(node.children)
    }
    return nodes
  }

  return sortNodes(root.children)
}

export function flattenCodeTree(nodes: CodeTreeNode[], expandedDirs: ReadonlySet<string>): CodeTreeRow[] {
  const out: CodeTreeRow[] = []
  const walk = (items: CodeTreeNode[], depth: number, parentPath: string) => {
    for (const node of items) {
      out.push({ node, depth, parentPath })
      if (node.dir && expandedDirs.has(node.path)) {
        walk(node.children, depth + 1, node.path)
      }
    }
  }
  walk(nodes, 0, '')
  return out
}

export function ancestorDirs(filePath: string): string[] {
  const cleaned = filePath.replace(/^\/+/, '').replace(/\/+$/, '')
  const parts = cleaned.split('/').filter(Boolean)
  if (parts.length <= 1) return []
  const out: string[] = []
  let current = ''
  for (let i = 0; i < parts.length - 1; i++) {
    current = current ? `${current}/${parts[i]}` : parts[i]
    out.push(current)
  }
  return out
}

export function pickDefaultCodeFile(files: ProjectFileEntry[]): string {
  const paths = files
    .filter(f => !f.dir && typeof f.path === 'string' && f.path.trim().length > 0)
    .map(f => f.path.trim())

  if (paths.length === 0) return ''

  const lower = paths.map(p => ({ orig: p, low: p.toLowerCase() }))

  const patterns = [
    /^src\/main\./,
    /^src\/app\./,
    /^src\/index\./,
    /^index\.html$/,
    /^package\.json$/,
  ]
  for (const re of patterns) {
    const match = lower.find(item => re.test(item.low))
    if (match) return match.orig
  }

  const nonDot = [...paths]
    .filter(p => !p.startsWith('.'))
    .sort((a, b) => a.localeCompare(b, undefined, { sensitivity: 'base' }))
  if (nonDot.length > 0) return nonDot[0]

  return [...paths].sort((a, b) => a.localeCompare(b, undefined, { sensitivity: 'base' }))[0]
}

export function fileIconDescriptor(name: string, dir: boolean): FileIconDescriptor {
  const low = name.toLowerCase()
  if (dir) {
    if (low === '.github' || low === 'workflows') return { kind: 'folder', tone: 'folder-github' }
    if (low === 'src' || low === 'portal' || low === 'pkg') return { kind: 'folder', tone: 'folder-src' }
    if (low === 'config' || low === '.vite' || low === 'deploy') return { kind: 'folder', tone: 'folder-config' }
    if (low === 'docs') return { kind: 'folder', tone: 'folder-docs' }
    if (low === 'test' || low === 'tests' || low === '__tests__') return { kind: 'folder', tone: 'folder-test' }
    return { kind: 'folder', tone: 'folder-default' }
  }

  if (low === 'go.mod' || low === 'go.sum' || low.endsWith('.go')) {
    return { kind: 'badge', glyph: 'GO', tone: 'go' }
  }
  if (low.endsWith('.yml') || low.endsWith('.yaml')) {
    return { kind: 'badge', glyph: 'Y', tone: 'yaml' }
  }
  if (low.startsWith('.git')) {
    return { kind: 'icon', tone: 'git' }
  }
  if (low === 'dockerfile' || low.startsWith('dockerfile.') || low === '.dockerignore') {
    return { kind: 'icon', tone: 'docker' }
  }
  if (low.endsWith('.ts') || low.endsWith('.tsx') || low.endsWith('.mts')) {
    return { kind: 'badge', glyph: 'TS', tone: 'ts' }
  }
  if (low.endsWith('.js') || low.endsWith('.mjs') || low.endsWith('.cjs') || low.endsWith('.jsx')) {
    return { kind: 'badge', glyph: 'JS', tone: 'js' }
  }
  if (low.endsWith('.vue')) {
    return { kind: 'badge', glyph: 'V', tone: 'vue' }
  }
  if (low.endsWith('.json') || low.endsWith('.jsonc')) {
    return { kind: 'badge', glyph: '{}', tone: 'json' }
  }
  if (low.endsWith('.html') || low.endsWith('.htm')) {
    return { kind: 'badge', glyph: '<>', tone: 'html' }
  }
  if (low.endsWith('.css') || low.endsWith('.scss') || low.endsWith('.less')) {
    return { kind: 'badge', glyph: '#', tone: 'css' }
  }
  if (low.endsWith('.md') || low.endsWith('.mdx')) {
    return { kind: 'badge', glyph: 'M', tone: 'md' }
  }
  if (low.endsWith('.sh') || low.endsWith('.bash') || low.endsWith('.zsh')) {
    return { kind: 'badge', glyph: '$_', tone: 'shell' }
  }
  if (low.endsWith('.py')) {
    return { kind: 'badge', glyph: 'PY', tone: 'py' }
  }
  return { kind: 'icon', tone: 'default' }
}
