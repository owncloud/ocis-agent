<template>
  <div class="agent-card-body agent-card-body--wide">
    <div class="agent-card-args">
      <span class="agent-label" v-text="argsLabel" />
      <JsonBlock :value="argsShown" max-height="12rem" />
      <p
        v-if="lossy"
        class="agent-card-lossy"
        v-text="
          $gettext(
            'Some numbers in these arguments are too large to be shown exactly here; the agent would use the exact values.'
          )
        "
      />
      <LazyDetails v-if="argsShown !== approval.args" class="agent-card-whole" :summary="wholeLabel">
        <JsonBlock :value="approval.args" max-height="12rem" />
      </LazyDetails>
    </div>
    <div class="agent-card-preview">
      <span class="agent-label" v-text="pending ? $gettext('What will happen') : $gettext('What was requested')" />
      <ReorgReview :approval="approval" :editable="editable" />
      <LazyDetails class="agent-card-raw-preview" :summary="$gettext('Preview as data')">
        <JsonBlock :value="approval.preview" />
      </LazyDetails>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import JsonBlock from '../../components/JsonBlock.vue'
import LazyDetails from '../../components/LazyDetails.vue'
import ReorgReview from './ReorgReview.vue'
import { useDecisions } from './decisions'
import { allItemIds, itemsPayload } from './reorg'
import type { Approval, ApprovalState } from '../../api/types'

// ReorgBody is the full body of a proposal with items: the exact arguments
// of what runs (the ticked subset while some items are unticked, the
// approved subset of a decided partial approval), the whole proposal
// folded beside them, and the before/after review with the raw preview.
const props = defineProps<{ approval: Approval; editable: boolean; lossy: boolean }>()
const { $gettext, $ngettext, interpolate } = useGettext()
const decisions = useDecisions()

const pending = computed(() => props.approval.state === ('pending' satisfies ApprovalState))
const argItems = computed(() => {
  const args = props.approval.args as { items?: unknown } | null
  return args && typeof args === 'object' && Array.isArray(args.items) ? (args.items as unknown[]) : []
})

// ticked: the ids that would run, when only part of the items (or none)
// is ticked
const ticked = computed(() => {
  if (!props.editable || !decisions.selectable(props.approval)) return null
  const items = itemsPayload(allItemIds(argItems.value), decisions.selection(props.approval))
  return items ? new Set(items) : null
})
const approvedSubset = computed(() => {
  const sub = props.approval.approved_args
  return !pending.value && sub !== null && typeof sub === 'object' ? sub : null
})

const argsShown = computed<unknown>(() => {
  if (ticked.value) {
    const keep = ticked.value
    return {
      ...(props.approval.args as Record<string, unknown>),
      items: argItems.value.filter((it) => keep.has(String((it as { id?: unknown }).id)))
    }
  }
  return approvedSubset.value ?? props.approval.args
})
const argsLabel = computed(() =>
  ticked.value?.size === 0
    ? $gettext('Exact arguments (nothing is ticked, nothing runs)')
    : ticked.value
    ? $gettext('Exact arguments (only the ticked items run)')
    : approvedSubset.value
      ? $gettext('Exact arguments of the approved items')
      : $gettext('Exact arguments')
)
const wholeLabel = computed(() =>
  interpolate(
    $ngettext('The whole proposal (%{n} item)', 'The whole proposal (%{n} items)', argItems.value.length),
    { n: argItems.value.length },
    true
  )
)
</script>
