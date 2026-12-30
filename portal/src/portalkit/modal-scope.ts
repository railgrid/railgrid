import { inject, provide, toValue, type InjectionKey, type MaybeRefOrGetter } from 'vue'

export type ModalClassValue = string | readonly string[] | undefined | null | false
export type ModalClassSource = MaybeRefOrGetter<ModalClassValue>

export const MODAL_PANEL_CLASS_KEY: InjectionKey<ModalClassSource> = Symbol('railgrid.modalPanelClass')

/**
 * Provide one or more class names (string, array, ref, or getter) that every
 * descendant `<ModalDialog>` merges onto its teleported panel element.
 * Call once in an add-on's root `App.vue` so teleported dialogs keep the
 * add-on's root CSS scope class.
 */
export function provideModalPanelClass(source: ModalClassSource): void {
  const parent = useInjectedModalPanelClass()
  if (parent !== undefined) {
    provide(MODAL_PANEL_CLASS_KEY, () => resolveModalPanelClasses(parent, toValue(source)))
    return
  }
  provide(MODAL_PANEL_CLASS_KEY, source)
}

/**
 * Read the ancestor-provided modal panel class source, if any.
 */
export function useInjectedModalPanelClass(): ModalClassSource | undefined {
  return inject(MODAL_PANEL_CLASS_KEY, undefined)
}

/**
 * Merge provided and explicit modal panel classes into a deduplicated token
 * list while preserving insertion order.
 */
export function resolveModalPanelClasses(
  provided: ModalClassSource,
  explicit?: ModalClassValue,
): string[] {
  const seen = new Set<string>()
  const result: string[] = []
  const append = (value: ModalClassValue) => {
    if (!value) return
    const parts = Array.isArray(value) ? value : [value]
    for (const part of parts) {
      if (typeof part !== 'string') continue
      for (const token of part.trim().split(/\s+/)) {
        if (token && !seen.has(token)) {
          seen.add(token)
          result.push(token)
        }
      }
    }
  }
  append(toValue(provided))
  append(explicit)
  return result
}
