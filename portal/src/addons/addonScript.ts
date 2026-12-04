// Loading an add-on's micro-frontend: one classic script, main.js, that
// defines the custom element <railgrid-addon-{name}>.
//
// The script is served from the portal's own path (the hub fetches it from the
// add-on), so the page's Content-Security-Policy needs no other source. A
// custom element cannot be redefined, so a document loads each add-on's script
// once; a newer build is picked up by reloading the page.

import { ADDONS_UI } from '../lib/constants'

const LOAD_TIMEOUT_MS = 15_000
const loads = new Map<string, Promise<void>>()

export function addonTag(name: string): string {
  return `railgrid-addon-${name}`
}

export function addonScriptURL(name: string): string {
  return `${ADDONS_UI}/${encodeURIComponent(name)}/main.js`
}

// loadAddonScript resolves once the add-on's element is defined. A failed
// load is forgotten, so asking again tries again.
export function loadAddonScript(name: string, doc: Document = document): Promise<void> {
  const tag = addonTag(name)
  if (customElements.get(tag)) return Promise.resolve()
  const pending = loads.get(name)
  if (pending) return pending

  const load = new Promise<void>((resolve, reject) => {
    const script = doc.createElement('script')
    const timer = setTimeout(() => fail(new Error(`The ${name} add-on's interface did not load in time.`)), LOAD_TIMEOUT_MS)
    function fail(error: Error) {
      clearTimeout(timer)
      script.remove()
      loads.delete(name)
      reject(error)
    }
    script.src = addonScriptURL(name)
    script.async = true
    script.dataset.railgridAddon = name
    script.onerror = () => fail(new Error(`The ${name} add-on's interface could not be loaded.`))
    script.onload = () => {
      if (!customElements.get(tag)) {
        fail(new Error(`The ${name} add-on's interface loaded without defining <${tag}>.`))
        return
      }
      clearTimeout(timer)
      resolve()
    }
    doc.head.appendChild(script)
  })
  loads.set(name, load)
  return load
}
