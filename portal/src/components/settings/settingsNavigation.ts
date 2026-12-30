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

export type SettingsNavIcon = 'general' | 'members' | 'mcp' | 'organization' | 'workspaces' | 'billing'

export interface SettingsNavItem {
  id: string
  label: string
  to: string
  icon: SettingsNavIcon
  active: boolean
  count?: number | null
  alert?: boolean
}

export interface SettingsNavGroup {
  key: 'workspace' | 'organization'
  heading: string
  scopeLabel: string
  items: SettingsNavItem[]
}
