<template>
  <section ref="page" class="agent-approvals agent-page">
    <header class="agent-page-head agent-page-head--sticky">
      <div class="agent-page-titles">
        <h1 class="agent-page-title" v-text="title" />
      </div>
    </header>
    <div class="agent-page-body">
      <section
        v-if="approval && (focusExtra || focusNotice)"
        class="agent-approvals-focus"
        :aria-label="$gettext('The approval you opened')"
        @focusin="extraHasFocus = true"
        @focusout="extraHasFocus = false"
      >
        <p v-if="focusNotice" class="agent-notice agent-notice--warning" v-text="focusNotice" />
        <ApprovalCard v-else-if="focusExtra" :approval="focusExtra" @decided="rereadFocus" />
      </section>

      <section v-if="verify.length > 0" class="agent-verify" aria-labelledby="agent-verify-h">
        <h2 id="agent-verify-h" class="agent-section-title" v-text="$gettext('Outcome unknown — please verify')" />
        <p
          v-text="
            $gettext(
              'The agent may or may not have carried out these actions: the outcome was not recorded. Check your files to see whether each one happened. The agent never repeats them on its own.'
            )
          "
        />
        <ApprovalCard v-for="a in verify" :key="a.id" :approval="a" />
      </section>

      <section class="agent-pending" aria-labelledby="agent-pending-h">
        <h2 id="agent-pending-h" class="agent-section-title" v-text="$gettext('Waiting for your decision')" />
        <p v-if="job" class="agent-approvals-filter agent-notice agent-notice--info">
          <span v-text="$gettext('Showing the approvals of one task.')" />
          <router-link :to="{ name: `${APPID}-approvals` }" v-text="$gettext('Show all approvals')" />
        </p>
        <ErrorState
          v-if="store.errors.approvals && (!hasData || !store.serviceDown)"
          class="agent-approvals-error"
          :title="store.errors.approvals"
          :icon="store.serviceDown ? 'wifi-off' : 'error-warning'"
          :compact="hasData"
          :busy="store.loading.approvals"
          @retry="retryInbox"
        />
        <ErrorState
          v-if="job && jobError && !(store.errors.approvals && !hasData) && (jobList === null || !store.serviceDown)"
          class="agent-approvals-job-error"
          :title="jobError"
          :icon="store.serviceDown ? 'wifi-off' : 'error-warning'"
          :compact="jobList !== null"
          :busy="jobLoading"
          @retry="retryJob"
        />
        <LoadingState v-if="!shownLoaded" variant="cards" :count="2" :label="$gettext('Loading the approvals')" />
        <template v-else>
          <EmptyState
            v-if="groups.length === 0 && !store.errors.approvals && !(job && (jobError || !jobComplete))"
            class="agent-approvals-empty"
            icon="checkbox-circle"
            :title="
              job
                ? $gettext('Nothing of this task needs your approval')
                : verify.length > 0
                  ? $gettext('No other actions are waiting for your decision')
                  : $gettext('Nothing needs your approval')
            "
          />
          <JobGroup
            v-for="g in groups"
            :key="g.jobId"
            :job-id="g.jobId"
            :items="g.items"
            :goal="goals[g.jobId]"
            :trigger="triggers[g.jobId]"
          />
          <p
            v-if="job ? !jobComplete : !store.approvals.complete"
            class="agent-approvals-more agent-notice agent-notice--info"
            v-text="$gettext('More approvals are waiting than are shown here. Decide these to see the rest.')"
          />
        </template>
      </section>

      <section class="agent-history" aria-labelledby="agent-history-toggle">
        <h2 class="agent-history-head agent-section-title">
          <oc-button
            id="agent-history-toggle"
            appearance="raw"
            class="agent-history-toggle"
            :aria-expanded="historyOpen ? 'true' : 'false'"
            aria-controls="agent-history-body"
            @click="toggleHistory"
          >
            <oc-icon :name="historyOpen ? 'arrow-down-s' : 'arrow-right-s'" size="small" />
            <span v-text="$gettext('History')" />
          </oc-button>
        </h2>
        <div v-if="historyOpen" id="agent-history-body">
          <ApprovalCard v-for="a in historyShown" :key="a.id" :approval="a" />
          <p
            v-if="historyDone && !historyCursor && history.length === 0"
            v-text="$gettext('No decided approvals yet')"
          />
          <ErrorState
            v-if="historyError && (history.length === 0 || !store.serviceDown)"
            class="agent-history-error"
            :compact="history.length > 0"
            :title="historyError"
            :busy="historyLoading"
            @retry="loadHistory"
          />
          <LoadingState v-if="historyLoading" variant="spinner" :label="$gettext('Loading the history')" />
          <oc-button
            v-else-if="historyCursor && !historyError"
            appearance="outline"
            @click="loadHistory"
            v-text="$gettext('Load more')"
          />
        </div>
      </section>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useGettext } from 'vue3-gettext'
