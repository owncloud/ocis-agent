<template>
  <div :class="['agent-outcome', 'agent-notice', `agent-notice--${tone}`, `agent-outcome-${known ? outcome.state : 'other'}`]">
    <p class="agent-outcome-head">
      <oc-icon :name="icon" size="small" />
      <strong class="agent-outcome-state" v-text="label" />
    </p>
    <p v-if="outcome.reason" class="agent-outcome-reason"><TextBlock :text="outcome.reason" /></p>
    <div v-if="outcome.summary" class="agent-outcome-summary">
      <span class="agent-label" v-text="$gettext('Result reported by the tool')" />
      <TextBlock :text="outcome.summary" />
    </div>
    <div v-if="outcome.diff" class="agent-outcome-diff">
      <span class="agent-label" v-text="$gettext('Changes')" />
      <TextBlock :text="outcome.diff" mono :max-lines="20" />
    </div>
    <div v-if="records.length > 0" class="agent-outcome-items">
      <span class="agent-label" v-text="$gettext('Items')" />
      <p class="agent-outcome-counts" v-text="countsText" />
      <ul v-if="open.length > 0" class="agent-outcome-open">
        <li v-for="r in open" :key="r.id" :class="['agent-outcome-item', `agent-outcome-item--${statusClass(r)}`]">
          <span :class="['agent-chip', `agent-chip--${toneOf(r)}`]">
            <span v-if="statusLabel(r)" v-text="statusLabel(r)" />
            <TextBlock v-else :text="r.status" wrap="normal" />
          </span>{{ ' ' }}<ItemLine :op="r.op" :path="r.path" :from="r.from" :to="r.to" /><template v-if="noteOf(r)">{{ ' — ' }}<TextBlock :text="noteOf(r)" wrap="normal" /></template>
        </li>
      </ul>
      <LazyDetails
        v-if="done.length > 0"
        class="agent-outcome-donelist"
        :summary="interpolate($gettext('Done (%{count})'), { count: done.length }, true)"
      >
        <ul>
          <li v-for="r in done" :key="r.id" class="agent-outcome-item agent-outcome-item--done">
            <span class="agent-chip agent-chip--success" v-text="$gettext('Done')" />{{ ' ' }}<ItemLine :op="r.op" :path="r.path" :from="r.from" :to="r.to" /><template v-if="noteOf(r)">{{ ' — ' }}<TextBlock :text="noteOf(r)" wrap="normal" /></template>
          </li>
        </ul>
      </LazyDetails>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import ItemLine from './ItemLine.vue'
import LazyDetails from '../../components/LazyDetails.vue'
import { visibleText } from '../../util/visibleText'
import { stoppedLine } from './reorgText'
import type { ItemRecord, ItemStatus, Outcome } from '../../api/types'

// OutcomeBlock shows how a decided approval ended. The summary and the
// diff are tool output (file data): text only. A call with items
// (files.reorganize) lists its item records: counts per status, the items
// that did not simply happen in view, the done ones folded. Paths are
// untrusted; a status or op the UI does not know is shown raw, and a record
// found already in its target state (observed) says so.
const props = defineProps<{ outcome: Outcome }>()
const { $gettext, $ngettext, interpolate } = useGettext()

const STATES: Record<string, { icon: string; label: () => string }> = {
  done: { icon: 'checkbox-circle', label: () => $gettext('Done') },
  failed: { icon: 'close-circle', label: () => $gettext('Failed') },
  unknown: { icon: 'question', label: () => $gettext('Outcome unknown') },
  rejected: { icon: 'forbid', label: () => $gettext('Rejected') },
  expired: { icon: 'time', label: () => $gettext('Expired') }
}

