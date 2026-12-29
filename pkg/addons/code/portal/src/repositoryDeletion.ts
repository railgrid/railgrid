import type { ConfirmOptions } from '@portal/portalkit/confirm'
import type { Repository } from './types'

export interface RepositoryDeletionPresentation {
  confirmation: ConfirmOptions
  actionLabel: string
  pendingLabel: string
}

type RepositoryDeletionSnapshot = Pick<Repository, 'name' | 'repo' | 'owner' | 'existingOnly' | 'deletionPolicy' | 'retainsRemote'>

export function repositoryDeletionPresentation(repository: RepositoryDeletionSnapshot): RepositoryDeletionPresentation {
  const remoteName = repository.owner ? `${repository.owner}/${repository.repo}` : repository.repo || repository.name
  const retainsRemote = repository.retainsRemote ?? (repository.existingOnly === true || repository.deletionPolicy !== 'Delete')
  if (retainsRemote) {
    return {
      confirmation: {
        title: `Detach repository "${remoteName}"?`,
        message: `This removes the Railgrid registration for ${remoteName} and revokes its deploy keys. The GitHub repository is retained.`,
        confirmLabel: 'Detach',
        danger: false,
      },
      actionLabel: 'Detach repository',
      pendingLabel: 'Detaching repository',
    }
  }

  return {
    confirmation: {
      title: `Delete repository "${remoteName}" on GitHub?`,
      message: repository.existingOnly
        ? 'Railgrid has not confirmed that the GitHub repository will be retained. This action may delete it permanently.'
        : `This permanently deletes ${remoteName} on GitHub and removes it from Railgrid. This cannot be undone.`,
      confirmLabel: 'Delete on GitHub',
      danger: true,
    },
    actionLabel: 'Delete repository',
    pendingLabel: 'Deleting repository',
  }
}