import { useAgentStore } from '../stores/agent'
import { usePlatform } from '../platform'
import { createClient } from '../api/client'
import { ApiError, describeError, isAbortError } from '../api/errors'
import type { Approval, ApprovalState } from '../api/types'
import EmptyState from '../components/state/EmptyState.vue'
import ErrorState from '../components/state/ErrorState.vue'
import LoadingState from '../components/state/LoadingState.vue'
import ApprovalCard from './approvals/ApprovalCard.vue'
import JobGroup from './approvals/JobGroup.vue'
import { provideDecisions } from './approvals/decisions'
import { provideApprovalFocus } from './approvals/focus'
import { APPID } from '../appid'
import { coalesce } from '../util/coalesce'

// job (the route's ?job=) shows only that job's pending approvals;
// approval (?approval=) scrolls to that approval and focuses it, reading
// it on its own (shown first) when no list holds it.
const props = defineProps<{ job?: string; approval?: string }>()

// HISTORY_PAGE is the page size of the history.
const HISTORY_PAGE = 50
// GOAL_RETRY_MS: a failed goal lookup is tried again on a later change of
// the list, at most this often.
const GOAL_RETRY_MS = 60_000

// The approvals inbox: actions whose outcome must be verified first, then
// the pending approvals grouped by job (newest first), then the decided
// ones (history), loaded only when opened. The pending lists come from the
// store; goals and history are read here and never block the inbox.
const store = useAgentStore()
const platform = usePlatform()
const client = createClient(platform)
const { $gettext, interpolate } = useGettext()
const decisions = provideDecisions()

const abort = new AbortController()
onBeforeUnmount(() => abort.abort())

// The title counts the approvals that can still be decided: the loaded
// ones, or the status's exact count when the list is cut off (never fewer
// than are shown, since the status may be older than the list).
const liveCount = computed(() => {
  const loaded = store.approvals.counts.live
  const exact = store.status?.pending_approvals
  if (store.approvals.complete || typeof exact !== 'number') return loaded
  return Math.max(loaded, exact)
})
const title = computed(() => interpolate($gettext('Approvals (%{count})'), { count: liveCount.value }, true))

// loaded: the pending list has been read (or failed) at least once in
// this session. A reset store (no status) has not loaded anything yet.
const loaded = ref(store.status !== null && !store.loading.approvals)
watch(
  () => [store.status === null, store.loading.approvals] as const,
  ([reset, busy]) => {
    if (reset) loaded.value = false
    else if (!busy) loaded.value = true
  }
)

// With a job filter the job's approvals are read with the API's job_id
// filter (the inbox list may be cut off), again whenever the inbox list
// changes; null until the first read answered.
const JOB_PAGE = 100
const JOB_MAX_PAGES = 10
const jobList = ref<Approval[] | null>(null)
const jobComplete = ref(false)
const jobError = ref<string | null>(null)
const jobLoading = ref(false)
let jobAgain = false

