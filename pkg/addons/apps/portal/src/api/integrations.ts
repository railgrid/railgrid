// The integrations verbs on projects, as the Integrations and Providers tabs
// call them: v1's listProjectIntegrations, createProjectIntegration,
// patchProjectIntegration and removeProjectIntegration, on v2's
// projects/{name}/integrations.

import type { KubeObject } from '@portal/portalkit/kube'
import {
  listedCandidates,
  normalizeIntegrationsResponse,
  type ListedObject,
  type ProjectIntegration,
  type ProjectIntegrationCreatePayload,
  type ProjectIntegrationPatchPayload,
  type ProjectIntegrationsResponse,
  type ProviderExportResource,
  type ProviderItem,
} from '../integrations'
import type { RailgridContext } from '../types'
import { kubeClient, projectVerb } from './client'

const VERB = 'integrations'

// LIST_LIMIT bounds the objects listed of one resource as the person.
const LIST_LIMIT = 50

export const integrationsApi = {
  // listProjectIntegrations is the project's integrations, what it could
  // integrate with, and the catalog. Objects of the catalog's resources the
  // add-on could not list are listed here, as the person, and offered too.
  async listProjectIntegrations(ctx: RailgridContext | null, name: string): Promise<ProjectIntegrationsResponse> {
    const response = normalizeIntegrationsResponse(await projectVerb<unknown>(ctx, name, VERB))
    const listedByServer = new Set(response.listed)
    const toList: Array<{ provider: string; resource: ProviderExportResource }> = []
    for (const provider of response.providers) {
      if (!provider.ready) continue
      for (const resource of provider.export?.resources ?? []) {
        const group = resource.apiVersion.split('/')[0]
        if ((resource.actions ?? []).length && !listedByServer.has(`${group}/${resource.name}`)) toList.push({ provider: provider.name, resource })
      }
    }
    if (!toList.length || !ctx) return response
    const client = kubeClient(ctx)
    const listed = await Promise.all(toList.map(async ({ provider, resource }) => {
      const [group, version] = resource.apiVersion.split('/')
      try {
        const list = await client.list<KubeObject>({ group, version, resource: resource.name }, { limit: LIST_LIMIT })
        return { provider, resource, objects: (list.items ?? []) as ListedObject[] }
      } catch {
        // A kind the person may not list is not offered.
        return { provider, resource, objects: [] as ListedObject[] }
      }
    }))
    return { ...response, available: [...response.available, ...listedCandidates(response.providers, listed, response.items, response.available, name)] }
  },

  // listProviders is the bound add-ons as the catalog has them, for the
  // Providers tab.
  async listProviders(ctx: RailgridContext | null, name: string): Promise<ProviderItem[]> {
    return normalizeIntegrationsResponse(await projectVerb<unknown>(ctx, name, VERB)).providers
  },

  async createProjectIntegration(ctx: RailgridContext | null, name: string, body: ProjectIntegrationCreatePayload): Promise<ProjectIntegration> {
    return projectVerb<ProjectIntegration>(ctx, name, VERB, { method: 'POST', input: body })
  },

  async patchProjectIntegration(ctx: RailgridContext | null, name: string, alias: string, body: ProjectIntegrationPatchPayload): Promise<ProjectIntegration> {
    return projectVerb<ProjectIntegration>(ctx, name, VERB, { method: 'PATCH', tail: alias, input: body })
  },

  async removeProjectIntegration(ctx: RailgridContext | null, name: string, alias: string): Promise<void> {
    await projectVerb<void>(ctx, name, VERB, { method: 'DELETE', tail: alias })
  },
}
