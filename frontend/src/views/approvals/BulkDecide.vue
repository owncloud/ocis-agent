<template>
  <div v-if="live.length > 1" class="agent-group-bulk">
    <oc-button
      appearance="outline"
      size="small"
      :disabled="bulkDisabled || nothingTicked || toApprove.length === 0"
      :aria-label="bulkAria('approve')"
      @click="run('approve')"
      v-text="bulkLabel($gettext('Approve all %{count}'), 'approve')"
    />
    <oc-button
      appearance="outline"
      size="small"
      :disabled="bulkDisabled"
      :aria-label="bulkAria('reject')"
      @click="run('reject')"
      v-text="bulkLabel($gettext('Reject all %{count}'), 'reject')"
    />
    <span
      v-if="nothingTicked"
      class="agent-group-nothing agent-notice agent-notice--warning"
      v-text="$gettext('A proposal in this task has nothing ticked. Tick at least one of its items, or reject it.')"
    />
    <span
      v-if="reviewCount > 0"
      class="agent-group-review"
      v-text="$gettext('A proposal that moves items to the trash is left out of approving all; review it in full to approve it.')"
    />
    <span
      v-if="unreadableCount > 0"
      class="agent-group-unreadable"
      v-text="$gettext('A proposal whose changes cannot be read is left out of approving all; it can only be rejected.')"
    />
    <span
      v-if="tooMany"
      class="agent-group-limit"
      v-text="
        interpolate(
          $gettext('More than %{max} actions cannot be decided together; decide them one by one.'),
          { max: MAX_BULK }
        )
      "
    />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import { MAX_BULK, useDecisions } from './decisions'
import { shortId } from '../../util/format'
import { visibleText } from '../../util/visibleText'
import { quote } from './targets'
import type { Approval, Decision } from '../../api/types'

// BulkDecide approves or rejects all the given pending approvals of one job
// at once (through the shared decisions, with their confirmation). goal is
// the job's goal (untrusted), used only in the buttons' accessible names.
// compact: the inline form (chat reply, task view), which shows no trees,
// so a proposal that needs the full review is left out of approving all.
const props = defineProps<{ live: Approval[]; goal?: string | null; compact?: boolean }>()
const emit = defineEmits<{ decided: [Decision, Approval[]]; attempted: [] }>()
const { $gettext, interpolate } = useGettext()
const decisions = useDecisions()

const tooMany = computed(() => props.live.length > MAX_BULK)
// nothingTicked: a proposal with items among them has no ticked item, so
// approving all of them is not possible (rejecting is)
const nothingTicked = computed(() =>
  toApprove.value.some((a) => decisions.selectable(a) && decisions.selection(a).size === 0)
)
// toApprove leaves out a call with items whose items cannot be read (it can
// only be rejected) and, in the compact form, one that needs the full
// review; rejecting all still takes them
const needsReview = (a: Approval) => props.compact === true && decisions.needsReview(a)
const unreadableCount = computed(() => props.live.filter((a) => !decisions.approvable(a)).length)
const reviewCount = computed(() => props.live.filter((a) => decisions.approvable(a) && needsReview(a)).length)
const toApprove = computed(() => props.live.filter((a) => decisions.approvable(a) && !needsReview(a)))
const listOf = (d: Decision) => (d === 'approve' ? toApprove.value : props.live)
const bulkDisabled = computed(() => tooMany.value || props.live.some((a) => decisions.busy(a.id)))

const bulkLabel = (msgid: string, d: Decision) => interpolate(msgid, { count: listOf(d).length }, true)

const run = async (d: Decision) => {
  const sent = listOf(d)
  if (await decisions.decideAll(sent, d)) emit('decided', d, sent)
  emit('attempted')
}

// GOAL_LABEL_CHARS caps the goal in the bulk buttons' labels.
const GOAL_LABEL_CHARS = 80

// bulkAria names the task, so the bulk buttons of different groups differ.
const bulkAria = (d: Decision) => {
  const count = listOf(d).length
  if (props.goal) {
    const chars = Array.from(props.goal)
    const task = quote(chars.length > GOAL_LABEL_CHARS ? chars.slice(0, GOAL_LABEL_CHARS).join('') + '…' : props.goal)
    const msgid =
      d === 'approve'
        ? $gettext('Approve all %{count} actions of the task %{task}')
        : $gettext('Reject all %{count} actions of the task %{task}')
    return interpolate(msgid, { count, task }, true)
  }
  const jobId = props.live[0]?.job_id ?? ''
  const msgid =
    d === 'approve'
      ? $gettext('Approve all %{count} actions of task %{id}')
      : $gettext('Reject all %{count} actions of task %{id}')
  return interpolate(msgid, { count, id: visibleText(shortId(jobId)).text }, true)
}
</script>

<style>
.agent-group-bulk {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: var(--agent-space-2);
}
@container agent (max-width: 699px) {
  .agent-group-bulk {
    justify-content: flex-start;
  }
}
</style>
