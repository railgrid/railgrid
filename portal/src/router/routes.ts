import { ORGANIZATION_ROUTE, WORKSPACE_ROUTE } from '@/portalkit/navigation'
import type { RouteLocationGeneric } from 'vue-router'
import { managementSections } from '@/pages/management/managementSections'

// The management sections that have a page; the rest show the placeholder.
const managementPages: Record<string, () => Promise<unknown>> = {
  addons: () => import('@/pages/management/ManagementAddonsPage.vue'),
  services: () => import('@/pages/management/ManagementServicesPage.vue'),
  seeds: () => import('@/pages/management/ManagementSeedsPage.vue'),
  organizations: () => import('@/pages/management/ManagementOrganizationsPage.vue'),
  users: () => import('@/pages/management/ManagementUsersPage.vue'),
  metering: () => import('@/pages/management/ManagementMeteringPage.vue'),
}

export const routes = [
  {
    path: ORGANIZATION_ROUTE + '/workspaces', name: 'workspace-chooser',
    component: () => import('@/pages/WorkspaceChooserPage.vue'),
  },
  { path: '/onboarding', name: 'onboarding', component: () => import('@/pages/OnboardingPage.vue') },
  { path: '/', name: 'landing', component: () => import('@/pages/NotFoundPage.vue') },
  {
    path: '/login',
    name: 'login',
    component: () => import('@/pages/LoginPage.vue'),
    meta: { public: true },
  },
  {
    path: '/auth/callback',
    name: 'auth-callback',
    component: () => import('@/pages/AuthCallback.vue'),
    meta: { public: true },
  },
  {
    // A private app's sign-in: the hub sends the browser here, where the
    // person's session is (the guard signs them in first).
    path: '/app-access',
    name: 'app-access',
    component: () => import('@/pages/AppAccessPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE,
    name: 'dashboard',
    component: () => import('@/pages/WorkspaceOverviewPage.vue'),
  },
  {
    // The workspace's MCP endpoint: how to connect, its tokens, its tools.
    path: WORKSPACE_ROUTE + '/mcp',
    name: 'mcp',
    component: () => import('@/pages/MCPAccessPage.vue'),
  },
  {
    // The add-ons the workspace can bind.
    path: WORKSPACE_ROUTE + '/addons',
    name: 'addons',
    component: () => import('@/pages/AddonCatalogPage.vue'),
  },
  {
    // Legacy Studio route: redirect cleanly to the unified /addons/agents routes.
    path: WORKSPACE_ROUTE + '/studio/:section(.*)*',
    name: 'studio',
    redirect: (to: RouteLocationGeneric) => {
      const raw = to.params.section
      const parts = Array.isArray(raw) ? raw : raw ? [raw] : []
      const suffix = parts.filter(Boolean).map(encodeURIComponent).join('/')
      return {
        path: `/${encodeURIComponent(String(to.params.orgID))}/${encodeURIComponent(String(to.params.workspaceID))}/addons/agents${suffix ? `/${suffix}` : ''}`,
        query: to.query,
        hash: to.hash,
      }
    },
  },
  {
    // An add-on's pages. Everything after the add-on's name is its own.
    path: WORKSPACE_ROUTE + '/addons/:addon([a-z0-9-]+)/:subPath(.*)*',
    name: 'addon',
    component: () => import('@/pages/AddonPage.vue'),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings',
    name: 'settings',
    redirect: (to: { params: Record<string, unknown> }) => `/${to.params.orgID}/settings/workspaces`,
  },
  {
    path: WORKSPACE_ROUTE + '/settings',
    redirect: (to: { params: Record<string, unknown> }) => `/${to.params.orgID}/${to.params.workspaceID}/settings/workspaces`,
  },
  {
    path: WORKSPACE_ROUTE + '/settings/workspaces',
    name: 'settings-workspaces',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE + '/settings/organizations',
    name: 'settings-organizations',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings/workspaces',
    name: 'settings-workspaces-entry',
    meta: { workspaceSettingsEntry: true },
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings/workspaces/:workspaceUUID',
    name: 'settings-workspace-overview',
    redirect: (to: RouteLocationGeneric) => ({
      name: 'settings-workspaces',
      params: { orgID: to.params.orgID, workspaceID: to.params.workspaceUUID },
      query: to.query,
      hash: to.hash,
    }),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings/organizations',
    name: 'settings-organization-overview',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: '/organizations',
    name: 'organizations',
    component: () => import('@/pages/OrganizationsPage.vue'),
  },
  {
    path: '/organizations/new',
    name: 'organization-create',
    component: () => import('@/pages/OrganizationCreatePage.vue'),
  },
  {
    // Platform management. It has no tenant scope: its own shell replaces the
    // workspace navigation, and the context guard admits platform managers only.
    path: '/management',
    component: () => import('@/pages/management/ManagementPage.vue'),
    meta: { management: true },
    children: [
      { path: '', name: 'management', redirect: '/management/addons' },
      ...managementSections.map(section => ({
        path: section.path,
        name: `management-${section.path}`,
        component: managementPages[section.path] ?? (() => import('@/pages/management/ManagementPlaceholder.vue')),
        meta: { management: true, managementSection: section },
      })),
    ],
  },
  {
    path: '/:pathMatch(.*)*',
    name: 'not-found',
    component: () => import('@/pages/NotFoundPage.vue'),
    meta: { public: true },
  },
]
