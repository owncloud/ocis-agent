<template>
  <div class="agent-reorg">
    <div v-if="isUndo" class="agent-reorg-head">
      <h4 class="agent-reorg-title" v-text="$gettext('Undo the changes of an earlier task')" />
      <router-link
        v-if="preview.job"
        class="agent-reorg-undone"
        :to="{ name: `${APPID}-tasks-job`, params: { id: preview.job } }"
        v-text="$gettext('Open the undone task')"
      />
    </div>
    <div class="agent-reorg-bar">
      <p class="agent-reorg-counts" v-text="countsText" />
      <div v-if="!preview.treesOmitted" class="agent-reorg-views" role="group" :aria-label="$gettext('Show as')">
        <oc-button
          appearance="raw"
          size="small"
          :class="['agent-reorg-view', { 'agent-reorg-view--on': view === 'tree' }]"
          :aria-pressed="view === 'tree' ? 'true' : 'false'"
          @click="view = 'tree'"
          v-text="$gettext('Trees')"
        />
        <oc-button
          appearance="raw"
          size="small"
          :class="['agent-reorg-view', { 'agent-reorg-view--on': view === 'list' }]"
          :aria-pressed="view === 'list' ? 'true' : 'false'"
          @click="view = 'list'"
          v-text="$gettext('List')"
        />
      </div>
    </div>
    <p
      v-if="selection && decisions.selectionReset(approval)"
      class="agent-reorg-reset agent-notice agent-notice--warning"
      role="status"
      v-text="$gettext('The proposal changed, so every item is ticked again. Check your choice.')"
    />
    <div v-if="selection" class="agent-reorg-select">
      <span class="agent-reorg-count" v-text="tickedText" />
      <oc-button
        v-if="selection.size < itemCount"
        appearance="raw"
        size="small"
        class="agent-reorg-all"
        @click="tickAll"
        v-text="$gettext('Tick all')"
      />
      <oc-button
        v-if="selection.size > 0"
        appearance="raw"
        size="small"
        class="agent-reorg-all"
        @click="untickAll"
        v-text="$gettext('Untick all')"
      />
      <span
        class="agent-reorg-hint"
        v-text="
          isUndo
            ? $gettext('Untick what you do not want. Unticking a restored folder also unticks everything that goes back into it.')
            : $gettext('Untick what you do not want. Unticking a new folder also unticks everything that goes into it.')
        "
      />
    </div>

    <p
      v-if="preview.treesOmitted"
      class="agent-reorg-omitted"
      v-text="$gettext('This undo is too large to draw as trees; its changes are listed in order.')"
    />
    <div v-if="view === 'tree' && !preview.treesOmitted" class="agent-reorg-trees">
      <section class="agent-reorg-side agent-reorg-before">
        <h4 class="agent-label" aria-hidden="true" v-text="$gettext('Before')" />
        <ReorgTree
          :root="before"
          side="before"
          :label="$gettext('Before')"
          :selection="selection"
          :approved="approved"
          :proposal="proposal"
          :moved-from-of="movedFromOf"
          @toggle="toggle"
        />
      </section>
      <section class="agent-reorg-side agent-reorg-after">
        <h4 class="agent-label" aria-hidden="true" v-text="$gettext('After')" />
        <ReorgTree
          :root="after"
          side="after"
          :label="$gettext('After')"
          :selection="selection"
          :approved="approved"
          :proposal="proposal"
          :moved-from-of="movedFromOf"
          @toggle="toggle"
        />
      </section>
    </div>

    <ol v-else class="agent-reorg-list" :aria-label="$gettext('Changes in order')">
      <li v-for="it in preview.items" :key="it.id" :class="{ 'agent-reorg-list--off': isOff(it.id) }">
        <label v-if="selection && argIds.has(it.id)" class="agent-reorg-item">
          <input type="checkbox" :checked="selection.has(it.id)" @change="onCheck(it.id, $event)" />
          <ItemLine :op="it.op" :path="it.path" :from="it.from" :to="it.to" />
        </label>
        <span v-else class="agent-reorg-item">
          <ItemLine :op="it.op" :path="it.path" :from="it.from" :to="it.to" /><span
            v-if="leftOut(it.id)"
            class="agent-sr-only"
            v-text="' ' + $gettext('(not approved)')"
          />
        </span>
      </li>
    </ol>

    <section v-if="preview.cannotUndo.length > 0" class="agent-reorg-cannot agent-notice agent-notice--warning">
      <h4 v-text="interpolate($gettext('Cannot be undone (%{count})'), { count: preview.cannotUndoTotal }, true)" />
      <p
        v-text="
          isUndo
            ? $gettext('These changes are not part of the undo and stay as they are.')
            : $gettext('These items are not part of the proposal and stay as they are.')
        "
      />
      <ul>
        <li v-for="(c, i) in preview.cannotUndo" :key="i">
          <ItemLine :op="c.op ?? ''" :path="c.path" :from="c.from" :to="c.to" />{{ ' — ' }}<TextBlock
            :text="c.reason"
            wrap="normal"
          />
        </li>
      </ul>
      <p
        v-if="preview.cannotUndoTotal > preview.cannotUndo.length"
        class="agent-reorg-cannot-more"
        v-text="
          interpolate($gettext('… and %{count} more'), { count: preview.cannotUndoTotal - preview.cannotUndo.length }, true)
        "
      />
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import ReorgTree from './ReorgTree.vue'
import ItemLine from './ItemLine.vue'
import { useDecisions } from './decisions'
import {
  allItemIds,
  buildTree,
  countOps,
  dependencies,
  parseReorgPreview,
  setItems,
  UNDO_ACTION,
  type ReorgItem,
  type ReorgPreview
} from './reorg'
import { countsLine } from './reorgText'
import { isUndoCall, itemCounts } from './decisions'
import { APPID } from '../../appid'
import type { Approval } from '../../api/types'

