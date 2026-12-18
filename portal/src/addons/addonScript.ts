// Loading an add-on's micro-frontend: one classic script, main.js, that
// defines one custom element, which the console then creates and attaches.
//
// THE ELEMENT'S NAME. The console decides it and tells the script before it
// runs: the <script> element carries it in its data-railgrid-element
// attribute, and the script reads it from document.currentScript while it
// runs (a classic script's top level; not after an await, not in a module):
//
//   const tag = document.currentScript?.getAttribute('data-railgrid-element')
//   if (tag && !customElements.get(tag)) customElements.define(tag, AddonElement)
//
//   - a core add-on's is railgrid-addon-<name>, as it always was (its
//     bundle may still name it itself);
//   - an organization's own add-on's is railgrid-addon-<name>-<build>, where
//     <name> is its Addon's name as the workspace bound it (addon-<uuid>,
//     which the bundle cannot know when it is built) and <build> the first
//     12 hex digits of the SHA-384 of the exact main.js loaded. Two add-ons
//     built from one scaffold never collide in one document, and a new
//     build of the same add-on is a new element: a custom element cannot be
//     redefined, so the console loads the new build beside the old one and
//     swaps the page over to it without reloading the document.
//     When the host force-reloads an unchanged digest (reloadAddon, e.g. after
//     a grant expires), the element tag stays the same because custom elements
//     cannot be redefined. Bundles MUST guard `if (!customElements.get(tag))`
//     before calling `customElements.define(tag, ...)` and, if they load
//     sibling ES chunks, rotate their bootstrap slot to `document.currentScript.src`
//     on re-execution so the remounted element boots a unified module graph
//     under the new grant base.
//
// The script is served from the console's own origin, at the root of the
// hub's host (the hub reads it from the add-on), so the page's
// Content-Security-Policy needs no other source.
// A core add-on's script keeps its name from one release to the next, and
// the hub answers it with no-cache; a proxy in front of the hub may still
// tell the browser to keep it (Cloudflare's Browser Cache TTL does, for
// hours), and the browser then runs the previous release's pages. So the
// address carries the hub's release (?v=<release>, from /config.json): a new
// release is an address the browser has never kept. Nothing reads the query.
// An organization's add-on's script is loaded from the address its
// AddonBinding's status.ui.script names, with Subresource Integrity pinning
// the digest the hub reported: the browser runs those bytes or nothing.

const LOAD_TIMEOUT_MS = 15_000
const loads = new Map<string, Promise<void>>()
let release = ''

// CORE_ADDONS_UI is where a core add-on's files are, on the console's origin
// (pkg/virtual-workspaces/portal/addons.go).
export const CORE_ADDONS_UI = '/addons'
// ORGANIZATION_ADDONS_UI is where an organization's add-on's main.js is
// served, to a grant (pkg/virtual-workspaces/portal/orgaddons.go).
export const ORGANIZATION_ADDONS_UI = '/organization-addons'
// ELEMENT_ATTRIBUTE carries the element's name to the script.
export const ELEMENT_ATTRIBUTE = 'data-railgrid-element'

// ORGANIZATION_ADDON is the name of an organization's own add-on: its
// workspace's, which the hub picks. Every other add-on is a core one.
const ORGANIZATION_ADDON = /^addon-[a-z0-9](?:[a-z0-9-]{0,55}[a-z0-9])?$/

export function isOrganizationAddon(name: string): boolean {
  return ORGANIZATION_ADDON.test(name)
}

// AddonScript is one script to load: where it is, which element it
// defines, and, for an organization's add-on, the bytes it must be.
export interface AddonScript {
  addon: string
  src: string
  tag: string
  integrity?: string
}

export function addonTag(name: string): string {
  return `railgrid-addon-${name}`
}

// setAddonsRelease records the hub's release, as /config.json names it;
// an empty value (a build that is no release) forgets it.
export function setAddonsRelease(value: string | undefined | null): void {
  release = (value ?? '').trim()
}

export function addonScriptURL(name: string): string {
  const url = `${CORE_ADDONS_UI}/${encodeURIComponent(name)}/main.js`
  return release ? `${url}?v=${encodeURIComponent(release)}` : url
}

export function coreAddonScript(name: string): AddonScript {
  return { addon: name, src: addonScriptURL(name), tag: addonTag(name) }
}

// buildID is the first 12 hex digits of the hash a "sha384-<base64>"
// digest names, or null for anything else.
export function buildID(digest: string): string | null {
  const match = /^sha384-([A-Za-z0-9+/]{64})$/.exec(digest)
  if (!match) return null
  let bytes: string
  try {
    bytes = atob(match[1])
  } catch {
    return null
  }
  if (bytes.length !== 48) return null
  let hex = ''
  for (let i = 0; i < 6; i++) hex += bytes.charCodeAt(i).toString(16).padStart(2, '0')
  return hex
}

// organizationAddonScript is the script of an organization's add-on the hub
// granted (status.ui of its AddonBinding, read for this organization), or
// null when the answer is not one the console loads: a script anywhere but
// below that add-on's own address, or a digest that is not sha384.
export function organizationAddonScript(org: string, name: string, ui: { script?: string; digest?: string }): AddonScript | null {
  const build = buildID(ui.digest ?? '')
  const src = ui.script ?? ''
  const prefix = `${ORGANIZATION_ADDONS_UI}/${org}/${name}/`
  if (!build || !org || !isOrganizationAddon(name) || !src.startsWith(prefix) || !/^[A-Za-z0-9_-]+\/main\.js$/.test(src.slice(prefix.length))) {
    return null
  }
  return { addon: name, src, tag: `${addonTag(name)}-${build}`, integrity: ui.digest }
}

// loadAddonScript resolves once the script's element is defined. A failed
// load is forgotten, so asking again tries again. With force=true, any prior
// <script data-railgrid-element="..."> tag is removed and the script is
// re-executed from spec.src even if its custom element tag is already defined;
// the bundle is expected to guard customElements.define and rotate any
// grant-scoped bootstrap slot from document.currentScript.src.
export function loadAddonScript(spec: AddonScript, doc: Document = document, force = false): Promise<void> {
  const { addon, tag } = spec
  if (!force && customElements.get(tag)) return Promise.resolve()
  if (force) {
    loads.delete(tag)
    doc.head?.querySelectorAll?.(`script[data-railgrid-element="${tag}"]`)?.forEach(el => el.remove())
  }
  const pending = loads.get(tag)
  if (pending) return pending

  const load = new Promise<void>((resolve, reject) => {
    const script = doc.createElement('script')
    const timer = setTimeout(() => fail(new Error(`The ${addon} add-on's interface did not load in time.`)), LOAD_TIMEOUT_MS)
    function fail(error: Error) {
      clearTimeout(timer)
      script.remove()
      loads.delete(tag)
      reject(error)
    }
    script.src = spec.src
    script.async = true
    script.dataset.railgridAddon = addon
    script.setAttribute(ELEMENT_ATTRIBUTE, tag)
    if (spec.integrity) script.integrity = spec.integrity
    script.onerror = () => fail(new Error(`The ${addon} add-on's interface could not be loaded.`))
    script.onload = () => {
      if (!customElements.get(tag)) {
        fail(new Error(`The ${addon} add-on's interface loaded without defining <${tag}>.`))
        return
      }
      clearTimeout(timer)
      resolve()
    }
    doc.head.appendChild(script)
  })
  loads.set(tag, load)
  return load
}
