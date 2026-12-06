// The sections of the platform management area: its routes, its navigation
// and what each page says until it is built.
export type ManagementIcon = 'addons' | 'organizations' | 'users' | 'metering'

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
    description: 'This page will show accounts, usage and limits.',
  },
]
