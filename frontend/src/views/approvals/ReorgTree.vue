<template>
  <ul
    ref="list"
    role="tree"
    class="agent-tree"
    :aria-label="label"
    :aria-multiselectable="selection ? 'true' : undefined"
    @keydown="onKey"
  >
    <li
      v-for="r in rows"
      :key="r.node.path"
      role="treeitem"
      :class="rowClass(r.node)"
      :data-path="r.node.path"
      :aria-level="r.node.level"
      :aria-posinset="r.posinset"
      :aria-setsize="r.setsize"
      :aria-expanded="r.node.children.length > 0 ? (expanded.has(r.node.path) ? 'true' : 'false') : undefined"
      :aria-checked="ariaChecked(r.node)"
      :tabindex="r.node.path === activePath ? 0 : -1"
      :title="movedFrom(r.node) ? fromTitle(movedFrom(r.node)!) : undefined"
      :style="{ '--agent-tree-level': Math.min(r.node.level - 1, MAX_INDENT) }"
      @click="activePath = r.node.path"
      @focus="activePath = r.node.path"
    >
      <span class="agent-tree-twist" aria-hidden="true" @click.stop="toggleOpen(r.node)">
        <oc-icon
          v-if="r.node.children.length > 0"
          :name="expanded.has(r.node.path) ? 'arrow-down-s' : 'arrow-right-s'"
          size="small"
        />
      </span>
      <span
        v-if="checkOf(r.node) !== 'none'"
        :class="['agent-tree-check', `agent-tree-check--${checkOf(r.node)}`]"
        aria-hidden="true"
        @click.stop="checkClick(r.node)"
      />
      <oc-icon
        class="agent-tree-icon"
        :name="r.node.kind === 'folder' ? 'folder-2' : 'file'"
        size="small"
        aria-hidden="true"
      />
      <component
        :is="struck(r.node) ? 'del' : 'span'"
        class="agent-tree-name agent-bidi"
        @click="nameClick(r.node)"
      >
        <TextBlock :text="r.node.name" wrap="normal" />
      </component>
      <span v-if="leftOut(r.node)" class="agent-sr-only" v-text="' ' + $gettext('(not approved)')" />
      <template v-if="tagOf(r.node)">{{ ' ' }}</template>
      <span v-if="tagOf(r.node)" :class="['agent-tree-tag', 'agent-chip', `agent-chip--${tagOf(r.node)!.tone}`]">
        {{ tagOf(r.node)!.text }}
      </span>
      <template v-if="movedFrom(r.node)">{{ ' ' }}</template>
      <span v-if="movedFrom(r.node)" class="agent-tree-from">
        <span v-text="$gettext('from')" />{{ ' ' }}<TextBlock :text="movedFrom(r.node)!" wrap="normal" class="agent-bidi" />
      </span>
    </li>
  </ul>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import { visibleText } from '../../util/visibleText'
import type { ItemOp } from '../../api/types'
import { checkState, initialExpanded, visibleRows, type CheckState, type TreeNode } from './reorg'

// ReorgTree draws one side of a proposal with items as an ARIA tree: one
// row per visible node (aria-level, -posinset, -setsize), a single tab
// stop (roving tabindex), arrow keys, Home and End to move, Right and Left
// (or Enter) to open and close folders, Space to tick or untick the row's
// items. Large trees start with their subtrees collapsed, and only the
// rows of open folders exist. Names are untrusted text (TextBlock).
// selection is null when nothing can be ticked; toggle asks the parent to
// tick (on) or untick these item ids.
const props = defineProps<{
  root: TreeNode
  side: 'before' | 'after'
  label: string
  selection: Set<string> | null
  // approved: the items a decided partial approval kept (read-only trees
  // show the others as left out); null for a whole one or none
  approved?: Set<string> | null
  // proposal identifies what is shown (approval id and args_hash): a new
  // root for the same proposal (a refetch) keeps the open folders and the
  // active row
  proposal: string
  movedFromOf: (itemId: string) => string | undefined
}>()
// MAX_INDENT caps the indentation (deeper levels line up), so a deep tree
// keeps room for its names.
const MAX_INDENT = 12
const emit = defineEmits<{ toggle: [ids: string[], on: boolean] }>()
const { $gettext, interpolate } = useGettext()

const expanded = ref(new Set<string>())
const activePath = ref('')
let shownProposal: string | null = null
watch(
  () => props.root,
  (root) => {
    if (shownProposal !== props.proposal) {
      shownProposal = props.proposal
      expanded.value = initialExpanded(root)
      activePath.value = root.path
      return
    }
    const folders = new Set<string>()
    const walk = (t: TreeNode) => {
      if (t.children.length > 0) folders.add(t.path)
      t.children.forEach(walk)
    }
    walk(root)
    expanded.value = new Set([...expanded.value].filter((p) => folders.has(p)))
    if (!visibleRows(root, expanded.value).some((r) => r.node.path === activePath.value)) activePath.value = root.path
  },
  { immediate: true }
)

const rows = computed(() => visibleRows(props.root, expanded.value))
const list = ref<HTMLElement | null>(null)

// The root has no checkbox: neither tree holds every item (trashed items
// show only before, new folders only after), so the review's Tick all and
// Untick all stand in for it.
const checkOf = (n: TreeNode): CheckState =>
  props.selection && n !== props.root ? checkState(props.selection, n.itemIds) : 'none'
