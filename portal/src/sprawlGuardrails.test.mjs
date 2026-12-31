import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'

const here = path.dirname(new URL(import.meta.url).pathname)
const repoRoot = path.resolve(here, '../..')
const portalSrc = path.join(repoRoot, 'portal/src')
const addonsRoot = path.join(repoRoot, 'pkg/addons')

const CORE_ADDONS = [
  'agents',
  'ai',
  'code',
  'edges',
  'infrastructure',
  'quickstart',
  'quickstart-backend',
  'quickstart-database',
]

function walkFiles(dir) {
  if (!fs.existsSync(dir)) return []
  const out = []
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === 'node_modules' || entry.name === 'dist') continue
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) out.push(...walkFiles(full))
    else out.push(full)
  }
  return out
}

function isTestFile(filePath) {
  return /\.(?:test|spec)\.[^.]+$/.test(filePath)
}

function rel(filePath) {
  return path.relative(repoRoot, filePath)
}

function allFrontendRoots() {
  const dirs = [portalSrc]
  if (fs.existsSync(addonsRoot)) {
    for (const entry of fs.readdirSync(addonsRoot, { withFileTypes: true })) {
      if (!entry.isDirectory()) continue
      const addonSrc = path.join(addonsRoot, entry.name, 'portal/src')
      if (fs.existsSync(addonSrc)) dirs.push(addonSrc)
    }
  }
  return dirs
}

const TAILWIND_TOKEN = /^(?:(?:hover|focus|focus-visible|active|disabled|dark|sm|md|lg|xl):)*(?:flex|inline-flex|grid|inline-grid|block|inline-block|hidden|relative|absolute|fixed|sticky|flex-row|flex-col|flex-wrap|flex-1|shrink-0|grow|items-(?:start|end|center|stretch|baseline)|justify-(?:start|end|center|between|around|evenly)|gap-\S+|space-[xy]-\S+|p[trblxy]?-(?:\d+\S*|px)|m[trblxy]?-(?:\d+\S*|px|auto)|-m[trblxy]?-\S+|text-(?:left|center|right|xs|sm|base|lg|xl|2xl|\[[^\]]+\]|text-\S+|surface\S*|accent\S*|white|black)|font-(?:normal|medium|semibold|bold)|leading-\S+|tracking-\S+|rounded(?:-\S+)?|bg-(?:surface\S*|accent\S*|white|black|transparent|\S+\/\d+)|border(?:-(?:0|2|4|t|r|b|l|subtle|default|strong|accent\S*|surface\S*))?|w-(?:\d+\S*|full|auto|px|screen|\S+\/\S+)|h-(?:\d+\S*|full|auto|px|screen|\S+\/\S+)|min-w-\S+|max-w-\S+|min-h-\S+|max-h-\S+|overflow-\S+|truncate|whitespace-\S+|opacity-\d+|cursor-\S+|select-none|transition(?:-\S+)?|underline|no-underline|shadow(?:-\S+)?)$/