type Rec = ItemRecord & { observed?: unknown }
// records keeps the well-formed records (string id, op and status; paths
// and reason strings or absent), the first of a repeated id only.
const optStr = (v: unknown) => v === undefined || typeof v === 'string'
const wellFormed = (r: unknown): r is Rec => {
  if (typeof r !== 'object' || r === null) return false
  const x = r as Record<string, unknown>
  return (
    typeof x.id === 'string' &&
    typeof x.op === 'string' &&
    typeof x.status === 'string' &&
    optStr(x.path) &&
    optStr(x.from) &&
    optStr(x.to) &&
    optStr(x.reason)
  )
}
const records = computed<Rec[]>(() => {
  if (!Array.isArray(props.outcome.items)) return []
  const seen = new Set<string>()
  const out: Rec[] = []
  for (const r of props.outcome.items as unknown[]) {
    if (!wellFormed(r) || seen.has(r.id)) continue
    seen.add(r.id)
    out.push(r)
  }
  return out
})
const isDone = (r: Rec) => r.status === ('done' satisfies ItemStatus)
const done = computed(() => records.value.filter(isDone))
const open = computed(() => records.value.filter((r) => !isDone(r)))

const ITEM_STATES: Record<string, { tone: string; label: () => string; count: (n: number) => string }> = {
  done: { tone: 'success', label: () => $gettext('Done'), count: (n) => interpolate($gettext('%{n} done'), { n }, true) },
  skipped: { tone: 'warning', label: () => $gettext('Skipped'), count: (n) => interpolate($gettext('%{n} skipped'), { n }, true) },
  failed: { tone: 'danger', label: () => $gettext('Failed'), count: (n) => interpolate($gettext('%{n} failed'), { n }, true) },
  unknown: { tone: 'danger', label: () => $gettext('Unknown'), count: (n) => interpolate($gettext('%{n} unknown'), { n }, true) }
}
const knownStatus = (r: Rec) => typeof r.status === 'string' && Object.hasOwn(ITEM_STATES, r.status)
const statusLabel = (r: Rec) => (knownStatus(r) ? ITEM_STATES[r.status].label() : '')
const statusClass = (r: Rec) => (knownStatus(r) ? r.status : 'other')
const toneOf = (r: Rec) => (knownStatus(r) ? ITEM_STATES[r.status].tone : 'neutral')
// noteOf: the record's fixed reason and, for an observed record (found in
// its target state, not performed by this call), that it was found so
const noteOf = (r: Rec) =>
  [typeof r.reason === 'string' ? r.reason : '', r.observed === true ? $gettext('found already so') : '']
    .filter((x) => x !== '')
    .join(' — ')
const countsText = computed(() => {
  const parts: string[] = []
  for (const [k, v] of Object.entries(ITEM_STATES)) {
    const n = records.value.filter((r) => r.status === k).length
    if (n > 0) parts.push(v.count(n))
  }
  const other = records.value.filter((r) => !knownStatus(r)).length
  if (other > 0) parts.push(interpolate($gettext('%{n} other'), { n: other }, true))
  return parts.join(', ')
})

const known = computed(() => Object.hasOwn(STATES, props.outcome.state))
const TONES: Record<string, string> = { done: 'success', rejected: 'info', expired: 'info' }
// stopped: done, but stopped between its items: a warning, not a success
const stopped = computed(() => stoppedLine(props.outcome, $ngettext, interpolate))
const tone = computed(() =>
  stopped.value ? 'warning' : known.value ? (TONES[props.outcome.state] ?? 'danger') : 'danger'
)
const icon = computed(() => (known.value ? STATES[props.outcome.state].icon : 'question'))
const label = computed(() =>
  stopped.value
    ? stopped.value
    : known.value
    ? STATES[props.outcome.state].label()
    : interpolate($gettext('Unknown outcome (%{state})'), { state: visibleText(String(props.outcome.state)).text }, true)
)
</script>

<style>
.agent-outcome {
  flex-direction: column;
  align-items: stretch;
  gap: var(--agent-space-1);
}
.agent-outcome-head {
  display: flex;
  align-items: center;
  gap: var(--agent-space-1);
  margin: 0;
}
.agent-outcome-head .oc-icon svg {
  fill: var(--agent-tone);
}
.agent-outcome p {
  margin: 0;
}
.agent-outcome-items ul {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-1);
}
.agent-outcome-donelist > summary {
  cursor: pointer;
  color: var(--oc-color-text-muted);
  font-size: var(--agent-font-s);
  margin: var(--agent-space-1) 0;
}
</style>
