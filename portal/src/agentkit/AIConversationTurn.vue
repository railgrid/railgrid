<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIConversationTurn only composes the neutral AIMessage frame. Providers
  retain transport, projection, ordering, sanitization, and lifecycle state;
  each presentation surface arrives through a named slot.
-->
<script lang="ts">
import { Comment, Fragment, Text, computed, defineComponent, h, type PropType, type VNode } from 'vue'
import AIMessage from './AIMessage.vue'
import { ensureAgentUIStyles } from '../agentkit/styles'
import type { AIConversationTurnRole } from './conversation'
import { safeConversationID } from './conversation'

/**
 * Vue keeps a declared conditional slot as a comment vnode while its
 * condition is false. Check the rendered vnode tree at render time so those
 * placeholders do not create empty flex regions in the message frame.
 */
function hasRenderableNodes(nodes: readonly unknown[]): boolean {
  return nodes.some((node) => {
    if (node === null || node === undefined || typeof node === 'boolean') return false
    if (typeof node === 'string') return node.trim().length > 0
    if (typeof node !== 'object') return true

    const vnode = node as VNode
    if (vnode.type === Comment) return false
    if (vnode.type === Fragment) {
      return Array.isArray(vnode.children) && hasRenderableNodes(vnode.children)
    }
    if (vnode.type === Text) {
      return hasRenderableNodes(Array.isArray(vnode.children) ? vnode.children : [vnode.children])
    }
    return true
  })
}

export default defineComponent({
  name: 'AIConversationTurn',
  props: {
    /** Stable provider-owned turn identity. */
    turnId: { type: String, default: '' },
    /** Compatibility alias for adapters that already call the identity `id`. */
    id: { type: String, default: '' },
    /** Compatibility alias for message-oriented projections. */
    messageId: { type: String, default: '' },
    role: { type: String as PropType<AIConversationTurnRole>, required: true },
    bubble: { type: Boolean, default: false },
    self: { type: Boolean, default: false },
    ariaLabel: { type: String, default: '' },
    copyText: { type: String, default: '' },
  },
  setup(props, { slots }) {
    const generatedTurnID = safeConversationID('k-ai-conversation-turn')
    const resolvedTurnID = computed(() => {
      const value = props.turnId || props.id || props.messageId
      return value ? safeConversationID('k-ai-conversation-turn', value) : generatedTurnID
    })

    // Evaluate each slot at most once per render and reuse the resulting VNodes
    // so conditional slot checks never duplicate child vnode creation.
    function renderableSlot(name: string): VNode[] | undefined {
      const slot = slots[name]
      if (!slot) return undefined
      const nodes = slot()
      return hasRenderableNodes(nodes) ? nodes : undefined
    }

    ensureAgentUIStyles()

    return () => {
      const beforeNodes = renderableSlot('before')
      const progressNodes = renderableSlot('progress')
      const traceNodes = renderableSlot('trace')
      const outputSlotName = (() => {
        const out = renderableSlot('output')
        if (out) return { name: 'output' as const, nodes: out }
        const def = renderableSlot('default')
        if (def) return { name: 'default' as const, nodes: def }
        return undefined
      })()
      const interruptNodes = renderableSlot('interrupt')
      const metadataNodes = renderableSlot('metadata')
      const afterNodes = renderableSlot('after')

      // Reuse each pre-evaluated VNode[] only on AIMessage's initial call for
      // this render pass; if AIMessage re-renders independently (e.g. Copy
      // button state change), re-invoke the parent slots so mounted VNodes
      // are never recycled across independent child renders.
      const messageSlots: Record<string, () => VNode[]> = {}
      if (beforeNodes || progressNodes || traceNodes) {
        let beforeUsed = false
        messageSlots.before = () => {
          const b = beforeUsed ? renderableSlot('before') : beforeNodes
          const p = beforeUsed ? renderableSlot('progress') : progressNodes
          const t = beforeUsed ? renderableSlot('trace') : traceNodes
          beforeUsed = true
          const children: VNode[] = []
          if (b) children.push(h('div', { class: 'k-ai-conversation-turn__before' }, b))
          if (p) children.push(h('div', { class: 'k-ai-conversation-turn__progress' }, p))
          if (t) children.push(h('div', { class: 'k-ai-conversation-turn__trace' }, t))
          return children
        }
      }
      if (outputSlotName) {
        let outputUsed = false
        messageSlots.default = () => {
          if (!outputUsed) {
            outputUsed = true
            return outputSlotName.nodes
          }
          return renderableSlot('output') ?? renderableSlot('default') ?? []
        }
      }
      if (interruptNodes || metadataNodes || afterNodes) {
        let afterUsed = false
        messageSlots.after = () => {
          const i = afterUsed ? renderableSlot('interrupt') : interruptNodes
          const m = afterUsed ? renderableSlot('metadata') : metadataNodes
          const a = afterUsed ? renderableSlot('after') : afterNodes
          afterUsed = true
          const children: VNode[] = []
          if (i) children.push(h('div', { class: 'k-ai-conversation-turn__interrupt' }, i))
          if (m) children.push(h('div', { class: 'k-ai-conversation-turn__metadata' }, m))
          if (a) children.push(h('div', { class: 'k-ai-conversation-turn__after' }, a))
          return children
        }
      }

      return h(
        AIMessage,
        {
          id: resolvedTurnID.value,
          class: 'k-ai-conversation-turn',
          role: props.role,
          bubble: props.bubble,
          self: props.self,
          copyText: props.copyText,
          ariaLabel: props.ariaLabel || undefined,
        },
        messageSlots,
      )
    }
  },
})
</script>