// ReorgReview shows a proposal with items (files.reorganize, files.undo)
// as before and after trees side by side (stacked on narrow screens), or
// as the flat list in order, drawn from the preview alone. With editable
// (a pending approval that can be decided) every item and folder can be
// ticked; the choice lives in the shared decisions, so Approve sends only
// the ticked items. Items an undo cannot restore (preview.cannot_undo) are
// listed apart and never ticked. An undo says so and links to the undone
// task (preview.job).
const props = defineProps<{ approval: Approval; editable: boolean }>()
const { $gettext, $ngettext, interpolate } = useGettext()
const decisions = useDecisions()

const EMPTY: ReorgPreview = {
  action: '',
  job: '',
  base: '/',
  items: [],
  before: [],
  after: [],
  cannotUndo: [],
  cannotUndoTotal: 0,
  treesOmitted: false
}
const preview = computed(() => parseReorgPreview(props.approval.preview) ?? EMPTY)
// isUndo: an undo proposal, by its tool or the preview's action
const isUndo = computed(() => isUndoCall(props.approval) || preview.value.action === UNDO_ACTION)
// argIds: the item ids of the arguments (what the server runs and
// subsets); tree nodes and list entries of other ids get no checkbox
const argIds = computed(() => {
  const args = props.approval.args as { items?: unknown } | null
  return new Set(allItemIds(args && typeof args === 'object' ? args.items : undefined))
})
const before = computed(() => buildTree(preview.value.before, preview.value.base, argIds.value))
const after = computed(() => buildTree(preview.value.after, preview.value.base, argIds.value))
// deps: what goes into which new folder, from the arguments (what the
// server subsets), never from the preview
const deps = computed(() => {
  const args = props.approval.args as { items?: unknown } | null
  const list = args && typeof args === 'object' && Array.isArray(args.items) ? (args.items as unknown[]) : []
  const items: ReorgItem[] = []
  for (const x of list) {
    if (x === null || typeof x !== 'object') continue
    const it = x as Record<string, unknown>
    if (typeof it.id !== 'string' || typeof it.op !== 'string') continue
    const str = (v: unknown) => (typeof v === 'string' ? v : undefined)
    items.push({ id: it.id, op: it.op, path: str(it.path), from: str(it.from), to: str(it.to), kind: 'file' })
  }
  return dependencies(items)
})
const fromById = computed(() => new Map(preview.value.items.map((it) => [it.id, it.from])))
const movedFromOf = (id: string) => fromById.value.get(id)

const view = ref<'tree' | 'list'>('tree')
const proposal = computed(() => `${props.approval.id}\u0000${props.approval.args_hash}`)

// approved: the items a decided partial approval kept (approved_args)
const approved = computed(() => {
  const sub = props.approval.approved_args
  if (props.editable || sub === null || typeof sub !== 'object') return null
  return new Set(allItemIds((sub as { items?: unknown }).items))
})
const isOff = (id: string) =>
  selection.value ? !selection.value.has(id) : approved.value ? !approved.value.has(id) : false
const leftOut = (id: string) => !selection.value && !!approved.value && !approved.value.has(id)

const selection = computed(() =>
  props.editable && decisions.selectable(props.approval) ? decisions.selection(props.approval) : null
)
const itemCount = computed(() => argIds.value.size)

const toggle = (ids: string[], on: boolean) => {
  if (!selection.value) return
  decisions.select(props.approval, setItems(selection.value, ids, on, deps.value))
}
const onCheck = (id: string, e: Event) => toggle([id], (e.target as HTMLInputElement).checked)
const tickAll = () => toggle([...argIds.value], true)
const untickAll = () => toggle([...argIds.value], false)

// countsText counts the items of the arguments (what runs), else those of
// the preview
const countsText = computed(() => {
  const c = itemCounts(props.approval) ?? countOps(preview.value.items)
  return countsLine(c, $ngettext, interpolate, isUndo.value)
})

const tickedText = computed(() =>
  interpolate(
    $ngettext('%{n} of %{total} item ticked', '%{n} of %{total} items ticked', itemCount.value),
    { n: selection.value?.size ?? 0, total: itemCount.value },
    true
  )
)
</script>
