// missingAddonNotice says why a link to an add-on's pages cannot open in
// this workspace. The catalog lists every add-on the workspace may bind, so
// one it does not list has not been published at all: binding cannot help,
// and for a development add-on the usual cause is a server that has not
// started (it publishes the add-on when it starts).

// PROJECTS_PATH is App Studio's project list, below the workspace scope.
export const PROJECTS_PATH = '/addons/agents/projects'

export interface MissingAddonRow {
  name: string
  displayName: string
  bound: boolean
  hasUI: boolean
}

export type MissingAddonState = 'unbound' | 'unpublished' | 'no-pages'

export interface MissingAddonNotice {
  state: MissingAddonState
  title: string
  message: string
  // projectsLink says the notice should point at App Studio's projects,
  // where a development add-on's project shows why its server is down.
  projectsLink: boolean
}

export function missingAddonNotice(name: string, rows: readonly MissingAddonRow[]): MissingAddonNotice {
  const row = rows.find(r => r.name === name)
  if (!row) {
    return {
      state: 'unpublished',
      title: `The ${name} add-on is not published yet`,
      message: 'No server has published this add-on, so it cannot be bound yet. A development add-on is published when its server starts: open its project to see whether the server is running and why it stopped.',
      projectsLink: true,
    }
  }
  const label = row.displayName || row.name
  if (row.bound) {
    return {
      state: 'no-pages',
      title: `${label} has no pages`,
      message: 'This add-on is bound in this workspace but brings no Console pages of its own.',
      projectsLink: false,
    }
  }
  return {
    state: 'unbound',
    title: `${label} is not bound in this workspace`,
    message: 'The page you followed belongs to it. Bind it below to open its pages, or ask a workspace admin to.',
    projectsLink: false,
  }
}
