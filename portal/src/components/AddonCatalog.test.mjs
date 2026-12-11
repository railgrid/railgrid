// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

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

test('AddonLogo renders safe base64 SVGs via currentColor mask across expanded sizes, frameless, and tints', () => {
  assert.match(logoSFC.script, /xs:\s*\{\s*frame:\s*'h-4 w-4'/)
  assert.match(logoSFC.script, /sm:\s*\{\s*frame:\s*'h-8 w-8'/)
  assert.match(logoSFC.script, /md:\s*\{\s*frame:\s*'h-10 w-10'/)
  assert.match(logoSFC.script, /row:\s*\{\s*frame:\s*'h-11 w-11'/)
  assert.match(logoSFC.script, /lg:\s*\{\s*frame:\s*'h-14 w-14'/)
  assert.match(logoSFC.script, /hero:\s*\{\s*frame:\s*'h-7 w-7 sm:h-8 sm:w-8'/)
  assert.match(logoSFC.script, /frameless:\s*false/)
  assert.match(logoSFC.script, /TINT_VARS:\s*Record<AddonTint/)
  assert.match(logoSFC.source, /\.addon-logo__mask[\s\S]*background-color:\s*currentColor/)

  const mountMask = (logo, overrides = {}) => {
    const props = reactive({ logo, size: 'sm', active: true, frameless: false, tint: undefined, ...overrides })
    const res = new Function(
      'computed', 'Blocks', 'withDefaults', 'defineProps',
      `${logoSFC.compiled}
      return { mask, sizeClasses, tintVars }`,
    )(computed, {}, v => v, () => props)
    return {
      mask: res.mask.value,
      sizeClasses: res.sizeClasses.value,
      tintVars: res.tintVars.value,
    }
  }

  assert.equal(mountMask('data:image/svg+xml;base64,PHN2Zy8+').mask, 'url("data:image/svg+xml;base64,PHN2Zy8+")')
  assert.equal(mountMask('data:image/png;base64,iVBORw0=').mask, '')
  assert.equal(mountMask('data:image/svg+xml;utf8,<svg></svg>').mask, '')
  assert.equal(mountMask('').mask, '')

  assert.equal(mountMask('', { size: 'hero', frameless: true, tint: 'violet' }).sizeClasses.frame, 'h-7 w-7 sm:h-8 sm:w-8')
  assert.equal(mountMask('', { size: 'row', tint: 'emerald' }).sizeClasses.frame, 'h-11 w-11')
  assert.deepEqual(mountMask('', { tint: 'sky' }).tintVars, {
    fg: 'var(--addon-tint-sky)',
    bg: 'var(--addon-tint-sky-bg)',
  })
})

test('AddonCatalog uses ResourcePage, segmented switcher, Featured hero, 2-col shelves, Detail & Enabled views, and dependency guards', () => {
  assert.match(catalogSFC.template, /<ResourcePage[\s\S]*:loaded="loaded"[\s\S]*:loading="loading"[\s\S]*:error="error \|\| null"[\s\S]*:stale="loaded && !!error"[\s\S]*retryable/)
  assert.match(catalogSFC.template, /role="tablist"[\s\S]*aria-label="Add-on views"[\s\S]*role="tab"/)
  assert.match(catalogSFC.template, /<AddonsFeaturedHero\b/)
  assert.match(catalogSFC.template, /<AddonDetailView\b/)
  assert.match(catalogSFC.template, /<AddonsEnabledView\b/)
  assert.match(catalogSFC.template, /<AddonLogo :logo="addon\.logo" size="row" :tint="addonTint\(addon\)" :active="addon\.bound" \/>/)
  assert.match(catalogSFC.template, /<StatusBadge v-if="addon\.bound" status="Enabled" tone="success" \/>/)
  assert.match(catalogSFC.template, /<ul class="grid grid-cols-1 gap-x-8 gap-y-1 md:grid-cols-2">/)
  assert.match(catalogSFC.template, /<ActionMenu[\s\S]*v-if="addon\.bound"[\s\S]*orientation="vertical"[\s\S]*quiet/)
  assert.doesNotMatch(catalogSFC.template, /addon-card-link/)
  assert.match(catalogSFC.template, /<ListFilter\b/)
  assert.match(catalogSFC.template, /:aria-controls="filtersOpen \? 'addon-catalog-filter-menu' : undefined"/)
  assert.match(catalogSFC.template, /id="addon-catalog-filter-menu"[\s\S]*role="menu"[\s\S]*aria-label="Filter add-ons"[\s\S]*role="menuitemcheckbox"/)
  assert.match(catalogSFC.template, /@keydown="onFilterTriggerKeydown"/)
  assert.match(catalogSFC.template, /@keydown="onFilterMenuKeydown"/)
  assert.match(catalogSFC.source, /\.addon-catalog-search::-webkit-search-cancel-button[\s\S]*appearance:\s*none/)
  assert.match(catalogSFC.script, /if \(!clusterName\.value \|\| boundAddons\.value\.length === 0\) \{\s*toolsRequestID \+= 1/)
  assert.match(catalogSFC.script, /if \(!confirmed \|\| busy\.value \|\| props\.orgUUID !== orgUUID \|\| props\.workspaceUUID !== workspaceUUID\) return/)
  assert.match(catalogSFC.script, /Could not bind \$\{addon\.displayName\}\./)
  assert.match(catalogSFC.script, /Could not disable \$\{addon\.displayName\}\./)
  assert.match(catalogSFC.template, /<Lock class="h-4 w-4"/)
  assert.doesNotMatch(catalogSFC.template, /Create add-on/)
  assert.doesNotMatch(catalogSFC.template, /:aria-label="`Disable \$\{addon\.displayName\}`"/)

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
  const route = reactive({ query: {} })
  const res = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch', 'storeToRefs',
    'useRoute', 'useRouter',
    'Blocks', 'Check', 'ListFilter', 'Loader2', 'Lock', 'Plus', 'Search', 'X',
    'authFetch', 'AddonLogo', 'AddonDetailView', 'AddonsEnabledView', 'AddonsFeaturedHero', 'CreateAddonDialog',
    'useScopedNavigation', 'ADDON_CATEGORIES', 'addonTint', 'buildAddonMenuItems', 'categoryForAddon', 'groupAddonsByCategory',
    'addonBindingsURL', 'bindAddonRequest', 'groupTools', 'jsonRPC', 'mcpEndpointPath', 'parseJSONRPC',
    'statusMessage', 'confirmDialog', 'ActionMenu', 'ResourcePage', 'StatusBadge', 'toast',
    'useAddonsStore', 'useTenantStore', 'defineProps',
    `${catalogSFC.compiled}
    return { missingRequiresByName, boundDependentsByName, bindBlockedReason, unbindBlockedReason }`,
  )(
    computed, async () => {}, () => {}, () => {}, ref, watch, () => storeRefs,
    () => route, () => ({ push: async () => {} }),
    {}, {}, {}, {}, {}, {}, {}, {},
    async () => new Response(), {}, {}, {}, {}, {},
    () => ({ scopePath: p => p }), [], () => 'violet', () => [], () => ({ id: 'other' }), () => [],
    () => '', () => ({}), () => [], () => ({}), () => '', () => ({}),
    async () => '', async () => true, {}, {}, {}, () => {},
    () => ({ load: async () => {} }),
    () => ({ activeWorkspace: { role: 'admin', clusterName: '' }, activeOrg: { role: 'admin' } }),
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
