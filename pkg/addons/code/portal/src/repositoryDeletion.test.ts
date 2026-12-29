import { describe, expect, it } from 'vitest'

import { repositoryDeletionPresentation } from './repositoryDeletion'
import type { Repository } from './types'
import collectionSource from './views/RepositoriesView.vue?raw'
import detailSource from './views/RepoDetailView.vue?raw'

const importedRepository: Repository = {
  name: 'railgrid-orders',
  uid: 'orders-uid',
  connectionRef: 'github',
  repo: 'orders',
  owner: 'railgrid',
  existingOnly: true,
  retainsRemote: true,
  visibility: 'private',
  ready: true,
}

describe('repository deletion presentation', () => {
  it('explains that detaching a retained repository keeps its GitHub repository and revokes deploy keys', () => {
    expect(repositoryDeletionPresentation(importedRepository)).toEqual({
      confirmation: {
        title: 'Detach repository "railgrid/orders"?',
        message: 'This removes the Railgrid registration for railgrid/orders and revokes its deploy keys. The GitHub repository is retained.',
        confirmLabel: 'Detach',
        danger: false,
      },
      actionLabel: 'Detach repository',
      pendingLabel: 'Detaching repository',
    })
  })

  it('defaults to detach when retainsRemote and deletionPolicy are absent', () => {
    expect(repositoryDeletionPresentation({
      name: 'orders',
      repo: 'orders',
      owner: 'railgrid',
    })).toMatchObject({
      confirmation: {
        title: 'Detach repository "railgrid/orders"?',
        confirmLabel: 'Detach',
        danger: false,
      },
      actionLabel: 'Detach repository',
      pendingLabel: 'Detaching repository',
    })
  })

  it('uses Delete on GitHub copy when deletionPolicy is Delete and retainsRemote is omitted', () => {
    expect(repositoryDeletionPresentation({
      name: 'orders',
      repo: 'orders',
      owner: 'railgrid',
      deletionPolicy: 'Delete',
    })).toEqual({
      confirmation: {
        title: 'Delete repository "railgrid/orders" on GitHub?',
        message: 'This permanently deletes railgrid/orders on GitHub and removes it from Railgrid. This cannot be undone.',
        confirmLabel: 'Delete on GitHub',
        danger: true,
      },
      actionLabel: 'Delete repository',
      pendingLabel: 'Deleting repository',
    })
  })

  it('uses Delete on GitHub copy when retainsRemote is explicitly false', () => {
    expect(repositoryDeletionPresentation({ ...importedRepository, retainsRemote: false })).toEqual({
      confirmation: {
        title: 'Delete repository "railgrid/orders" on GitHub?',
        message: 'This permanently deletes railgrid/orders on GitHub and removes it from Railgrid. This cannot be undone.',
        confirmLabel: 'Delete on GitHub',
        danger: true,
      },
      actionLabel: 'Delete repository',
      pendingLabel: 'Deleting repository',
    })
  })

  it.each([false, undefined])('preserves the irreversible GitHub deletion warning when existing-only is %s', existingOnly => {
    expect(repositoryDeletionPresentation({ ...importedRepository, existingOnly, retainsRemote: false })).toEqual({
      confirmation: {
        title: 'Delete repository "railgrid/orders" on GitHub?',
        message: 'This permanently deletes railgrid/orders on GitHub and removes it from Railgrid. This cannot be undone.',
        confirmLabel: 'Delete on GitHub',
        danger: true,
      },
      actionLabel: 'Delete repository',
      pendingLabel: 'Deleting repository',
    })
  })

  it('keeps list and detail deletes behind the shared presentation confirmation', () => {
    expect(collectionSource).toMatch(/const ok = await confirmDialog\(repositoryDeletionPresentation\(repository\)\.confirmation\)[\s\S]*?if \(!ok \|\| !mounted\) return[\s\S]*?await api\.deleteRepository\(repository\)/)
    expect(detailSource).toMatch(/const ok = await confirmDialog\(repositoryDeletionPresentation\(current\)\.confirmation\)[\s\S]*?if \(!ok \|\| !mounted \|\| repo\.value\?\.name !== current\.name \|\| repo\.value\?\.uid !== current\.uid [^\n]*\) return[\s\S]*?await api\.deleteRepository\(current\)/)
  })

  it('uses non-danger action tone and Detaching status when remote is retained', () => {
    expect(detailSource).not.toMatch(/tone:\s*'danger'/)
    expect(detailSource).toMatch(/tone:\s*repositoryDeletionCopy\.value\?\.confirmation\.danger \? 'danger' : undefined/)
    expect(collectionSource).toMatch(/deletion\.confirmation\.danger \? 'Deleting' : 'Detaching'/)
    expect(detailSource).toMatch(/confirmation\.danger === false \? 'Detaching' : 'Deleting'/)
  })
})
