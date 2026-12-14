<template>
  <article
    :class="[
      'agent-card',
      'agent-surface',
      {
        'agent-card-danger': danger,
        'agent-card-ended': ended,
        'agent-card--compact': compactView,
        'agent-card--focused': highlighted === shown.id
      }
    ]"
    :data-approval-id="shown.id"
    tabindex="-1"
    @focusout="onFocusOut"
  >
    <p v-if="warning" class="agent-card-warning agent-notice agent-notice--danger">
      <oc-icon name="alert" size="small" />
      <strong v-text="warning" />
    </p>
    <header class="agent-card-head">
      <code class="agent-card-tool agent-mono"><TextBlock :text="shown.tool" /></code>
      <RiskBadge :risk="shown.risk" />
      <span v-if="expiry" class="agent-card-expiry" v-text="expiry" />
      <span v-if="decidedAt" class="agent-card-decided" v-text="decidedAt" />
    </header>
    <p v-if="stateLabel" class="agent-card-state" v-text="stateLabel" />
    <div v-if="shown.needs_verification" class="agent-card-verify">
      <p
        v-text="
          $gettext(
            'The agent could not confirm whether this action ran. Please check your files to see whether it happened, using the exact arguments below.'
          )
        "
      />
      <oc-button
        appearance="outline"
        size="small"
        :disabled="decisions.busy(shown.id)"
        :aria-label="ariaLabel($gettext('I checked the outcome of %{tool}'))"
        @click="decisions.acknowledge(shown)"
        v-text="$gettext('I checked')"
      />
    </div>
    <p v-if="targets.length > 0" class="agent-card-summary">
      <span class="agent-label" v-text="$ngettext('Target:', 'Targets:', targets.length)" />
      <span v-for="(t, i) in targets" :key="i" class="agent-card-target agent-mono" v-text="quote(t)" />
    </p>
    <div v-if="compactReorg" class="agent-card-reorg-compact">
      <p class="agent-card-reorg-counts" v-text="compactCountsText" />
      <p v-if="compactCounts && compactSelectable && !reviewFirst" class="agent-card-reorg-ticked" v-text="tickedSummary" />
      <p
        v-if="reviewFirst"
        class="agent-card-needs-review agent-notice agent-notice--warning"
        v-text="$gettext('This proposal moves items to the trash. Review it in full before approving it.')"
      />
      <p
        v-if="compactSelectable && decisions.selectionReset(shown)"
        class="agent-reorg-reset agent-notice agent-notice--warning"
        role="status"
        v-text="$gettext('The proposal changed, so every item is ticked again. Check your choice.')"
      />
      <router-link
        class="agent-card-review"
        :to="{ name: `${APPID}-approvals`, query: { approval: shown.id } }"
        v-text="$gettext('Review…')"
      />
    </div>
    <div v-else-if="compactView" class="agent-card-body agent-card-body--compact">
      <div class="agent-card-args">
        <span class="agent-label" v-text="$gettext('Exact arguments')" />
        <JsonBlock :value="shown.args" max-height="12rem" />
        <p
          v-if="lossy"
          class="agent-card-lossy"
          v-text="
            $gettext(
              'Some numbers in these arguments are too large to be shown exactly here; the agent would use the exact values.'
            )
          "
        />
      </div>
      <details class="agent-card-preview-disclosure">
        <summary v-text="$gettext('What will happen')" />
        <JsonBlock :value="shown.preview" max-height="12rem" />
      </details>
    </div>
    <LazyDetails
      v-else-if="collapsible && reorg"
      class="agent-card-disclosure"
      :summary="$gettext('Exact arguments and preview')"
    >
      <ReorgBody :approval="shown" :editable="false" :lossy="lossy" />
    </LazyDetails>
    <details v-else-if="collapsible" class="agent-card-disclosure">
      <summary v-text="$gettext('Exact arguments and preview')" />
      <div class="agent-card-body">
        <div class="agent-card-args">
          <span class="agent-label" v-text="$gettext('Exact arguments')" />
          <JsonBlock :value="shown.args" />
          <p
            v-if="lossy"
            class="agent-card-lossy"
            v-text="
              $gettext(
                'Some numbers in these arguments are too large to be shown exactly here; the agent would use the exact values.'
              )
            "
          />
        </div>
        <div class="agent-card-preview">
          <span class="agent-label" v-text="pending ? $gettext('What will happen') : $gettext('What was requested')" />
          <JsonBlock :value="shown.preview" />
        </div>
      </div>
    </details>
    <ReorgBody v-else-if="reorg" :approval="shown" :editable="pending && !ended" :lossy="lossy" />
    <div v-else class="agent-card-body">
      <div class="agent-card-args">
        <span class="agent-label" v-text="$gettext('Exact arguments')" />
        <JsonBlock :value="shown.args" />
        <p
          v-if="lossy"
          class="agent-card-lossy"
          v-text="
            $gettext(
              'Some numbers in these arguments are too large to be shown exactly here; the agent would use the exact values.'
            )
          "
        />
      </div>
      <div class="agent-card-preview">
        <span class="agent-label" v-text="pending ? $gettext('What will happen') : $gettext('What was requested')" />
        <JsonBlock :value="shown.preview" />
      </div>
    </div>
    <div v-if="shown.rationale" class="agent-card-rationale">
      <span class="agent-label" v-text="$gettext('Agent\'s explanation (unverified)')" />
      <TextBlock :text="shown.rationale" :max-lines="compactView ? 3 : undefined" />
    </div>
    <p v-if="partialText" class="agent-card-partial" v-text="partialText" />
    <OutcomeBlock v-if="shown.outcome" :outcome="shown.outcome" />
    <template v-if="pending">
      <p
        v-if="ended"
        class="agent-card-ended-note agent-notice agent-notice--warning"
        v-text="$gettext('The job ended; this can no longer be approved')"
      />
      <p
        v-if="!canApprove && !compactReorg"
        class="agent-card-unreadable agent-notice agent-notice--warning"
        v-text="$gettext('The changes of this proposal cannot be read, so it can only be rejected.')"
      />
      <p
        v-if="nothingTicked"
        class="agent-card-nothing agent-notice agent-notice--warning"
        v-text="$gettext('Nothing is ticked. Tick at least one item, or reject the proposal.')"
      />
      <div class="agent-card-actions">
        <template v-if="rejectFirst">
          <oc-button
            appearance="outline"
            :disabled="disabled"
            :aria-label="ariaLabel($gettext('Reject %{tool}'))"
            @click="decide('reject')"
            v-text="$gettext('Reject')"
          />
          <oc-button
            v-if="canApprove && !reviewFirst"
            appearance="filled"
            variation="danger"
            :disabled="disabled || nothingTicked"
            :aria-label="ariaLabel($gettext('Approve %{tool}'))"
            @click="decide('approve')"
            v-text="approveLabel"
          />
        </template>
        <template v-else>
          <oc-button
            v-if="canApprove && !reviewFirst"
            appearance="filled"
            :variation="danger ? 'danger' : 'primary'"
            :disabled="disabled || nothingTicked"
            :aria-label="ariaLabel($gettext('Approve %{tool}'))"
            @click="decide('approve')"
            v-text="approveLabel"
          />
          <oc-button
            appearance="outline"
            :disabled="disabled"
            :aria-label="ariaLabel($gettext('Reject %{tool}'))"
            @click="decide('reject')"
            v-text="$gettext('Reject')"
          />
        </template>
      </div>
    </template>
  </article>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import JsonBlock from '../../components/JsonBlock.vue'