const ariaChecked = (n: TreeNode): 'true' | 'false' | 'mixed' | undefined => {
  const s = checkOf(n)
  return s === 'none' ? undefined : s === 'mixed' ? 'mixed' : s === 'on' ? 'true' : 'false'
}

// struck: an item going to the trash, in "before"
const struck = (n: TreeNode) => n.op === ('trash' satisfies ItemOp) && props.side === 'before'

const rowClass = (n: TreeNode) => [
  'agent-tree-row',
  {
    'agent-tree-row--new': n.op === ('mkdir' satisfies ItemOp),
    'agent-tree-row--trash': n.op === ('trash' satisfies ItemOp),
    'agent-tree-row--moved': n.op === ('move' satisfies ItemOp) && props.side === 'after',
    'agent-tree-row--moving': n.op === ('move' satisfies ItemOp) && props.side === 'before',
    'agent-tree-row--restored': n.op === ('restore' satisfies ItemOp),
    'agent-tree-row--version': n.op === ('restore_version' satisfies ItemOp) && props.side === 'after',
    'agent-tree-row--off':
      n.item !== undefined &&
      (props.selection !== null ? !props.selection.has(n.item) : props.approved ? !props.approved.has(n.item) : false)
  }
]

// leftOut: a decided partial approval did not keep this node's item
const leftOut = (n: TreeNode) =>
  props.selection === null && !!props.approved && n.item !== undefined && !props.approved.has(n.item)

const tagOf = (n: TreeNode): { text: string; tone: string } | null => {
  if (!n.item) return null
  switch (n.op) {
    case 'mkdir' satisfies ItemOp:
      return { text: $gettext('New folder'), tone: 'info' }
    case 'trash' satisfies ItemOp:
      return { text: $gettext('To the trash'), tone: 'danger' }
    case 'move' satisfies ItemOp:
      return props.side === 'after'
        ? { text: $gettext('Moved here'), tone: 'success' }
        : { text: $gettext('Moves away'), tone: 'neutral' }
    case 'restore' satisfies ItemOp:
      return { text: $gettext('Restored from the trash'), tone: 'success' }
    case 'restore_version' satisfies ItemOp:
      return props.side === 'after'
        ? { text: $gettext('Earlier version restored'), tone: 'info' }
        : { text: $gettext('Replaced by an earlier version'), tone: 'neutral' }
  }
  return null
}

const movedFrom = (n: TreeNode) =>
  props.side === 'after' && n.op === ('move' satisfies ItemOp) && n.item ? props.movedFromOf(n.item) : undefined
const fromTitle = (p: string) => interpolate($gettext('Moved from %{path}'), { path: visibleText(p).text }, true)

const toggleOpen = (n: TreeNode) => {
  if (n.children.length === 0) return
  const next = new Set(expanded.value)
  if (next.has(n.path)) next.delete(n.path)
  else next.add(n.path)
  expanded.value = next
  // the active row may have been hidden
  if (!rows.value.some((r) => r.node.path === activePath.value)) activePath.value = n.path
}

// checkClick: a click on a checkbox ticks or unticks the row and makes it
// the active one (the row's own click handler does not see it).
const checkClick = (n: TreeNode) => {
  activePath.value = n.path
  toggleSelected(n)
}

// nameClick: a click on a folder's name opens or closes it (the row
// itself becomes active); on an item's name it ticks or unticks the item.
// A folder is ticked with its checkbox or Space.
const nameClick = (n: TreeNode) => {
  if (n.kind === 'folder') toggleOpen(n)
  else toggleSelected(n)
}

const toggleSelected = (n: TreeNode) => {
  const s = checkOf(n)
  if (s === 'none') return
  emit('toggle', n.itemIds, s !== 'on')
}

const focusRow = async (path: string) => {
  activePath.value = path
  await nextTick()
  const el = [...(list.value?.querySelectorAll<HTMLElement>('[role="treeitem"]') ?? [])].find((e) => e.dataset.path === path)
  el?.focus()
}

const onKey = (e: KeyboardEvent) => {
  const rs = rows.value
  const i = rs.findIndex((r) => r.node.path === activePath.value)
  if (i < 0) return
  const r = rs[i]
  const open = expanded.value.has(r.node.path)
  switch (e.key) {
    case 'ArrowDown':
      if (i + 1 < rs.length) void focusRow(rs[i + 1].node.path)
      break
    case 'ArrowUp':
      if (i > 0) void focusRow(rs[i - 1].node.path)
      break
    case 'Home':
      void focusRow(rs[0].node.path)
      break
    case 'End':
      void focusRow(rs[rs.length - 1].node.path)
      break
    case 'ArrowRight':
      if (r.node.children.length === 0) return
      if (!open) toggleOpen(r.node)
      else void focusRow(r.node.children[0].path)
      break
    case 'ArrowLeft':
      if (r.node.children.length > 0 && open) toggleOpen(r.node)
      else if (r.parent !== null) void focusRow(r.parent)
      break
    case 'Enter':
      if (r.node.children.length === 0) return
      toggleOpen(r.node)
      break
    case ' ':
    case 'Spacebar':
      toggleSelected(r.node)
      break
    default:
      return
  }
  e.preventDefault()
}
</script>