const loadJob = async () => {
  const job = props.job
  if (!job) return
  if (jobLoading.value) {
    jobAgain = true
    return
  }
  jobLoading.value = true
  try {
    const out: Approval[] = []
    let cursor: string | undefined
    let complete = false
    for (let i = 0; i < JOB_MAX_PAGES; i++) {
      const page = await client.listApprovals({ jobId: job, limit: JOB_PAGE, cursor }, abort.signal)
      out.push(...(Array.isArray(page?.approvals) ? page.approvals : []))
      if (typeof page?.next_cursor !== 'string' || page.next_cursor === '') {
        complete = true
        break
      }
      cursor = page.next_cursor
    }
    if (props.job === job) {
      jobList.value = out.filter((a) => a.job_id === job)
      jobComplete.value = complete
      jobError.value = null
    }
  } catch (e) {
    if (!isAbortError(e) && props.job === job) jobError.value = describeError(e, $gettext)
  } finally {
    jobLoading.value = false
  }
  if (jobAgain) {
    jobAgain = false
    void loadJob()
  }
}

watch(
  () => props.job,
  () => {
    jobList.value = null
    jobComplete.value = false
    jobError.value = null
    void loadJob()
  },
  { immediate: true }
)
watch(
  () => store.approvals,
  () => {
    if (props.job) void loadJob()
  }
)

// hasData: the inbox list has been read successfully at least once in this
// session (a failed first read leaves an empty list that is not data).
const hasData = ref(store.status !== null && !store.loading.approvals && !store.errors.approvals)
watch(
  () => [store.status === null, store.loading.approvals, store.errors.approvals] as const,
  ([reset, busy, err]) => {
    if (reset) hasData.value = false
    else if (!busy && !err) hasData.value = true
  }
)

const retryInbox = () => {
  void store.refreshApprovals()
  if (store.serviceDown) void store.retryNow()
}
const retryJob = () => {
  void loadJob()
  if (store.serviceDown) void store.retryNow()
}

const shownLoaded = computed(() => (props.job ? jobList.value !== null || jobError.value !== null : loaded.value))

const groups = computed(() => {
  const byJob = new Map<string, Approval[]>()
  for (const a of props.job ? (jobList.value ?? []) : store.approvals.pending) {
    const list = byJob.get(a.job_id)
    if (list) list.push(a)
    else byJob.set(a.job_id, [a])
  }
  return [...byJob].map(([jobId, items]) => ({ jobId, items }))
})

// goals: a job's goal, null when it could not be read; absent while
// unknown. Each job is looked up once (the API has no lighter view of one
// job than its detail); a failed lookup is tried again on a later change
// of the list, at most once per GOAL_RETRY_MS.
const goals = reactive<Record<string, string | null>>({})
// triggers: a job's trigger kind, read with its goal.
const triggers = reactive<Record<string, string | null>>({})
const asked = new Map<string, number | 'ok'>() // failure time, or 'ok'
watch(
  groups,
  (gs) => {
    for (const { jobId } of gs) {
      const prev = asked.get(jobId)
      if (prev === 'ok' || (prev !== undefined && platform.now() - prev < GOAL_RETRY_MS)) continue
      asked.set(jobId, 'ok')
      client.getJob(jobId, abort.signal).then(
        (j) => {
          goals[jobId] = typeof j?.goal === 'string' && j.goal !== '' ? j.goal : null
          triggers[jobId] = typeof j?.trigger_kind === 'string' && j.trigger_kind !== '' ? j.trigger_kind : null
        },
        () => {
          asked.set(jobId, platform.now())
          if (!(jobId in goals)) goals[jobId] = null
        }
      )
    }
  },
  { immediate: true }
)

// verify: the actions whose outcome the user should check, as the server
// lists them (needs_verification), until the user confirms they checked.
const verify = computed(() => store.approvals.verify)