import RiskBadge from '../../components/RiskBadge.vue'
import OutcomeBlock from './OutcomeBlock.vue'
import ReorgBody from './ReorgBody.vue'
import LazyDetails from '../../components/LazyDetails.vue'
import { allItemIds } from './reorg'
import { countsLine } from './reorgText'
import { APPID } from '../../appid'
import { usePlatform } from '../../platform'
import { useAgentStore } from '../../stores/agent'
import { formatDuration, formatTime } from '../../util/format'
import { visibleText } from '../../util/visibleText'
import { quote, targetsOf } from './targets'
import { isItemsCall, isUndoCall, itemCounts, needsConfirm, useDecisions } from './decisions'
import { useApprovalFocus } from './focus'
import type { Approval, ApprovalState, Decision, Risk } from '../../api/types'

// ApprovalCard shows one approval: exactly what will execute (the stored
// arguments, always in full), the server's preview, and the model's
// explanation clearly marked as unverified. Every API string is text.
// compact (the inline form in the chat and the task view) keeps the exact
// arguments in view and folds only the preview; the safe button comes first
// for a dangerous action; nothing is focused automatically, so a stray key
// press never decides anything. decided follows an accepted decision,
// attempted every finished attempt.
const props = defineProps<{ approval: Approval; compact?: boolean }>()
const emit = defineEmits<{ decided: [Decision]; attempted: [] }>()
const store = useAgentStore()
// shown is the approval as an acknowledgement returned it, if there was one
const shown = computed(() => store.viewOf(props.approval))
const { $gettext, $ngettext, interpolate } = useGettext()
const platform = usePlatform()
const decisions = useDecisions()
// highlighted: the approval a link opened; this card stops highlighting
// itself once the focus leaves it
const highlighted = useApprovalFocus()
const onFocusOut = (e: FocusEvent) => {
  if (highlighted.value !== shown.value.id) return
  const to = e.relatedTarget
  if (to instanceof Node && (e.currentTarget as HTMLElement).contains(to)) return
  highlighted.value = null
}

