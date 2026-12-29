import { onScopeDispose, readonly, ref, watch, type WatchSource } from 'vue'
import { copyTextToClipboard } from './clipboard'

export { copyTextToClipboard }

/** Copy feedback belongs to the displayed value/context, never a later view. */
export function useClipboardFeedback(scope: WatchSource<unknown>) {
  const copiedField = ref<string | null>(null)
  const pendingField = ref<string | null>(null)
  const errors = ref<Record<string, string>>({})
  let generation = 0
  let disposed = false
  let timer: ReturnType<typeof setTimeout> | undefined

  function clearTimer() {
    if (timer !== undefined) clearTimeout(timer)
    timer = undefined
  }

  function reset() {
    generation++
    clearTimer()
    copiedField.value = null
    pendingField.value = null
    errors.value = {}
  }

  watch(scope, reset, { flush: 'sync' })
  onScopeDispose(() => { disposed = true; reset() })

  async function copy(text: string, field: string, failureMessage: string): Promise<boolean> {
    if (disposed || pendingField.value !== null) return false
    const request = ++generation
    clearTimer()
    copiedField.value = null
    pendingField.value = field
    try {
      const ok = await copyTextToClipboard(text)
      if (!ok) throw new Error('clipboard unavailable')
      if (disposed || request !== generation) return false
      const nextErrors = { ...errors.value }
      delete nextErrors[field]
      errors.value = nextErrors
      copiedField.value = field
      timer = setTimeout(() => {
        if (request !== generation) return
        copiedField.value = null
        timer = undefined
      }, 2000)
      return true
    } catch {
      if (!disposed && request === generation) errors.value = { ...errors.value, [field]: failureMessage }
      return false
    } finally {
      if (!disposed && request === generation) pendingField.value = null
    }
  }

  return { copiedField: readonly(copiedField), pendingField: readonly(pendingField), errors: readonly(errors), copy }
}
