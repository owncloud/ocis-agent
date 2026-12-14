<script lang="ts">
import { defineComponent, h, type VNode } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import type { ItemOp } from '../../api/types'

// ItemLine describes one item of a proposal or of its outcome in words: a
// fixed label per op (an unknown op is shown raw) and its untrusted paths
// as text, separated by spaces (so the line also reads as one sentence).
export default defineComponent({
  name: 'ItemLine',
  props: {
    op: { type: String, required: true },
    path: { type: String, default: undefined },
    from: { type: String, default: undefined },
    to: { type: String, default: undefined }
  },
  setup(props) {
    const { $gettext } = useGettext()
    const word = (t: string) => h('span', { class: 'agent-item-op' }, t)
    const path = (p: string) => h(TextBlock, { text: p, wrap: 'normal', class: 'agent-mono agent-bidi' })
    return () => {
      const parts: VNode[] = []
      if (props.op === ('move' satisfies ItemOp)) {
        parts.push(word($gettext('Move')))
        if (props.from !== undefined) parts.push(path(props.from))
        parts.push(word($gettext('to')))
        if (props.to !== undefined) parts.push(path(props.to))
      } else {
        if (props.op === ('mkdir' satisfies ItemOp)) parts.push(word($gettext('New folder')))
        else if (props.op === ('trash' satisfies ItemOp)) parts.push(word($gettext('To the trash')))
        else if (props.op !== '') parts.push(h(TextBlock, { text: props.op, wrap: 'normal', class: 'agent-item-op agent-mono agent-bidi' }))
        for (const p of [props.path, props.from, props.to]) if (p !== undefined) parts.push(path(p))
      }
      const out: (VNode | string)[] = []
      parts.forEach((p, i) => {
        if (i > 0) out.push(' ')
        out.push(p)
      })
      return h('span', { class: 'agent-item-line' }, out)
    }
  }
})
</script>
