import { ORGANIZATION_ROUTE, WORKSPACE_ROUTE } from '@/portalkit/navigation'
import type { RouteLocationGeneric } from 'vue-router'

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
    path: '/:pathMatch(.*)*',
    name: 'not-found',
    component: () => import('@/pages/NotFoundPage.vue'),
    meta: { public: true },
  },
]
