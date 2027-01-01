import type { ProjectFileEntry, ProjectFileOwnership } from '../../projectsApi'
import { fileIconDescriptor, type FileIconDescriptor } from '@portal/agentkit/fileLinks'

export { fileIconDescriptor, type FileIconDescriptor }

export interface CodeTreeNode {
  name: string
  path: string
  dir: boolean
  size?: number
  ownership?: ProjectFileOwnership
  ownerProject?: string
  children: CodeTreeNode[]
}

export interface CodeTreeRow {
  node: CodeTreeNode
  depth: number
  parentPath: string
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
            ...(file.ownership ? { ownership: file.ownership } : {}),
            ...(file.ownerProject ? { ownerProject: file.ownerProject } : {}),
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

function pickFromEntries(entries: ProjectFileEntry[]): string {
  const paths = entries
    .filter(f => !f.dir && typeof f.path === 'string' && f.path.trim().length > 0)
    .map(f => f.path.trim())

  if (paths.length === 0) return ''

  const lower = paths.map(p => ({ orig: p, low: p.toLowerCase() }))

  const patterns = [
    /(?:^|\/)src\/main\./,
    /(?:^|\/)src\/app\./,
    /(?:^|\/)src\/index\./,
    /(?:^|\/)index\.html$/,
    /(?:^|\/)package\.json$/,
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

export function pickDefaultCodeFile(files: ProjectFileEntry[], preferredPrefix = ''): string {
  const valid = files.filter(f => !f.dir && typeof f.path === 'string' && f.path.trim().length > 0)
  if (valid.length === 0) return ''

  const cleanPrefix = preferredPrefix.trim().replace(/^\/+|\/+$/g, '')
  if (cleanPrefix && cleanPrefix !== '.') {
    const scoped = valid.filter(f => f.path.trim().startsWith(`${cleanPrefix}/`))
    if (scoped.length > 0) return pickFromEntries(scoped)
  }

  const owned = valid.filter(f => f.ownership === 'owned')
  if (owned.length > 0) return pickFromEntries(owned)

  const nonShared = valid.filter(f => !f.ownership)
  if (nonShared.length > 0 && valid.some(f => f.ownership)) return pickFromEntries(nonShared)

  return pickFromEntries(valid)
}
