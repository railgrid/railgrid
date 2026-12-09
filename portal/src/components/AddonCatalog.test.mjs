import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const templateStart = source.indexOf('<template>')
  const templateEnd = source.lastIndexOf('</template>')
  const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''
  const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
  return { source, script, template, compiled }
}

const logoSFC = splitSFC('./AddonLogo.vue')
const catalogSFC = splitSFC('./AddonCatalog.vue')
const contractSFC = splitSFC('./AddonContract.vue')
const dialogSFC = splitSFC('./CreateAddonDialog.vue')

test('AddonLogo renders safe base64 SVGs via currentColor mask with proper optical inset sizing', () => {
  assert.match(logoSFC.template, /:class="size === 'lg' \? 'h-14 w-14' : 'h-8 w-8'"/)
  assert.match(logoSFC.template, /:class="\[size === 'lg' \? 'h-6 w-6' : 'h-4 w-4', active \? 'text-accent' : 'text-text-secondary'\]"/)
  assert.match(logoSFC.template, /:class="size === 'lg' \? 'p-2' : 'p-1\.5'"/)
  assert.match(logoSFC.source, /\.addon-logo__mask[\s\S]*background-color:\s*currentColor/)

  const mountMask = logo => {
    const props = reactive({ logo, size: 'sm', active: true })
    const res = new Function(
      'computed', 'Blocks', 'withDefaults', 'defineProps',
      `${logoSFC.compiled}
      return { mask }`,
    )(computed, {}, v => v, () => props)
    return res.mask.value
  }

  assert.equal(mountMask('data:image/svg+xml;base64,PHN2Zy8+'), 'url("data:image/svg+xml;base64,PHN2Zy8+")')
  assert.equal(mountMask('data:image/png;base64,iVBORw0='), '')
  assert.equal(mountMask('data:image/svg+xml;utf8,<svg></svg>'), '')
  assert.equal(mountMask(''), '')
})

test('AddonCatalog uses ResourcePage, StatusBadge, h2 card headings, Open links, touch targets, and dependency guards', () => {
  assert.match(catalogSFC.template, /<ResourcePage[\s\S]*:loaded="loaded"[\s\S]*:loading="loading"[\s\S]*:error="error \|\| null"[\s\S]*:stale="loaded && !!error"[\s\S]*retryable/)
  assert.match(catalogSFC.template, /<template v-if="canCreate" #actions>/)
  assert.match(catalogSFC.template, /<AddonLogo :logo="addon\.logo" :active="addon\.bound" \/>/)
  assert.match(catalogSFC.template, /<p v-if="addon\.exportName"/)
  assert.match(catalogSFC.template, /<StatusBadge v-if="addon\.bound" status="Bound" tone="success"/)
  assert.doesNotMatch(catalogSFC.template, /<h3\b/)
  assert.match(catalogSFC.template, /v-if="\(addon\.bound && addon\.hasUI\) \|\| addon\.docsURL \|\| canBind"/)
  assert.match(catalogSFC.template, /<router-link[\s\S]*v-if="addon\.bound && addon\.hasUI"[\s\S]*class="addon-card-link[\s\S]*Open/)
  assert.match(catalogSFC.template, /busy === addon\.name \? 'Unbinding…' : 'Unbind'/)
  assert.match(catalogSFC.template, /busy === addon\.name \? 'Binding…' : 'Bind'/)
  assert.match(catalogSFC.template, /class="k-btn k-btn--primary text-\[12px\]" @click="creating = true"/)
  assert.match(catalogSFC.source, /@media \(pointer: coarse\), \(any-pointer: coarse\) \{[\s\S]*\.addon-card-link \{[\s\S]*min-height: 44px;/)

  const storeRefs = {
    addons: ref([
      { name: 'ai', displayName: 'AI', bound: true, hasUI: true, requires: [], description: '', logo: '', docsURL: '', exportName: 'ai.providers.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
      { name: 'edges', displayName: 'Edges', bound: false, hasUI: true, requires: [], description: '', logo: '', docsURL: '', exportName: 'edges.providers.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
      { name: 'agents', displayName: 'Agents', bound: false, hasUI: true, requires: ['ai', 'edges'], description: '', logo: '', docsURL: '', exportName: 'agents.providers.railgrid.ai', api: { group: '', version: '' }, resourceRoutes: [], pages: [] },
    ]),
    loading: ref(false),
    loaded: ref(true),
    error: ref(''),
  }
  const res = new Function(
    'computed', 'ref', 'watch', 'storeToRefs',
    'ArrowUpRight', 'Blocks', 'ExternalLink', 'Loader2', 'Plus',
    'authFetch', 'AddonLogo', 'CreateAddonDialog', 'useScopedNavigation',
    'addonBindingsURL', 'bindAddonRequest', 'statusMessage', 'confirmDialog',
    'ResourcePage', 'StatusBadge', 'toast', 'useAddonsStore', 'useTenantStore', 'defineProps',
    `${catalogSFC.compiled}
    return { missingRequiresByName, boundDependentsByName, bindBlockedReason, unbindBlockedReason }`,
  )(
    computed, ref, watch, () => storeRefs,
    {}, {}, {}, {}, {},
    async () => new Response(), {}, {}, () => ({ scopePath: p => p }),
    () => '', () => ({}), async () => '', async () => true,
    {}, {}, () => {}, () => ({ load: async () => {} }),
    () => ({ activeWorkspace: { role: 'admin' }, activeOrg: { role: 'admin' } }),
    () => ({ orgUUID: 'org-1', workspaceUUID: 'ws-1' }),
  )

  const ai = storeRefs.addons.value[0]
  const agents = storeRefs.addons.value[2]
  assert.deepEqual(res.missingRequiresByName.value.agents, ['Edges'])
  assert.equal(res.bindBlockedReason(agents), 'Bind Edges first')
  assert.equal(res.unbindBlockedReason(ai), undefined)

  // Binding Edges unblocks Agents; binding Agents blocks unbinding AI.
  storeRefs.addons.value[1].bound = true
  assert.deepEqual(res.missingRequiresByName.value.agents, [])
  assert.equal(res.bindBlockedReason(agents), undefined)

  storeRefs.addons.value[2].bound = true
  assert.deepEqual(res.boundDependentsByName.value.ai, ['Agents'])
  assert.equal(res.unbindBlockedReason(ai), 'Unbind Agents first')

  // Unbinding Agents unblocks AI.
  storeRefs.addons.value[2].bound = false
  assert.equal(res.unbindBlockedReason(ai), undefined)
})

test('AddonContract reuses AddonLogo and CreateAddonDialog uses valid k-btn--ghost recipe', () => {
  assert.match(contractSFC.template, /<AddonLogo :logo="form\.logo" size="lg" active \/>/)
  assert.match(dialogSFC.template, /class="k-btn k-btn--ghost" :disabled="busy"/)
  assert.doesNotMatch(dialogSFC.template, /k-btn--secondary/)
  assert.match(dialogSFC.template, /@cancel\.prevent="!busy && close\(\)"/)
})
