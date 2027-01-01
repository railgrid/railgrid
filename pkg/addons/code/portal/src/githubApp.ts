// Creating a GitHub App from the connection page, with GitHub's App manifest
// flow (the server's half is utils/githubapp).
//
// This page posts the manifest to GitHub in a popup. GitHub sends the popup
// back to the console once the App exists, and again once it is installed; each
// time the page reads the result out of the popup (oauthPopup.ts). The App
// belongs to the person or organization that confirms it, not to Railgrid.

import { readPopupResult } from './oauthPopup'

const GITHUB_URL = 'https://github.com'
const CREATED_PATH = '/addons/code/github-app-created'
const INSTALLED_PATH = '/addons/code/github-app-installed'
// RESULT_ID is the element of either page that holds the result, as JSON
// (githubapp.ResultElementID).
const RESULT_ID = 'railgrid-github-app'
const POPUP_NAME = 'railgrid-github-app'
const POPUP_FEATURES = 'width=1040,height=860'

// GitHub's own limits on an App's name and an organization's.
export const GITHUB_APP_NAME = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,33}$/
export const GITHUB_OWNER = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$/
const APP_SLUG = /^[A-Za-z0-9][A-Za-z0-9-]{0,99}$/
const GITHUB_ID = /^[1-9][0-9]{0,18}$/

// APP_PERMISSIONS is what the add-on's own calls need: code, pull requests and
// their comments, workflows and their logs, checks and packages.
export const APP_PERMISSIONS: Record<string, string> = {
  metadata: 'read',
  contents: 'write',
  pull_requests: 'write',
  issues: 'write',
  workflows: 'write',
  actions: 'write',
  checks: 'read',
  statuses: 'read',
  packages: 'read',
}

export interface AppRequest {
  name: string
  // The organization that will own the App; empty for the person's account.
  organization: string
  // Whether accounts other than the owner can install it.
  public: boolean
  // Whether it may create and delete repositories and manage their deploy keys
  // and collaborators.
  administration: boolean
}

// appManifest is the App GitHub is asked to create. It has no webhook: the
// add-on receives none.
export function appManifest(request: AppRequest, origin: string = window.location.origin): Record<string, unknown> {
  return {
    name: request.name,
    url: origin,
    description: 'Lets a Railgrid workspace work with repositories and pull requests.',
    redirect_url: origin + CREATED_PATH,
    setup_url: origin + INSTALLED_PATH,
    setup_on_update: false,
    public: request.public,
    request_oauth_on_install: false,
    default_permissions: request.administration ? { ...APP_PERMISSIONS, administration: 'write' } : { ...APP_PERMISSIONS },
    default_events: [],
  }
}

export function createAppURL(organization: string, state: string): string {
  const base = organization
    ? `${GITHUB_URL}/organizations/${encodeURIComponent(organization)}/settings/apps/new`
    : `${GITHUB_URL}/settings/apps/new`
  return `${base}?state=${encodeURIComponent(state)}`
}

export function installAppURL(slug: string, state: string): string {
  return `${GITHUB_URL}/apps/${encodeURIComponent(slug)}/installations/new?state=${encodeURIComponent(state)}`
}

// openCreateApp opens GitHub's "Create GitHub App" page in a popup, or returns
// null when the browser blocks it. GitHub takes the manifest only as a form
// POST, so a form of this page targets the popup.
export function openCreateApp(request: AppRequest, state: string): Window | null {
  const popup = window.open('about:blank', POPUP_NAME, POPUP_FEATURES)
  if (!popup) return null
  const form = document.createElement('form')
  form.method = 'post'
  form.action = createAppURL(request.organization, state)
  form.target = POPUP_NAME
  form.hidden = true
  const manifest = document.createElement('input')
  manifest.type = 'hidden'
  manifest.name = 'manifest'
  manifest.value = JSON.stringify(appManifest(request))
  form.append(manifest)
  document.body.append(form)
  form.submit()
  form.remove()
  return popup
}

// openInstallApp opens the App's install page, for a popup that was closed.
export function openInstallApp(slug: string, state: string): Window | null {
  return window.open(installAppURL(slug, state), POPUP_NAME, POPUP_FEATURES)
}

export interface CreatedApp {
  state: string
  error?: string
  appID: string
  slug: string
  name: string
  owner: string
  privateKey: string
}

// readCreatedApp is the App once the popup is back with it, or null before.
export function readCreatedApp(popup: Window, origin?: string): CreatedApp | null {
  const read = readPopupResult(popup, CREATED_PATH, RESULT_ID, origin)
  if (!read) return null
  const { text } = read
  const app: CreatedApp = {
    state: text('state') ?? '',
    error: read.error ?? text('error'),
    appID: text('appID') ?? '',
    slug: text('slug') ?? '',
    name: text('name') || text('slug') || '',
    owner: text('owner') ?? '',
    privateKey: text('privateKey') ?? '',
  }
  if (!app.error && (!GITHUB_ID.test(app.appID) || !APP_SLUG.test(app.slug) || !app.privateKey)) {
    app.error = 'GitHub returned an incomplete App'
  }
  return app
}

export interface InstalledApp {
  state: string
  error?: string
  installationID: string
  // An owner of the organization has to approve the installation first.
  requested: boolean
}

// readInstalledApp is the installation once the popup is back with it, or null
// before.
export function readInstalledApp(popup: Window, origin?: string): InstalledApp | null {
  const read = readPopupResult(popup, INSTALLED_PATH, RESULT_ID, origin)
  if (!read) return null
  const installed: InstalledApp = {
    state: read.text('state') ?? '',
    error: read.error ?? read.text('error'),
    installationID: read.text('installationID') ?? '',
    requested: read.data.requested === true,
  }
  if (!installed.error && !installed.requested && !GITHUB_ID.test(installed.installationID)) {
    installed.error = 'GitHub returned no installation'
  }
  return installed
}