const pending = computed(() => shown.value.state === ('pending' satisfies ApprovalState))
const ended = computed(() => shown.value.job_ended)
// targets: for a proposal with items, none while it is pending (the
// review shows what is ticked) and those of the approved items of a
// partial approval
const targets = computed(() => {
  const a = shown.value
  if ((reorg.value || compactReorg.value) && pending.value) return []
  if (reorg.value && a.approved_args !== null && typeof a.approved_args === 'object') return targetsOf(undefined, a.approved_args)
  return targetsOf(a.preview, a.args)
})
// Only decided history folds the arguments away; a pending approval and one
// that needs verification always show them without a click.
const collapsible = computed(() => !pending.value && !shown.value.needs_verification)
const compactView = computed(() => props.compact === true && pending.value && !shown.value.needs_verification)
const rejectFirst = computed(() => compactView.value && needsConfirm(shown.value.risk))
const danger = computed(() => needsConfirm(shown.value.risk))
const disabled = computed(() => ended.value || decisions.busy(shown.value.id))

const warning = computed(() => {
  switch (shown.value.risk) {
    case 'write' satisfies Risk:
    case 'read' satisfies Risk:
      return ''
    case 'destructive' satisfies Risk:
      return $gettext('This action is irreversible')
    case 'outward' satisfies Risk:
      return $gettext('This action is visible to other people')
  }
  return $gettext('The risk of this action is unknown')
})

// compactReorg: a proposal with items in the compact form (chat reply,
// task view, sidebar): only its counts, the ticked summary and a link to
// review it in full; no approval when its items cannot be read.
const compactReorg = computed(() => compactView.value && isItemsCall(shown.value))
// reviewFirst: the compact form offers no Approve for a proposal that
// moves items to the trash; it is approved from the full review only
const reviewFirst = computed(() => compactReorg.value && decisions.needsReview(shown.value))
const compactCounts = computed(() => (compactReorg.value ? itemCounts(shown.value) : null))
const compactCountsText = computed(() =>
  compactCounts.value
    ? countsLine(compactCounts.value, $ngettext, interpolate, isUndoCall(shown.value))
    : $gettext('The changes could not be read. Review them in full.')
)
// compactSelectable: its items can be ticked (not for an ended job's)
const compactSelectable = computed(() => compactReorg.value && decisions.selectable(shown.value))
const tickedCount = computed(() => (compactSelectable.value ? decisions.selection(shown.value).size : 0))
const tickedSummary = computed(() => {
  const total = compactCounts.value?.total ?? 0
  const n = tickedCount.value
  return n === total
    ? interpolate($ngettext('%{total} item ticked', 'All %{total} items ticked', total), { total }, true)
    : interpolate($ngettext('%{n} of %{total} item ticked', '%{n} of %{total} items ticked', total), { n, total }, true)
})
// canApprove: a call with items whose items cannot be read is only
// rejected, in every form of the card
const canApprove = computed(() => decisions.approvable(shown.value))
const approveLabel = computed(() => {
  if (!compactReorg.value) return $gettext('Approve')
  if (!compactSelectable.value) return $gettext('Approve all')
  const n = tickedCount.value
  return n === compactCounts.value?.total
    ? $gettext('Approve all')
    : interpolate($ngettext('Approve %{n} ticked', 'Approve %{n} ticked', n), { n }, true)
})

// reorg: the preview is a proposal of items with before/after trees
// (files.reorganize, files.undo), shown as trees whose items can be ticked.
const reorg = computed(() => decisions.drawable(shown.value))
const nothingTicked = computed(
  () => pending.value && decisions.selectable(shown.value) && decisions.selection(shown.value).size === 0
)
const itemsOf = (v: unknown) => allItemIds(v && typeof v === 'object' ? (v as { items?: unknown }).items : undefined)
// partialText: a partial approval names how many items it kept.
const partialText = computed(() => {
  const sub = shown.value.approved_args
  if (sub === null || sub === undefined) return ''
  const total = itemsOf(shown.value.args).length
  const n = itemsOf(sub).length
  return interpolate($ngettext('%{n} of %{total} item approved', '%{n} of %{total} items approved', total), { n, total }, true)
})

const decide = async (d: Decision) => {
  if (await decisions.decide(shown.value, d)) emit('decided', d)
  emit('attempted')
}

const ariaLabel = (msgid: string) => interpolate(msgid, { tool: visibleText(shown.value.tool).text }, true)

const now = ref(platform.now())
const tick = setInterval(() => (now.value = platform.now()), 30_000)
onBeforeUnmount(() => clearInterval(tick))

const expiry = computed(() => {
  if (!pending.value || ended.value || !shown.value.expires_at) return ''
  const t = Date.parse(shown.value.expires_at)
  if (Number.isNaN(t)) return ''
  const left = t - now.value
  if (left <= 0) return $gettext('expired')
  return interpolate($gettext('expires in %{duration}'), { duration: formatDuration(left) }, true)
})

