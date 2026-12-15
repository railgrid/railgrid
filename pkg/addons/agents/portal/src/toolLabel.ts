// formatToolLabel is a tool call's name as a step label: separators become
// spaces and the first letter is capitalised ("load_skill" -> "Load skill").
//
// An MCP tool is named "<server>__<tool>". When the tool's own name already
// begins with the server's ("worksuite__worksuite_comment"), the server
// prefix is dropped so the label does not say the add-on twice
// ("Worksuite comment", not "Worksuite worksuite comment").
export function formatToolLabel(name: string): string {
  const raw = name.trim()
  const sep = raw.indexOf('__')
  const server = sep > 0 ? raw.slice(0, sep) : ''
  const tool = sep > 0 ? raw.slice(sep + 2) : ''
  const source = server && tool && startsWithWords(tool, server) ? tool : raw
  const label = source.replace(/[_:./-]+/g, ' ').replace(/\s+/g, ' ').trim()
  if (!label) return 'Tool'
  return `${label.charAt(0).toUpperCase()}${label.slice(1)}`
}

function words(value: string): string[] {
  return value.toLowerCase().split(/[_:./\s-]+/).filter(Boolean)
}

function startsWithWords(value: string, prefix: string): boolean {
  const head = words(prefix)
  const all = words(value)
  return head.length > 0 && all.length > head.length && head.every((word, i) => all[i] === word)
}
