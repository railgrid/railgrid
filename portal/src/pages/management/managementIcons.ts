import { Blocks, Building2, Gauge, Server, Sprout, Users } from 'lucide-vue-next'
import type { ManagementIcon } from './managementSections'

export const managementIcons: Record<ManagementIcon, typeof Blocks> = {
  addons: Blocks,
  services: Server,
  seeds: Sprout,
  organizations: Building2,
  users: Users,
  metering: Gauge,
}