// stateLabel names the state of a decided approval that has no outcome
// yet (approved, executing).
const stateLabel = computed(() => {
  const a = shown.value
  if (pending.value || a.outcome) return ''
  switch (a.state) {
    case 'approved' satisfies ApprovalState:
      return $gettext('Approved, waiting to run')
    case 'executing' satisfies ApprovalState:
      return $gettext('Running')
  }
  return interpolate($gettext('State: %{state}'), { state: visibleText(String(a.state)).text }, true)
})

// lossy: the arguments hold an integer that JSON parsing may have rounded,
// so the display can differ from the stored value.
const hasUnsafeNumber = (v: unknown, depth = 0): boolean => {
  if (depth > 64) return false
  if (typeof v === 'number') return Number.isInteger(v) && !Number.isSafeInteger(v)
  if (Array.isArray(v)) return v.some((x) => hasUnsafeNumber(x, depth + 1))
  if (v !== null && typeof v === 'object') return Object.values(v).some((x) => hasUnsafeNumber(x, depth + 1))
  return false
}
const lossy = computed(() => hasUnsafeNumber(shown.value.args))

const decidedAt = computed(() => {
  const at = shown.value.executed_at ?? shown.value.decided_at
  if (pending.value || !at) return ''
  return interpolate($gettext('decided %{time}'), { time: formatTime(at) }, true)
})
</script>

<style>
.agent-card-danger {
  border-color: var(--oc-color-swatch-danger-default);
  border-width: 2px;
}
.agent-card-ended {
  opacity: 0.7;
}
.agent-card-warning.agent-notice {
  align-items: center;
}
.agent-card-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--agent-space-2);
}
.agent-card-tool {
  font-weight: 600;
  font-size: var(--agent-font-m);
}
.agent-card-expiry,
.agent-card-decided {
  color: var(--oc-color-text-muted);
  font-size: var(--agent-font-xs);
}
.agent-card-head > .agent-card-expiry,
.agent-card-head > .agent-card-decided {
  margin-left: auto;
}
.agent-card-state {
  margin: 0;
  color: var(--oc-color-text-muted);
}
.agent-card-summary {
  margin: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--agent-space-1) var(--agent-space-2);
  min-width: 0;
}
.agent-card-summary .agent-label {
  margin: 0;
}
.agent-card-target {
  font-size: var(--agent-font-s);
  overflow-wrap: anywhere;
  min-width: 0;
}
.agent-card-body {
  display: grid;
  gap: var(--agent-space-3);
  grid-template-columns: minmax(0, 1fr);
  min-width: 0;
}
.agent-card-args,
.agent-card-preview {
  min-width: 0;
}
@container agent (min-width: 1000px) {
  .agent-card-body:not(.agent-card-body--wide) {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
.agent-card--focused {
  outline: 2px solid var(--oc-color-swatch-primary-default);
  outline-offset: 2px;
  box-shadow: 0 0 0 6px color-mix(in srgb, var(--oc-color-swatch-primary-default) 18%, transparent);
}
.agent-card[data-approval-id]:focus-visible {
  outline: 2px solid var(--oc-color-swatch-primary-default);
  outline-offset: 2px;
}
.agent-card-partial {
  margin: 0;
  font-weight: 600;
}
.agent-card-raw-preview > summary {
  cursor: pointer;
  color: var(--oc-color-text-muted);
  font-size: var(--agent-font-s);
  margin: var(--agent-space-2) 0 var(--agent-space-1);
}
.agent-card-disclosure > summary {
  cursor: pointer;
  color: var(--oc-color-text-muted);
  font-size: var(--agent-font-s);
  margin-bottom: var(--agent-space-2);
}
.agent-card-rationale {
  border-left: 3px solid var(--oc-color-border);
  padding-left: var(--agent-space-3);
  color: var(--oc-color-text-muted);
}
.agent-card-actions {
  display: flex;
  gap: var(--agent-space-2);
  border-top: var(--agent-line);
  padding-top: var(--agent-space-3);
}
.agent-card-verify {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--agent-space-2);
}
.agent-card-verify p {
  margin: 0;
}
.agent-card--compact {
  padding: var(--agent-space-3);
  gap: var(--agent-space-2);
  background: var(--oc-color-background-default);
}
.agent-card--compact .agent-card-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--agent-space-2);
}
.agent-card-body--compact {
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-2);
}
.agent-card-preview-disclosure > summary {
  cursor: pointer;
  color: var(--oc-color-text-muted);
  font-size: var(--agent-font-s);
  margin-bottom: var(--agent-space-1);
}
@container agent (max-width: 699px) {
  .agent-card--compact .agent-card-actions > * {
    flex: 1 1 8rem;
  }
}
</style>
