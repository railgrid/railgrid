import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { OncallAPI } from '../api'

// askToDelete asks the person, in the console's own dialog, whether to
// delete the Rota.
export function askToDelete(name: string): Promise<boolean> {
  return confirmDialog({
    title: `Delete rota "${name}"?`,
    message: 'The Rota and its planned shifts are removed from this workspace.',
    confirmLabel: 'Delete',
    danger: true,
  })
}

// remove deletes the Rota and says so. The uid makes the delete
// conditional: a Rota recreated under the same name meanwhile is not the
// one the person agreed to delete.
export async function remove(api: OncallAPI, name: string, uid?: string): Promise<void> {
  await api.remove(name, uid)
  toast('info', `Rota ${name} deleted.`)
}