// --- focusing one approval ---
const page = ref<HTMLElement | null>(null)
const highlighted = provideApprovalFocus()
const focusFetched = ref<Approval | null>(null)
const focusError = ref<string | null>(null)
let focusDone: string | null = null // the id already focused
let focusAsked: string | null = null // the id already read on its own

const listedIds = computed(() => {
  const ids = new Set(verify.value.map((a) => a.id))
  for (const g of groups.value) for (const a of g.items) ids.add(a.id)
  return ids
})
// focusExtra: the approval read on its own, while no list shows it;
// focusNotice: why it could not be read, also only while no list shows it
const focusExtra = computed(() =>
  focusFetched.value && !listedIds.value.has(focusFetched.value.id) ? focusFetched.value : null
)
const focusNotice = computed(() =>
  focusError.value && props.approval && !listedIds.value.has(props.approval) ? focusError.value : null
)

// rereadFocus reads the approval shown on its own again after it was
// decided there, so it shows its new state (and no buttons).
const rereadFocus = async () => {
  const id = focusFetched.value?.id
  if (!id) return
  // the same coalesced read as a change of the store's approvals; its
  // failure keeps what is shown (the decision's own toast said what happened)
  await reloadExtra()
  // the pressed button is gone: the focus goes back to the card
  await focusCard(id)
}

// While the approval read on its own can still change (pending, approved,
// executing, or an uncertain outcome not yet acknowledged), every change
// of the store's approvals (a jobs or activity change, a refresh) reads it
// again, so a decision made elsewhere, an expiry, an ended job or new
// arguments never leave stale buttons. It does not move the focus; an
// overtaken answer is dropped.
const CHANGING: string[] = [
  'pending' satisfies ApprovalState,
  'approved' satisfies ApprovalState,
  'executing' satisfies ApprovalState
]
const canChange = (a: Approval) => CHANGING.includes(a.state) || (a.needs_verification && !a.acknowledged_at)
let extraGen = 0
const reloadExtra = coalesce(async () => {
  const a = focusExtra.value
  if (!a || !canChange(a)) return
  const g = ++extraGen
  try {
    const next = await client.getApproval(a.id, abort.signal)
    if (g !== extraGen || focusFetched.value?.id !== a.id) return
    if (next && typeof next === 'object' && next.id === a.id) focusFetched.value = next
  } catch (e) {
    if (g !== extraGen || isAbortError(e) || focusFetched.value?.id !== a.id) return
    if (e instanceof ApiError && e.code === 'not_found') {
      focusFetched.value = null
      focusError.value = $gettext('This approval no longer exists.')
    }
    // anything else keeps what is shown until the next change
  }
})
// (while it is being decided here the decision's own reread follows)
watch(
  () => store.approvals,
  () => {
    const a = focusExtra.value
    if (a && !decisions.busy(a.id)) void reloadExtra()
  }
)

// cardOf finds the card to focus: the one read on its own first, then the
// lists to verify and to decide (never the history, which leaves it out)
const cardOf = (id: string) => {
  for (const sel of ['.agent-approvals-focus', '.agent-verify', '.agent-pending']) {
    const box = page.value?.querySelector(sel)
    const el = [...(box?.querySelectorAll<HTMLElement>('[data-approval-id]') ?? [])].find((e) => e.dataset.approvalId === id)
    if (el) return el
  }
  return undefined
}

// focusCard focuses the card of this approval once it is rendered, if the
// page still shows that approval.
const focusCard = async (id: string) => {
  await nextTick()
  if (props.approval !== id) return
  cardOf(id)?.focus({ preventScroll: true })
}

// When the card read on its own goes because a list now holds the
// approval, a focus inside it moves to the listed card (never to the body).
let extraHasFocus = false
watch(focusExtra, (now, before) => {
  if (now || !before) return
  const lost = extraHasFocus || document.activeElement === document.body || document.activeElement === null
  extraHasFocus = false
  if (lost) void focusCard(before.id)
})

