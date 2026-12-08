import { describe, expect, it } from 'vitest'
import { templateProvidesRows } from './templateProvides'

describe('templateProvidesRows', () => {
  it('names what an add-on with a backend has', () => {
    expect(templateProvidesRows({
      persistence: ['WorkspaceObjects', 'RelationalDatabase'],
      compute: ['AddonServer', 'AddonEndpoints', 'BackgroundReconciler'],
      userInterface: ['ConsolePages'],
    })).toEqual([
      { key: 'persistence', label: 'Data', values: ['Objects in the workspace', 'Its own Postgres database'] },
      { key: 'compute', label: 'Runs', values: ['Add-on server: verbs and assistant tools', 'Backend endpoints', 'Background reconciler'] },
      { key: 'userInterface', label: 'Opens as', values: ['Pages in the console'] },
    ])
  })

  it('tells a database inside the template from a connection to one', () => {
    const [inside] = templateProvidesRows({ persistence: ['RelationalDatabase'], compute: ['WebServer'], userInterface: ['Website'] })
    const [connected] = templateProvidesRows({ persistence: ['DatabaseConnection'], compute: ['WebServer'], userInterface: ['Website'] })
    expect(inside.values).toEqual(['Its own Postgres database'])
    expect(connected.values).toEqual(['Connects to a separate database'])
  })

  it('shows nothing for a template that declares nothing, and an unknown value as it is', () => {
    expect(templateProvidesRows(undefined)).toEqual([])
    expect(templateProvidesRows({ persistence: ['Ledger'], compute: [], userInterface: [] })).toEqual([
      { key: 'persistence', label: 'Data', values: ['Ledger'] },
    ])
  })
})
