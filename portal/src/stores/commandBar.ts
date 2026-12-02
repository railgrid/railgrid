/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

import { computed, ref, watch } from 'vue'
import { defineStore } from 'pinia'
import { useRouter } from 'vue-router'
import { authFetch } from '../auth/session'
import {
  buildCommandCatalog,
  ForEachResourceCache,
  readRecentCommandIds,
  recordRecentCommandId,
  toHostCommandSummaries,
  type Command,
  type CommandNavTarget,
} from '../lib/commands'
import { trackEvent } from '../telemetry/track'
import { useAdminStore } from './admin'
import { useAgentOverlayStore } from './agentOverlay'
import { useAuthStore } from './auth'
import { useProvidersStore } from './providers'
import { useTenantStore } from './tenant'

export const useCommandBarStore = defineStore('commandBar', () => {
  const router = useRouter()
  const auth = useAuthStore()
  const tenant = useTenantStore()
  const providers = useProvidersStore()
  const admin = useAdminStore()
  const assistant = useAgentOverlayStore()

  const open = ref(false)
  const forEachCache = new ForEachResourceCache()
  const forEachTick = ref(0)
  const recentIds = ref<string[]>([])

  const viewerKey = computed(() => {
    const u = auth.user as { email?: string; sub?: string; userId?: string } | null
    return (u?.sub || u?.userId || u?.email || 'anon').trim()
  })

  const workspaceKey = computed(() => auth.clusterName || tenant.workspaceUUID || tenant.orgUUID || 'default')

  const scopePrefix = computed(() => {
    if (tenant.orgUUID && tenant.workspaceUUID) return `/${tenant.orgUUID}/${tenant.workspaceUUID}`
    if (tenant.orgUUID) return `/${tenant.orgUUID}`
    return ''
  })

  const navTargets = computed<CommandNavTarget[]>(() => {
    const prefix = scopePrefix.value
    const items: CommandNavTarget[] = [
      { label: 'Home', to: `${prefix || '/'}`, source: 'Railgrid', keywords: ['dashboard', 'overview'] },
      { label: 'Threads', to: `${prefix}/threads`, source: 'Railgrid', keywords: ['inbox', 'sessions', 'unread'] },
      { label: 'Add-ons', to: `${prefix}/providers`, source: 'Railgrid', keywords: ['providers', 'catalog'] },
      { label: 'Settings', to: `${prefix}/settings/workspaces`, source: 'Railgrid', keywords: ['preferences', 'workspaces', 'models'] },
    ]
    for (const p of providers.enabledNavItems) {
      items.push({
        label: p.label,
        to: `${prefix}${p.to}`,
        source: p.label,
        children: (p.children ?? []).map((child) => ({
          label: child.label,
          to: `${prefix}${child.to}`,
        })),
      })
    }
    if (admin.isAdmin === true) {
      items.push({ label: 'Platform Admin', to: '/admin', source: 'Railgrid', keywords: ['admin', 'platform'] })
    }
    return items
  })

  function syncRecent() {
    recentIds.value = readRecentCommandIds(viewerKey.value, workspaceKey.value)
  }

  watch([viewerKey, workspaceKey], () => {
    forEachCache.clear()
    forEachTick.value++
    syncRecent()
  }, { immediate: true })

  async function refreshForEach(): Promise<void> {
    const cluster = auth.clusterName
    if (!cluster) return
    const enabled = new Set(Object.keys(providers.bindingNamesByProvider))
    const tasks: Promise<unknown>[] = []
    for (const p of providers.items) {
      if (!enabled.has(p.name) || !p.ready) continue
      for (const cmd of p.serving?.ui?.commands ?? []) {
        if (!cmd.forEach) continue
        tasks.push(forEachCache.ensure(p, cmd.forEach, cluster, (url, init) => authFetch(url, init)))
      }
    }
    if (!tasks.length) return
    await Promise.allSettled(tasks)
    forEachTick.value++
  }

  const commands = computed<Command[]>(() => {
    void forEachTick.value
    const isWorkspaceAdmin = admin.isAdmin === true || tenant.activeWorkspace?.role === 'admin' || tenant.activeOrg?.role === 'admin'
    return buildCommandCatalog({
      providers: providers.items,
      enabledNames: new Set(Object.keys(providers.bindingNamesByProvider)),
      isWorkspaceAdmin,
      scopePrefix: scopePrefix.value,
      navigate: (target: string) => { void router.push(target) },
      navTargets: navTargets.value,
      forEachItems: forEachCache.snapshot(),
    })
  })

  const actionCommands = computed(() => commands.value.filter((c) => c.group === 'action' && !c.disabledReason))
  const hostCommandSummaries = computed(() => toHostCommandSummaries(commands.value))
  const assistantAvailable = computed(() => Boolean(assistant.askAgentAvailable && assistant.selectedAgent))

  function openBar(source: 'shortcut' | 'sidebar' | 'footer' | 'other' = 'other'): void {
    syncRecent()
    open.value = true
    trackEvent('command_bar_opened', { source })
    void refreshForEach()
  }

  function closeBar(): void {
    open.value = false
  }

  function runCommand(cmd: Command, surface: 'command_bar' | 'home_slash' | 'overlay_slash' = 'command_bar'): void {
    if (cmd.disabledReason) return
    recentIds.value = recordRecentCommandId(viewerKey.value, workspaceKey.value, cmd.id)
    trackEvent('command_run', {
      id: cmd.id,
      group: cmd.group,
      source: cmd.source,
      surface,
    })
    void cmd.run()
  }

  function runById(id: string, surface: 'command_bar' | 'home_slash' | 'overlay_slash' = 'overlay_slash'): boolean {
    const cmd = commands.value.find((c) => c.id === id)
    if (!cmd || cmd.disabledReason) return false
    runCommand(cmd, surface)
    return true
  }

  function askAssistant(query: string): void {
    const trimmed = query.trim()
    if (!trimmed) return
    trackEvent('command_ask_assistant', { length: String(trimmed.length) })
    assistant.ask({ question: trimmed }, { provider: 'host' })
  }

  return {
    open,
    commands,
    actionCommands,
    hostCommandSummaries,
    recentIds,
    assistantAvailable,
    openBar,
    closeBar,
    runCommand,
    runById,
    askAssistant,
    refreshForEach,
  }
})
