import { ORGANIZATION_ROUTE, UUID_PATTERN, WORKSPACE_ROUTE } from '@/portalkit/navigation'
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
    // Branded invitation landing page for stateless signed /join/<token> links.
    path: '/join/:token([A-Za-z0-9_.-]{16,2048})',
    name: 'join-invite',
    sensitive: true,
    component: () => import('@/pages/JoinPage.vue'),
    meta: { public: true },
  },
  {
    // Anonymous public share link served by a core add-on's micro-frontend.
    path: '/s/:addon([a-z0-9-]+)/:token([A-Za-z0-9_-]{16,128})',
    name: 'public-addon-share',
    sensitive: true,
    component: () => import('@/pages/PublicAddonSharePage.vue'),
    meta: { public: true, publicShare: true },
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
    // Legacy workspace MCP URL redirects into Settings -> Workspace -> MCP & tokens.
    path: WORKSPACE_ROUTE + '/mcp',
    name: 'mcp',
    redirect: (to: RouteLocationGeneric) => ({
      name: 'settings-workspace-mcp',
      params: { orgID: to.params.orgID, workspaceID: to.params.workspaceID },
      query: to.query,
      hash: to.hash,
    }),
  },
  {
    // The add-ons the workspace can bind.
    path: WORKSPACE_ROUTE + '/addons',
    name: 'addons',
    component: () => import('@/pages/AddonCatalogPage.vue'),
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
    path: WORKSPACE_ROUTE + '/settings/workspaces/members',
    name: 'settings-workspace-members',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE + '/settings/workspaces/mcp',
    name: 'settings-workspace-mcp',
    meta: { telemetryName: 'mcp' },
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE + '/settings/organizations',
    name: 'settings-organizations',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE + '/settings/organizations/workspaces',
    name: 'settings-organization-workspaces',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE + '/settings/organizations/members',
    name: 'settings-organization-members',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: WORKSPACE_ROUTE + '/settings/organizations/billing',
    name: 'settings-organization-billing',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings/workspaces',
    name: 'settings-workspaces-entry',
    meta: { workspaceSettingsEntry: true },
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: `${ORGANIZATION_ROUTE}/settings/workspaces/:workspaceUUID([adon]{0,5}-?${UUID_PATTERN})`,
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
    path: ORGANIZATION_ROUTE + '/settings/organizations/workspaces',
    name: 'settings-organization-workspaces-org',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings/organizations/members',
    name: 'settings-organization-members-org',
    component: () => import('@/pages/TenantSettingsPage.vue'),
  },
  {
    path: ORGANIZATION_ROUTE + '/settings/organizations/billing',
    name: 'settings-organization-billing-org',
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
