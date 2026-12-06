// The sections of the platform management area: its routes, its navigation
// and what each page says until it is built.
export type ManagementIcon = 'addons' | 'services' | 'seeds' | 'organizations' | 'users' | 'metering'

export interface ManagementSection {
  // The route's path under /management.
  path: string
  title: string
  icon: ManagementIcon
  // One sentence: what will live on the page.
  description: string
}

export const managementSections: ManagementSection[] = [
  {
    path: 'addons',
    title: 'Add-ons',
    icon: 'addons',
    description: 'This page will hold the platform add-on catalog, which workspaces bind each add-on, and add-on workspace requests.',
  },
  {
    path: 'services',
    title: 'Services',
    icon: 'services',
    description: 'This page holds the platform services that are not add-ons: each one\'s workspace, its kubeconfig and its own objects.',
  },
  {
    path: 'seeds',
    title: 'Seeds',
    icon: 'seeds',
    description: 'This page holds what every team workspace gets without binding it: the APIs bound into it and the objects created there.',
  },
  {
    path: 'organizations',
    title: 'Organizations',
    icon: 'organizations',
    description: 'This page will list every organization and its workspaces, including restoring deleted ones.',
  },
  {
    path: 'users',
    title: 'Users',
    icon: 'users',
    description: 'This page will list every user account and per-user organization quota.',
  },
  {
    path: 'metering',
    title: 'Metering',
    icon: 'metering',
    description: 'This page holds every organization\'s plan, its usage against the plan\'s limits, and the overrides a manager gives it.',
  },
]
