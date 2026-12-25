export type SkillIconPreset =
  | 'railgrid'
  | 'book'
  | 'code'
  | 'clock'
  | 'wrench'
  | 'shield'
  | 'rocket'
  | 'database'
  | 'globe'
  | 'layout'
  | 'file-text'

export interface SkillIconVisual {
  preset: SkillIconPreset
  colorful: boolean
  badge?: string
  sourceLabel: string
}

export interface SkillIconShape {
  tag: 'path' | 'circle' | 'rect' | 'polyline' | 'line' | 'ellipse'
  attrs: Record<string, string>
}

export interface SkillIconSpec {
  fill: string
  stroke: string
  strokeWidth?: string
  shapes: readonly SkillIconShape[]
}

export const RAILGRID_BUILTIN_SKILLS = new Set(['build-addon', 'build-app', 'build-skill', 'learn', 'railgrid-auth'])

const KNOWN_PRESETS = new Set<SkillIconPreset>([
  'railgrid',
  'book',
  'code',
  'clock',
  'wrench',
  'shield',
  'rocket',
  'database',
  'globe',
  'layout',
  'file-text',
])

export function normalizeSkillBareName(skillIDOrName: string): string {
  const trimmed = skillIDOrName.trim().toLowerCase()
  const colon = trimmed.indexOf(':')
  return colon >= 0 ? trimmed.slice(colon + 1) : trimmed
}

export function resolveSkillVisual(
  input: { id?: string; name?: string; scope?: string; icon?: string } | string,
): SkillIconVisual {
  const skill = typeof input === 'string' ? { id: input, name: input } : input
  const bare = normalizeSkillBareName(skill.name || skill.id || '')
  const explicitIcon = typeof skill.icon === 'string' ? (skill.icon.trim().toLowerCase() as SkillIconPreset) : undefined
  const scope = skill.scope === 'workspace' ? 'workspace' : skill.scope === 'system' ? 'system' : skill.scope === 'addon' ? 'addon' : undefined
  const isRailgridBuiltin = RAILGRID_BUILTIN_SKILLS.has(bare)

  if (explicitIcon && KNOWN_PRESETS.has(explicitIcon)) {
    return {
      preset: explicitIcon,
      colorful: explicitIcon === 'railgrid',
      badge: isRailgridBuiltin || explicitIcon === 'railgrid' ? 'Railgrid' : scope === 'workspace' ? 'Workspace' : scope === 'addon' ? 'Add-on' : scope === 'system' ? 'Built-in' : undefined,
      sourceLabel: isRailgridBuiltin || explicitIcon === 'railgrid'
        ? 'Railgrid · Built-in'
        : scope === 'workspace'
          ? 'Workspace skill'
          : scope === 'addon'
            ? 'Add-on skill'
            : scope === 'system'
              ? 'Built-in skill'
              : 'Skill',
    }
  }

  if (isRailgridBuiltin) {
    return {
      preset: 'railgrid',
      colorful: true,
      badge: 'Railgrid',
      sourceLabel: 'Railgrid · Built-in',
    }
  }

  let preset: SkillIconPreset = 'book'
  if (/(generative|ui|mock|prototype|design|visual|widget|diagram|layout)/.test(bare)) preset = 'layout'
  else if (/(summary|doc|guide|readme|note|write|plan|grill)/.test(bare)) preset = 'file-text'
  else if (/(schedule|cron|automat|timer|watch)/.test(bare)) preset = 'clock'
  else if (/(mcp|tool|debug|fix|lint|repair|build|test)/.test(bare)) preset = 'wrench'
  else if (/(code|api|sdk|migrat|script|workflow|dev)/.test(bare)) preset = 'code'
  else if (/(deploy|ship|release|publish|rollout)/.test(bare)) preset = 'rocket'
  else if (/(auth|sec|policy|perm|guard|access)/.test(bare)) preset = 'shield'
  else if (/(db|sql|data|postgres|store)/.test(bare)) preset = 'database'
  else if (/(web|browser|http|url|site|drive|search)/.test(bare)) preset = 'globe'

  return {
    preset,
    colorful: false,
    badge: scope === 'workspace' ? 'Workspace' : scope === 'addon' ? 'Add-on' : scope === 'system' ? 'Built-in' : undefined,
    sourceLabel: scope === 'workspace' ? 'Workspace skill' : scope === 'addon' ? 'Add-on skill' : scope === 'system' ? 'Built-in skill' : 'Skill',
  }
}

