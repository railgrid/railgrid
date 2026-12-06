import { Blocks, Building2, Gauge, Users } from 'lucide-vue-next'
import type { ManagementIcon } from './managementSections'

export const managementIcons: Record<ManagementIcon, typeof Blocks> = {
  addons: Blocks,
  organizations: Building2,
  users: Users,
  metering: Gauge,
}
