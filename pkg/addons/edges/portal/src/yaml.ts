// A read-only rendering of an object as YAML, for showing it. Not a
// serializer: strings are quoted the JSON way, which YAML reads.

function scalar(value: unknown): string {
  if (value === null) return 'null'
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  return JSON.stringify(value)
}

export function toYaml(value: unknown, indent = 0): string {
  const padding = ' '.repeat(indent)
  if (Array.isArray(value)) {
    return value.map(item => (item && typeof item === 'object' ? `${padding}-\n${toYaml(item, indent + 2)}` : `${padding}- ${scalar(item)}`)).join('\n')
  }
  if (value && typeof value === 'object') {
    return Object.entries(value as Record<string, unknown>)
      .filter(([, child]) => child !== undefined)
      .map(([key, child]) => (child && typeof child === 'object' && Object.keys(child as object).length > 0
        ? `${padding}${key}:\n${toYaml(child, indent + 2)}`
        : `${padding}${key}: ${scalar(child)}`))
      .join('\n')
  }
  return `${padding}${scalar(value)}`
}
