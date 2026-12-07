import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { GreetingsAPI } from '../api'

// askToDelete asks the person, in the console's own dialog, whether to
// delete the Greeting.
export function askToDelete(name: string): Promise<boolean> {
  return confirmDialog({
    title: `Delete greeting "${name}"?`,
    message: 'The Greeting and its message are removed from this workspace.',
    confirmLabel: 'Delete',
    danger: true,
  })
}

// remove deletes the Greeting and says so. The uid makes the delete
// conditional: a Greeting recreated under the same name meanwhile is not the
// one the person agreed to delete.
export async function remove(api: GreetingsAPI, name: string, uid?: string): Promise<void> {
  await api.remove(name, uid)
  toast('info', `Greeting ${name} deleted.`)
}