export const SKILL_ICON_SPECS: Record<SkillIconPreset, SkillIconSpec> = {
  railgrid: {
    fill: 'none',
    stroke: 'var(--color-accent, #8b6bff)',
    strokeWidth: '2.25',
    shapes: [
      { tag: 'path', attrs: { d: 'M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z' } },
    ],
  },
  book: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'path', attrs: { d: 'M12 7v14' } },
      { tag: 'path', attrs: { d: 'M3 18a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h5a4 4 0 0 1 4 4 4 4 0 0 1 4-4h5a1 1 0 0 1 1 1v13a1 1 0 0 1-1 1h-6a3 3 0 0 0-3 3 3 3 0 0 0-3-3z' } },
    ],
  },
  code: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'polyline', attrs: { points: '16 18 22 12 16 6' } },
      { tag: 'polyline', attrs: { points: '8 6 2 12 8 18' } },
    ],
  },
  clock: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'circle', attrs: { cx: '12', cy: '12', r: '9' } },
      { tag: 'polyline', attrs: { points: '12 7 12 12 15.5 14' } },
    ],
  },
  wrench: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'path', attrs: { d: 'M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z' } },
    ],
  },
  shield: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'path', attrs: { d: 'M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z' } },
    ],
  },
  rocket: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'path', attrs: { d: 'M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z' } },
      { tag: 'path', attrs: { d: 'm12 15-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2z' } },
      { tag: 'path', attrs: { d: 'M9 12H4s.55-3.03 2-4c1.62-1.08 5 0 5 0' } },
      { tag: 'path', attrs: { d: 'M12 15v5s3.03-.55 4-2c1.08-1.62 0-5 0-5' } },
    ],
  },
  database: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'ellipse', attrs: { cx: '12', cy: '5', rx: '9', ry: '3' } },
      { tag: 'path', attrs: { d: 'M3 5v14a9 3 0 0 0 18 0V5' } },
      { tag: 'path', attrs: { d: 'M3 12a9 3 0 0 0 18 0' } },
    ],
  },
  globe: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'circle', attrs: { cx: '12', cy: '12', r: '9' } },
      { tag: 'path', attrs: { d: 'M12 3a14 14 0 0 0 0 18' } },
      { tag: 'path', attrs: { d: 'M12 3a14 14 0 0 1 0 18' } },
      { tag: 'path', attrs: { d: 'M3.5 12h17' } },
    ],
  },
  layout: {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'rect', attrs: { width: '18', height: '18', x: '3', y: '3', rx: '2' } },
      { tag: 'path', attrs: { d: 'M3 9h18' } },
      { tag: 'path', attrs: { d: 'M9 21V9' } },
    ],
  },
  'file-text': {
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: '1.75',
    shapes: [
      { tag: 'path', attrs: { d: 'M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z' } },
      { tag: 'path', attrs: { d: 'M14 2v4a2 2 0 0 0 2 2h4' } },
      { tag: 'path', attrs: { d: 'M10 9H8' } },
      { tag: 'path', attrs: { d: 'M16 13H8' } },
      { tag: 'path', attrs: { d: 'M16 17H8' } },
    ],
  },
}

export function createSkillIconSVG(visual: SkillIconVisual, size = 14): SVGSVGElement {
  const svgNS = 'http://www.w3.org/2000/svg'
  const spec = SKILL_ICON_SPECS[visual.preset]
  const svg = document.createElementNS(svgNS, 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('width', String(size))
  svg.setAttribute('height', String(size))
  svg.setAttribute('fill', spec.fill)
  svg.setAttribute('stroke', spec.stroke)
  if (spec.strokeWidth) {
    svg.setAttribute('stroke-width', spec.strokeWidth)
    svg.setAttribute('stroke-linecap', 'round')
    svg.setAttribute('stroke-linejoin', 'round')
  }
  svg.setAttribute('aria-hidden', 'true')
  svg.setAttribute('class', visual.colorful ? 'k-ai-skill-icon k-ai-skill-icon--colorful' : 'k-ai-skill-icon')
  for (const shape of spec.shapes) {
    const el = document.createElementNS(svgNS, shape.tag)
    for (const [key, val] of Object.entries(shape.attrs)) el.setAttribute(key, val)
    svg.append(el)
  }
  return svg
}