const focusApproval = async () => {
  const id = props.approval
  if (!id || focusDone === id || !shownLoaded.value) return
  await nextTick()
  if (props.approval !== id) return
  const el = cardOf(id)
  if (el) {
    focusDone = id
    focusError.value = null
    highlighted.value = id
    el.scrollIntoView?.({ block: 'center' })
    el.focus({ preventScroll: true })
    return
  }
  if (focusAsked === id) return
  focusAsked = id
  try {
    const a = await client.getApproval(id, abort.signal)
    if (props.approval !== id) return
    if (!a || typeof a !== 'object' || a.id !== id) throw new ApiError(502, 'internal')
    focusFetched.value = a
    focusError.value = null
    await focusApproval()
  } catch (e) {
    if (isAbortError(e) || props.approval !== id) return
    // only "not found" is final; anything else is read again on the next change
    if (!(e instanceof ApiError && e.code === 'not_found')) focusAsked = null
    focusError.value =
      e instanceof ApiError && e.code === 'not_found' ? $gettext('This approval no longer exists.') : describeError(e, $gettext)
  }
}

// a new approval starts afresh and is focused again; another change of
// the query (the job filter) is not a new approval. Opening the very same
// URL again is no navigation for the host's router, so nothing tells it.
watch(
  () => props.approval,
  () => {
    focusDone = null
    focusAsked = null
    focusFetched.value = null
    focusError.value = null
  }
)
watch([() => props.approval, shownLoaded, listedIds], () => void focusApproval(), { immediate: true })

const historyOpen = ref(false)
const history = ref<Approval[]>([])
// the approval read on its own is shown once, above, not again in the history
const historyShown = computed(() => {
  const id = focusExtra.value?.id
  return id ? history.value.filter((a) => a.id !== id) : history.value
})
const historyCursor = ref<string | null>(null)
const historyLoading = ref(false)
const historyError = ref<string | null>(null)
const historyDone = ref(false)

const loadHistory = async () => {
  if (historyLoading.value) return
  historyLoading.value = true
  historyError.value = null
  try {
    const page = await client.listApprovals(
      { state: 'all', limit: HISTORY_PAGE, cursor: historyCursor.value ?? undefined },
      abort.signal
    )
    const list = Array.isArray(page?.approvals) ? page.approvals : []
    const seen = new Set(history.value.map((a) => a.id))
    const decided = list.filter((a) => a.state !== ('pending' satisfies ApprovalState) && !seen.has(a.id))
    history.value = [...history.value, ...decided]
    historyCursor.value = typeof page?.next_cursor === 'string' ? page.next_cursor : null
    historyDone.value = true
  } catch (e) {
    if (!isAbortError(e)) historyError.value = describeError(e, $gettext)
  } finally {
    historyLoading.value = false
  }
}

const toggleHistory = () => {
  historyOpen.value = !historyOpen.value
  if (historyOpen.value && !historyDone.value) void loadHistory()
}
</script>

<style>
.agent-approvals .agent-page-body {
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-5);
}
.agent-approvals .agent-verify {
  border-color: var(--oc-color-swatch-danger-default);
  border-width: 2px;
  background: color-mix(in srgb, var(--oc-color-swatch-danger-default) 5%, var(--oc-color-background-default));
}
.agent-approvals .agent-card[data-approval-id] {
  scroll-margin-top: 6rem;
}
.agent-approvals-focus {
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-2);
}
.agent-approvals .agent-verify > p {
  margin: 0;
}
.agent-pending,
.agent-history,
#agent-history-body {
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-4);
}
.agent-history-head {
  margin: 0;
}
.agent-history-toggle {
  display: inline-flex;
  align-items: center;
  gap: var(--agent-space-1);
  font: inherit;
  font-weight: 600;
}
.agent-history-toggle .oc-icon svg {
  fill: currentColor;
}
</style>