test('portalkit and agentkit contain zero Tailwind utility classes and zero <style> blocks', () => {
  const kitDirs = [
    path.join(portalSrc, 'portalkit'),
    path.join(portalSrc, 'agentkit'),
  ]
  const violations = []
  for (const dir of kitDirs) {
    for (const file of walkFiles(dir)) {
      if (isTestFile(file) || file.endsWith('.css')) continue
      if (path.basename(file) === 'generativeUIHost.ts') continue
      if (!/\.(?:vue|ts|js|mjs)$/.test(file)) continue
      const content = fs.readFileSync(file, 'utf8')
      if (/<style\b/i.test(content)) {
        violations.push(`${rel(file)}: contains <style> block`)
      }
      if (file.endsWith('.vue')) {
        const template = content.match(/<template(?:\s[^>]*)?>([\s\S]*)<\/template>/)?.[1] ?? ''
        for (const match of template.matchAll(/(?:^|[\s<]):?class=(?:"([^"]+)"|'([^']+)')/g)) {
          const raw = match[1] ?? match[2] ?? ''
          for (const segment of raw.matchAll(/'([^']+)'|"([^"]+)"/g)) {
            const inner = segment[1] ?? segment[2] ?? ''
            for (const token of inner.trim().split(/\s+/)) {
              if (TAILWIND_TOKEN.test(token)) violations.push(`${rel(file)}: Tailwind class "${token}"`)
            }
          }
          if (!match[0].trimStart().startsWith(':')) {
            for (const token of raw.trim().split(/\s+/)) {
              if (TAILWIND_TOKEN.test(token)) violations.push(`${rel(file)}: Tailwind class "${token}"`)
            }
          }
        }
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('portalkit contains zero @/ alias imports', () => {
  const violations = []
  for (const file of walkFiles(path.join(portalSrc, 'portalkit'))) {
    if (isTestFile(file) || !/\.(?:vue|ts|js|mjs)$/.test(file)) continue
    const content = fs.readFileSync(file, 'utf8')
    if (/(?:from\s+|import\s*\(\s*)['"]@\//.test(content)) {
      violations.push(rel(file))
    }
  }
  assert.deepEqual(violations, [])
})

const START_TAG_RE = /<[a-zA-Z][\w-]*(?:\s+[^\s=/>]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>`]+))?)*\s*\/?>/g

test('frontend sources contain zero .k-btn--secondary or bare k-btn classes', () => {
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !/\.(?:vue|ts|js|mjs|css)$/.test(file)) continue
      const content = fs.readFileSync(file, 'utf8')
      if (/\bk-btn--secondary\b/.test(content)) {
        violations.push(`${rel(file)}: references k-btn--secondary`)
      }
      if (!file.endsWith('.vue')) continue
      const template = content.match(/<template(?:\s[^>]*)?>([\s\S]*)<\/template>/)?.[1] ?? ''
      const aiScoped = file.includes(`${path.sep}pkg${path.sep}addons${path.sep}ai${path.sep}`)
      for (const tag of template.matchAll(START_TAG_RE)) {
        const classMatch = tag[0].match(/(?:^|\s)class=(?:"([^"]*)"|'([^']*)')/)
        if (!classMatch) continue
        const classValue = classMatch[1] ?? classMatch[2] ?? ''
        const tokens = classValue.trim().split(/\s+/)
        if (!tokens.includes('k-btn')) continue
        const hasStaticVariant = tokens.some(t =>
          /^k-btn--(?:primary|ghost|warning|danger|danger-solid|text)$/.test(t) || (aiScoped && t === 'k-btn--quiet'),
        )
        const hasDynamicClass = /\s:class=/.test(tag[0])
        if (!hasStaticVariant && !hasDynamicClass) {
          violations.push(`${rel(file)}: bare k-btn without variant (${classValue})`)
        }
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend sources contain zero native <select> elements', () => {
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !/\.(?:vue|ts|js|mjs)$/.test(file)) continue
      const raw = fs.readFileSync(file, 'utf8')
      const stripped = raw.replace(/<!--[\s\S]*?-->/g, '')
      if (/<select\b/i.test(stripped)) {
        violations.push(rel(file))
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend sources do not reference undefined design tokens', () => {
  const forbiddenTokens = [
    '--color-accent-text',
    '--color-border-strong',
    '--color-surface-subtle',
    '--k-text-muted',
    '--k-danger',
  ]
  const pattern = new RegExp(`(?:${forbiddenTokens.join('|')})\\b`)
  const borderPattern = /var\(--color-border[),]/
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !/\.(?:vue|ts|js|mjs|css)$/.test(file)) continue
      const content = fs.readFileSync(file, 'utf8')
      const match = content.match(pattern)
      if (match) {
        violations.push(`${rel(file)}: uses ${match[0]}`)
      }
      if (borderPattern.test(content)) {
        violations.push(`${rel(file)}: uses undefined --color-border`)
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend sources do not use backdrop-blur or backdrop-filter', () => {
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !/\.(?:vue|ts|js|mjs|css)$/.test(file)) continue
      const raw = fs.readFileSync(file, 'utf8')
      const stripped = raw
        .replace(/\/\*[\s\S]*?\*\//g, '')
        .replace(/<!--[\s\S]*?-->/g, '')
      if (/backdrop-blur\b|(?:-webkit-)?backdrop-filter\s*:/i.test(stripped)) {
        violations.push(rel(file))
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend Vue components do not use unscoped <style> blocks', () => {
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !file.endsWith('.vue')) continue
      const raw = fs.readFileSync(file, 'utf8').replace(/<!--[\s\S]*?-->/g, '')
      for (const match of raw.matchAll(/<style\b([^>]*)>/gi)) {
        if (!/\bscoped\b/i.test(match[1] ?? '')) {
          violations.push(rel(file))
        }
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend stylesheets do not use micro font sizes below 10px', () => {
  const violations = []
  const fontSizeRe = /font-size\s*:\s*([0-9]+(?:\.[0-9]+)?)px\b/gi
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !/\.(?:css|vue)$/.test(file)) continue
      const raw = fs.readFileSync(file, 'utf8')
      const blocks = file.endsWith('.css')
        ? [raw]
        : [...raw.matchAll(/<style\b[^>]*>([\s\S]*?)<\/style>/gi)].map(m => m[1] ?? '')
      for (const block of blocks) {
        const stripped = block.replace(/\/\*[\s\S]*?\*\//g, '')
        for (const match of stripped.matchAll(fontSizeRe)) {
          const size = Number(match[1])
          if (size > 0 && size < 10) {
            violations.push(`${rel(file)}: font-size: ${match[1]}px`)
          }
        }
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('every core add-on App.vue mounts ToastHost fallback and wires provideAgentThreadReturn', () => {
  for (const addon of CORE_ADDONS) {
    const appPath = path.join(addonsRoot, addon, 'portal/src/App.vue')
    const content = fs.readFileSync(appPath, 'utf8')
    assert.match(content, /<ToastHost\b[^>]*\bowner="fallback"/, `${rel(appPath)} missing <ToastHost owner="fallback" />`)
    assert.match(content, /\bprovideAgentThreadReturn\(/, `${rel(appPath)} missing provideAgentThreadReturn(...)`)
  }
})

test('frontend sources do not use Tailwind arbitrary micro-fonts below 10px', () => {
  const microRe = /\btext-\[(?:[0-9](?:\.[0-9]+)?px|0?\.(?:[0-5]\d*|6(?:0\d*|1\d*|2[0-4]\d*))rem)\]/g
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !file.endsWith('.vue')) continue
      const template = fs.readFileSync(file, 'utf8').match(/<template(?:\s[^>]*)?>([\s\S]*)<\/template>/)?.[1] ?? ''
      for (const match of template.matchAll(microRe)) {
        violations.push(`${rel(file)}: ${match[0]}`)
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend sources do not use Tailwind dark: variants', () => {
  const darkVariantRe = /(?:^|[\s"'`])dark:[a-zA-Z0-9_[\]-]+/g
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !file.endsWith('.vue')) continue
      const template = fs.readFileSync(file, 'utf8').match(/<template(?:\s[^>]*)?>([\s\S]*)<\/template>/)?.[1] ?? ''
      for (const tag of template.matchAll(START_TAG_RE)) {
        for (const attr of tag[0].matchAll(/(?:^|\s):?class=(?:"([^"]*)"|'([^']*)')/g)) {
          const value = attr[1] ?? attr[2] ?? ''
          for (const match of value.matchAll(darkVariantRe)) {
            violations.push(`${rel(file)}: ${match[0].trim()}`)
          }
        }
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('frontend sources do not use removed .contour-grid classes', () => {
  const violations = []
  for (const root of allFrontendRoots()) {
    for (const file of walkFiles(root)) {
      if (isTestFile(file) || !/\.(?:vue|css|ts|js|mjs)$/.test(file)) continue
      const content = fs.readFileSync(file, 'utf8')
      if (/\bcontour-grid(?:-fade)?\b|__contour\b/.test(content)) {
        violations.push(rel(file))
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('generativeUIHost.ts and ui-guide.md stay free of stale secondary text hexes', () => {
  const files = [
    path.join(portalSrc, 'agentkit/generativeUIHost.ts'),
    path.join(addonsRoot, 'ai/builtinskills/build-addon/ui-guide.md'),
  ]
  const violations = []
  for (const file of files) {
    const content = fs.readFileSync(file, 'utf8')
    if (/#565975\b|#8a8ca6\b/i.test(content)) {
      violations.push(rel(file))
    }
  }
  assert.deepEqual(violations, [])
})

test('quickstart scaffolds avoid generic Ask the assistant header buttons and swallowed @back events', () => {
  const quickstarts = ['quickstart', 'quickstart-database', 'quickstart-backend']
  const violations = []
  for (const addon of quickstarts) {
    const viewsRoot = path.join(addonsRoot, addon, 'portal/src')
    for (const file of walkFiles(viewsRoot)) {
      if (isTestFile(file) || !file.endsWith('.vue')) continue
      const template = fs.readFileSync(file, 'utf8').match(/<template(?:\s[^>]*)?>([\s\S]*)<\/template>/)?.[1] ?? ''
      if (/Ask the assistant/i.test(template)) {
        violations.push(`${rel(file)}: contains generic "Ask the assistant" button`)
      }
      if (/@back="go\([^")]*,\s*\$event\b/.test(template)) {
        violations.push(`${rel(file)}: forwards @back $event into isPlainClick()-guarded go()`)
      }
    }
  }
  assert.deepEqual(violations, [])
})

test('build-addon ui-guide.md documents WorkbenchHeader and all three add-on UI archetypes', () => {
  const uiGuide = fs.readFileSync(path.join(addonsRoot, 'ai/builtinskills/build-addon/ui-guide.md'), 'utf8')
  assert.match(uiGuide, /WorkbenchHeader/)
  assert.match(uiGuide, /Standard CRUD \/ Resource/)
  assert.match(uiGuide, /Chat-Native Full-Bleed/)
  assert.match(uiGuide, /Non-Chat Full-Bleed Workbench/)
})
