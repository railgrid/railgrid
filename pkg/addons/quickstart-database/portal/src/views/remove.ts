import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { GuestbooksAPI } from '../api'

// askToDelete asks the person, in the console's own dialog, whether to
// delete the Guestbook.
export function askToDelete(name: string): Promise<boolean> {
  return confirmDialog({
    title: `Delete guestbook "${name}"?`,
    message: 'The Guestbook and every entry signed in it are removed from this workspace.',
    confirmLabel: 'Delete',
    danger: true,
  })
}

// remove deletes the Guestbook and says so. The uid makes the delete
// conditional: a Guestbook recreated under the same name meanwhile is not the
// one the person agreed to delete.
export async function remove(api: GuestbooksAPI, name: string, uid?: string): Promise<void> {
  await api.remove(name, uid)
  toast('info', `Guestbook ${name} deleted.`)
}
