import { afterEach, describe, expect, it, vi } from 'vitest'
import { APP_PERMISSIONS, GITHUB_APP_NAME, appManifest, createAppURL, installAppURL, openCreateApp, readCreatedApp, readInstalledApp } from './githubApp'

const ORIGIN = 'https://console.example'
const STATE = '0123456789abcdef'
const request = { name: 'railgrid-acme', organization: '', public: false, administration: false }

function popup(pathname: string, result: Record<string, unknown> | null, origin = ORIGIN): Window {
  return {
    location: { origin, pathname },
    document: {
      readyState: 'complete',
      getElementById: (id: string) => (id === 'railgrid-github-app' && result ? { textContent: JSON.stringify({ type: 'railgrid-github-app', ...result }) } : null),
    },
  } as unknown as Window
}
const created = (result: Record<string, unknown>) => readCreatedApp(popup('/addons/code/github-app-created', result), ORIGIN)
const installed = (result: Record<string, unknown>) => readInstalledApp(popup('/addons/code/github-app-installed', result), ORIGIN)

afterEach(() => vi.unstubAllGlobals())

describe('the App manifest', () => {
  it('sends GitHub back to the add-on on the console and asks for no webhook', () => {
    const manifest = appManifest(request, ORIGIN)
    expect(manifest).toMatchObject({
      name: 'railgrid-acme',
      redirect_url: 'https://console.example/addons/code/github-app-created',
      setup_url: 'https://console.example/addons/code/github-app-installed',
      public: false,
      default_permissions: APP_PERMISSIONS,
    })
    expect(manifest).not.toHaveProperty('hook_attributes')
  })

  it('asks for repository administration only when it was chosen', () => {
    expect(appManifest(request, ORIGIN).default_permissions).not.toHaveProperty('administration')
    expect(appManifest({ ...request, administration: true }, ORIGIN).default_permissions).toMatchObject({ administration: 'write' })
  })

  it('is created under the person or the organization', () => {
    expect(createAppURL('', STATE)).toBe(`https://github.com/settings/apps/new?state=${STATE}`)
    expect(createAppURL('acme', STATE)).toBe(`https://github.com/organizations/acme/settings/apps/new?state=${STATE}`)
    expect(installAppURL('railgrid-acme', STATE)).toBe(`https://github.com/apps/railgrid-acme/installations/new?state=${STATE}`)
    expect(GITHUB_APP_NAME.test('a'.repeat(34))).toBe(true)
    expect(GITHUB_APP_NAME.test('a'.repeat(35))).toBe(false)
  })
})

describe('openCreateApp', () => {
  function stubPage(opened: Window | null) {
    const elements: Record<string, unknown>[] = []
    const submit = vi.fn()
    vi.stubGlobal('window', { open: vi.fn(() => opened), location: { origin: ORIGIN } })
    vi.stubGlobal('document', {
      body: { append: vi.fn() },
      createElement: () => {
        const element = { append: vi.fn(), remove: vi.fn(), submit } as Record<string, unknown>
        elements.push(element)
        return element
      },
    })
    return { elements, submit }
  }

  it('posts the manifest into the popup', () => {
    const opened = {} as Window
    const { elements, submit } = stubPage(opened)
    expect(openCreateApp(request, STATE)).toBe(opened)
    const [form, input] = elements
    expect(form).toMatchObject({ method: 'post', action: createAppURL('', STATE), target: 'railgrid-github-app' })
    expect(input.name).toBe('manifest')
    expect(JSON.parse(input.value as string)).toEqual(appManifest(request, ORIGIN))
    expect(submit).toHaveBeenCalledOnce()
  })

  it('posts nothing when the popup is blocked', () => {
    const { submit } = stubPage(null)
    expect(openCreateApp(request, STATE)).toBeNull()
    expect(submit).not.toHaveBeenCalled()
  })
})

describe('reading the popup', () => {
  const app = { state: STATE, appID: '4242', slug: 'railgrid-acme', name: 'Railgrid Acme', owner: 'acme', privateKey: 'PEM' }

  it('reads the App, then the installation', () => {
    expect(created(app)).toEqual({ ...app, error: undefined })
    expect(installed({ state: STATE, installationID: '987' })).toEqual({ state: STATE, error: undefined, installationID: '987', requested: false })
    expect(installed({ state: STATE, requested: true })).toMatchObject({ requested: true, error: undefined, installationID: '' })
  })

  it('waits while the popup is elsewhere, the other step’s page included', () => {
    expect(readCreatedApp(popup('/settings/apps/new', null, 'https://github.com'), ORIGIN)).toBeNull()
    expect(readInstalledApp(popup('/addons/code/github-app-created', app), ORIGIN)).toBeNull()
  })

  it('reports what is unusable', () => {
    expect(created({ state: STATE, error: 'refused' })?.error).toBe('refused')
    expect(created({ ...app, privateKey: undefined })?.error).toMatch(/incomplete/)
    expect(created({ ...app, slug: '../x' })?.error).toMatch(/incomplete/)
    expect(installed({ state: STATE, installationID: 'x' })?.error).toMatch(/no installation/)
    expect(readCreatedApp(popup('/addons/code/github-app-created', null), ORIGIN)?.error).toMatch(/no result/)
  })
})
