<script lang="ts">
import { defineComponent, h, type VNode } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import type { ChangeOp } from '../../api/types'

// ItemLine describes one item of a proposal or of its outcome (or a change
// an undo cannot reverse) in words: a fixed label per op (an unknown op is
// shown raw) and its untrusted paths as text, separated by spaces (so the
// line also reads as one sentence).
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
    // the label of an op with one path (or none); null for an unknown op
    const label = (op: string): string | null => {
      switch (op) {
        case 'mkdir' satisfies ChangeOp:
        case 'create_folder' satisfies ChangeOp:
          return $gettext('New folder')
        case 'trash' satisfies ChangeOp:
          return $gettext('To the trash')
        case 'restore' satisfies ChangeOp:
          return $gettext('Restore from the trash')
        case 'restore_version' satisfies ChangeOp:
          return $gettext('Restore the earlier version')
        case 'write_new' satisfies ChangeOp:
          return $gettext('New file')
        case 'overwrite' satisfies ChangeOp:
          return $gettext('Overwrite')
        case 'delete' satisfies ChangeOp:
          return $gettext('Delete')
        case 'reorganize' satisfies ChangeOp:
          return $gettext('Reorganization')
      }
      return null
    }
    return () => {
      const parts: VNode[] = []
      if (props.op === ('move' satisfies ChangeOp) || props.op === ('copy' satisfies ChangeOp)) {
        parts.push(word(props.op === ('move' satisfies ChangeOp) ? $gettext('Move') : $gettext('Copy')))
        if (props.from !== undefined) parts.push(path(props.from))
        parts.push(word($gettext('to')))
        if (props.to !== undefined) parts.push(path(props.to))
      } else {
        const known = label(props.op)
        if (known !== null) parts.push(word(known))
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
