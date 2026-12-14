import { defineStore } from 'pinia'
import { ref, shallowRef } from 'vue'
import { useAgentStore, type SessionHandle, type StoreEvent } from './agent'
import { ApiError, describeError, isAbortError } from '../api/errors'
import { coalesce } from '../util/coalesce'
import { byId, listOf, mergeHead } from '../util/lists'
import type { Approval, ApprovalState, Job, JobDetail, JobState, Step, TriggerKind } from '../api/types'

// Page sizes (the server caps job pages at 200, approval pages at 100).
export const JOB_PAGE = 50
export const JOB_APPROVALS_LIMIT = 20
export const JOB_RESULTS_LIMIT = 100
export const JOB_RESULTS_MAX_PAGES = 10
// A failed read of the outcomes waits this long before the next try,
// doubling up to RESULTS_RETRY_MAX_MS.
export const RESULTS_RETRY_MS = 5_000
export const RESULTS_RETRY_MAX_MS = 60_000

// The list filters: every job state the API filters by (one per request),
// after '' for all of them.
export const JOB_FILTERS: readonly string[] = [
  '',
  'queued' satisfies JobState,
  'running' satisfies JobState,
  'waiting_approval' satisfies JobState,
  'succeeded' satisfies JobState,
  'failed' satisfies JobState,
  'cancelled' satisfies JobState
]

// The states in which a job can still change and be cancelled.
const LIVE_STATES: readonly string[] = [
  'queued' satisfies JobState,
  'running' satisfies JobState,
  'waiting_approval' satisfies JobState
]

export const isLiveState = (state: string | undefined): boolean => state !== undefined && LIVE_STATES.includes(state)

export interface DetailApprovals {
  items: Approval[]
  more: boolean // more pending approvals than were read
  error: string | null
}

const isJob = (v: unknown): v is Job =>
  typeof v === 'object' && v !== null && typeof (v as { id?: unknown }).id === 'string'

// useJobsStore holds the tasks screen's data: the job list (newest first,
// one state filter) and the open job with its steps and pending
// approvals. It refreshes on the agent store's events only while attached
// (the tasks screen is mounted), and only what was read before.
export const useJobsStore = defineStore('ocis-agent-jobs', () => {
  const agent = useAgentStore()

  const jobs = shallowRef<Job[]>([])
  const cursor = ref<string | null>(null)
  const filter = ref('')
  const loading = ref(false)
  const loaded = ref(false)
  const error = ref<string | null>(null)
  const moreLoading = ref(false)

  const detailId = ref<string | null>(null)
  const detail = shallowRef<JobDetail | null>(null)
  const detailLoading = ref(false)
  const detailLoaded = ref(false)
  const detailError = ref<string | null>(null)
  const detailMissing = ref(false)
  const detailApprovals = shallowRef<DetailApprovals | null>(null)
  // detailResults: the open job's decided approvals whose outcome lists
  // item records (files.reorganize), read only when it has action steps
  // and again only when those change; null when there are none.
  const detailResults = shallowRef<Approval[] | null>(null)
  // detailResultsCapped: the last read stopped at JOB_RESULTS_MAX_PAGES, so
  // more outcomes may exist than are shown
  const detailResultsCapped = ref(false)
  let resultsKey = ''
  // after a failed read the next one waits until resultsRetryAt
  let resultsRetryAt = 0
  let resultsBackoff = RESULTS_RETRY_MS
  // resultsGen grows whenever the outcomes may have changed (an activity
  // change, a new job): an answer of an older read is dropped
  let resultsGen = 0
  // resultsMutable: the last read saw an approval of the job whose state can
  // still change (pending, approved, executing, or an uncertain outcome not
  // yet acknowledged), so an activity change may concern it
  let resultsMutable = false

  const cancelling = ref(false)
  const actionError = ref<string | null>(null)
  // undoing: an undo request is being confirmed or sent; undoStarted: the
  // undo job the last request of the open job started (shown with a link)
  const undoing = ref(false)
  const undoStarted = shallowRef<{ of: string; job: Job } | null>(null)

  let bound: SessionHandle | null = null
  let listGen = 0 // grows on reset and filter change: older list answers are dropped
  let detailGen = 0 // grows on reset and every open
  let listed = false // the list was asked for: events refresh it
  let moreGen = 0 // grows when a refresh replaced the list: older pages read meanwhile are dropped

  const session = (): SessionHandle | null => {
    const s = agent.session()
    if (s !== bound) {
      if (bound !== null) reset()
      bound = s
    }
    return s
  }

  // syncSession drops the data of an earlier session (call it before
  // relying on what the store holds, such as the open job).
  const syncSession = (): void => {
    session()
  }

  const describe = (s: SessionHandle, e: unknown) => describeError(e, s.gettext)

  const params = (c?: string) => ({
    limit: JOB_PAGE,
    ...(filter.value !== '' ? { state: filter.value } : {}),
    ...(c !== undefined ? { cursor: c } : {})
  })

  // --- the list

  const listRefresh = coalesce(async () => {
    const s = session()
    if (!s) return
    listed = true
    const g = listGen
    loading.value = true
    try {
      const v = await s.client.listJobs(params(), s.signal)
      if (g !== listGen) return
      const r = mergeHead(jobs.value, listOf<Job>(v, 'jobs'), cursor.value)
      if (r.replaced) {
        moreGen++
        moreInflight = null
        moreLoading.value = false
      }
      jobs.value = r.items
      cursor.value = r.cursor
      error.value = null
      loaded.value = true
    } catch (e) {
      if (g !== listGen || isAbortError(e)) return
      error.value = describe(s, e)
      agent.reportError(e)
    } finally {
      if (g === listGen) loading.value = false
    }
  })

  // refresh reads the first page (merged with the pages already read).
  const refresh = (): Promise<void> => listRefresh()

  let moreInflight: Promise<void> | null = null
  const loadMore = (): Promise<void> => {
    if (moreInflight) return moreInflight
    const s = session()
    const c = cursor.value
    if (!s || c === null) return Promise.resolve()
    const g = listGen
    const mg = moreGen
    moreLoading.value = true
    const p = (async () => {
      try {
        const v = await s.client.listJobs(params(c), s.signal)
        if (g !== listGen || mg !== moreGen) return
        const page = listOf<Job>(v, 'jobs')
        const seen = byId(jobs.value)
        jobs.value = [...jobs.value, ...page.items.filter((j) => !seen.has(j.id))]
        cursor.value = page.next
        error.value = null
      } catch (e) {
        if (g !== listGen || mg !== moreGen || isAbortError(e)) return
        error.value = describe(s, e)
      } finally {
        if (g === listGen && mg === moreGen) {
          moreLoading.value = false
          moreInflight = null
        }
      }
    })()
    moreInflight = p
    return p
  }

  const clearList = () => {
    listGen++
    listRefresh.clear()
    moreInflight = null
    jobs.value = []
    cursor.value = null
    loading.value = false
    loaded.value = false
    moreLoading.value = false
    error.value = null
  }

  // setFilter shows only the jobs in one state ('' for all); a value the
  // API does not know is ignored.
  const setFilter = async (state: string): Promise<void> => {
    if (!JOB_FILTERS.includes(state)) return
    if (!session()) return
    clearList()
    filter.value = state
    await listRefresh()
  }

  const replaceJob = (j: Job) => {
    jobs.value = jobs.value.map((x) => (x.id === j.id ? j : x))
    if (detail.value?.id === j.id) detail.value = { ...detail.value, ...j }
  }

  const dropJob = (id: string) => {
    jobs.value = jobs.value.filter((x) => x.id !== id)
  }

  // --- the open job

  const clearDetail = () => {
    detail.value = null
    detailLoading.value = false
    detailLoaded.value = false
    detailError.value = null
    detailMissing.value = false
    detailApprovals.value = null
    detailResults.value = null
    detailResultsCapped.value = false
    resultsKey = ''
    resultsMutable = false
    resultsRetryAt = 0
    resultsBackoff = RESULTS_RETRY_MS
    actionError.value = null
    undoStarted.value = null
  }

  const loadApprovals = async (s: SessionHandle, g: number, jobId: string) => {
    try {
      const v = await s.client.listApprovals({ jobId, limit: JOB_APPROVALS_LIMIT }, s.signal)
      if (g !== detailGen) return
      const page = listOf<Approval>(v, 'approvals')
      detailApprovals.value = { items: page.items, more: page.next !== null, error: null }
    } catch (e) {
      if (g !== detailGen || isAbortError(e)) return
      const prev = detailApprovals.value
      detailApprovals.value = { items: prev?.items ?? [], more: prev?.more ?? false, error: describe(s, e) }
    }
  }

  const CHANGING: readonly string[] = [
    'pending' satisfies ApprovalState,
    'approved' satisfies ApprovalState,
    'executing' satisfies ApprovalState
  ]
  const canChange = (a: Approval) => CHANGING.includes(a.state) || (a.needs_verification && a.acknowledged_at === null)

  const hasItems = (a: Approval) =>
    a.state !== ('pending' satisfies ApprovalState) && Array.isArray(a.outcome?.items) && a.outcome.items.length > 0

  const loadResults = async (s: SessionHandle, g: number, jobId: string, steps: Step[]) => {
    const key = steps
      .filter((st) => typeof st.approval_id === 'string' && st.approval_id !== '')
      .map((st) => `${st.n}:${st.approval_id}:${st.status}`)
      .join(',')
    if (key === '') {
      detailResults.value = null
      detailResultsCapped.value = false
      resultsKey = ''
      return
    }
    if (key === resultsKey || s.platform.now() < resultsRetryAt) return
    const rg = ++resultsGen
    try {
      // pages may be short (the response budget), so follow the cursor, up to
      // JOB_RESULTS_MAX_PAGES; a failed read keeps no key and is tried again
      // on the next refresh
      const list: Approval[] = []
      let mutable = false
      let capped = true
      let cursor: string | undefined
      for (let i = 0; i < JOB_RESULTS_MAX_PAGES; i++) {
        const v = await s.client.listApprovals({ jobId, state: 'all', limit: JOB_RESULTS_LIMIT, cursor }, s.signal)
        if (g !== detailGen || rg !== resultsGen) return
        const page = listOf<Approval>(v, 'approvals')
        const own = page.items.filter((a) => a.job_id === jobId)
        if (own.some(canChange)) mutable = true
        list.push(...own.filter(hasItems))
        if (page.next === null) {
          capped = false
          break
        }
        cursor = page.next
      }
      detailResults.value = list.length > 0 ? list : null
      detailResultsCapped.value = capped
      resultsMutable = mutable
      resultsRetryAt = 0
      resultsBackoff = RESULTS_RETRY_MS
      // also after a capped read, which is not repeated on every refresh (an
      // activity change reads it again)
      resultsKey = key
    } catch (e) {
      // the outcomes are an extra: a failed read keeps what was shown and is
      // tried again on a refresh after a short backoff
      if (g !== detailGen || rg !== resultsGen || isAbortError(e)) return
      resultsRetryAt = s.platform.now() + resultsBackoff
      resultsBackoff = Math.min(resultsBackoff * 2, RESULTS_RETRY_MAX_MS)
    }
  }

  const detailRefresh = coalesce(async () => {
    const s = session()
    const id = detailId.value
    if (!s || id === null) return
    const g = detailGen
    detailLoading.value = true
    let live = false
    try {
      const d = await s.client.getJob(id, s.signal)
      if (g !== detailGen) return
      if (!isJob(d)) throw new ApiError(502, 'internal')
      detail.value = { ...d, steps: Array.isArray(d.steps) ? d.steps : [] }
      detailError.value = null
      detailMissing.value = false
      detailLoaded.value = true
      live = isLiveState(d.state)
      const { steps: _steps, answer: _answer, ...job } = d
      if (jobs.value.some((x) => x.id === id)) jobs.value = jobs.value.map((x) => (x.id === id ? job : x))
    } catch (e) {
      if (g !== detailGen || isAbortError(e)) return
      if (e instanceof ApiError && e.status === 404) {
        detail.value = null
        detailMissing.value = true
        detailError.value = null
        detailApprovals.value = null
        detailResults.value = null
        detailResultsCapped.value = false
        resultsKey = ''
        dropJob(id)
      } else {
        detailError.value = describe(s, e)
        agent.reportError(e)
      }
      return
    } finally {
      if (g === detailGen) detailLoading.value = false
    }
    if (!live) detailApprovals.value = null
    await Promise.all([live ? loadApprovals(s, g, id) : undefined, loadResults(s, g, id, detail.value?.steps ?? [])])
  })

  // refreshDetail reads the open job again (and the pending approvals of a
  // live one).
  const refreshDetail = (): Promise<void> => detailRefresh()

  // openJob shows the job with this id; answers for the one shown before
  // are dropped.
  const openJob = async (id: string): Promise<void> => {
    if (!session()) return
    detailGen++
    detailRefresh.clear()
    clearDetail()
    detailId.value = id
    await detailRefresh()
  }

  const closeJob = () => {
    detailGen++
    detailRefresh.clear()
    clearDetail()
    detailId.value = null
  }

  // --- cancel

  // cancel cancels a live job after the user confirmed it. A job that ended
  // or vanished meanwhile is read again and the reason shown.
  const cancel = async (id: string): Promise<boolean> => {
    const s = session()
    if (!s || cancelling.value) return false
    cancelling.value = true
    actionError.value = null
    try {
      const ok = await s.platform.confirm({
        title: s.gettext('Cancel this task?'),
        message: s.gettext(
          'The agent stops working on it. Actions that wait for your approval are not carried out. An action that is already running is not interrupted.'
        ),
        confirmText: s.gettext('Cancel task'),
        danger: true
      })
      if (!ok || bound !== s) return false
      try {
        const j = await s.client.cancelJob(id, s.signal)
        if (bound !== s) return false
        if (isJob(j)) replaceJob(j)
      } catch (e) {
        if (bound !== s || isAbortError(e)) return false
        if (e instanceof ApiError && e.status === 404) {
          actionError.value = s.gettext('This task no longer exists.')
          dropJob(id)
          if (detailId.value === id) {
            detail.value = null
            detailApprovals.value = null
            detailMissing.value = true
          }
        } else if (e instanceof ApiError && e.status === 409) {
          actionError.value = s.gettext('This task has already ended, so it cannot be cancelled.')
          await Promise.all([detailId.value === id ? detailRefresh() : undefined, listed ? listRefresh() : undefined])
        } else {
          actionError.value = describe(s, e)
        }
        return false
      }
      // its approvals can no longer be decided
      void agent.refreshApprovals()
      void agent.refreshStatus()
      // under a state filter the job may no longer belong to the list
      await Promise.all([
        detailId.value === id ? detailRefresh() : undefined,
        listed && filter.value !== '' ? listRefresh() : undefined
      ])
      return true
    } finally {
      if (bound === s) cancelling.value = false
    }
  }

  // --- undo

  // undo asks for an undo of an ended job's file changes after the user
  // confirmed it: the server queues an undo job, which proposes the undo
  // for approval. A refusal is a fixed text, and the job is read again (its
  // undo state may have changed). Resolves true when an undo was queued.
  const undo = async (id: string): Promise<boolean> => {
    const s = session()
    if (!s || undoing.value) return false
    undoing.value = true
    actionError.value = null
    undoStarted.value = null
    try {
      const ok = await s.platform.confirm({
        title: s.gettext('Undo the changes of this task?'),
        message: s.gettext(
          'The agent prepares an undo of the file changes this task made and asks for your approval before it changes anything. Changes it cannot undo safely are listed and left as they are.'
        ),
        confirmText: s.gettext('Undo changes')
      })
      if (!ok || bound !== s) return false
      let j: unknown
      try {
        j = await s.client.undoJob(id, s.signal)
        if (bound !== s) return false
      } catch (e) {
        if (bound !== s || isAbortError(e)) return false
        if (e instanceof ApiError && e.status === 404) {
          actionError.value = s.gettext('This task no longer exists.')
          dropJob(id)
          if (detailId.value === id) {
            detail.value = null
            detailApprovals.value = null
            detailMissing.value = true
          }
          return false
        }
        const text = describe(s, e)
        actionError.value =
          e instanceof ApiError && e.code === 'rate_limited' && e.retryAfter !== undefined
            ? text + ' ' + s.gettext('Try again in %{seconds} seconds.').replace('%{seconds}', String(e.retryAfter))
            : text
        if (e instanceof ApiError && e.status === 409 && detailId.value === id) await detailRefresh()
        return false
      }
      if (isJob(j) && detailId.value === id) undoStarted.value = { of: id, job: j }
      await Promise.all([detailId.value === id ? detailRefresh() : undefined, listed ? listRefresh() : undefined])
      return true
    } finally {
      if (bound === s) undoing.value = false
    }
  }

  // --- live updates

  const isRunningChat = (j: Job | null) =>
    j !== null && j.state === ('running' satisfies JobState) && j.trigger_kind === ('chat' satisfies TriggerKind)

  const onEvent = async (e: StoreEvent) => {
    if (e.type === 'reset') {
      reset()
      return
    }
    const s = session()
    if (!s) return
    const work: Promise<void>[] = []
    let rereadJob = false
    if (e.type === 'refresh') {
      if (listed) work.push(listRefresh())
      rereadJob = detailId.value !== null
    } else if (e.kinds.includes('jobs')) {
      if (listed) work.push(listRefresh())
      // an ended job does not change any more (a missing or unread one may)
      rereadJob = detailId.value !== null && (detail.value === null || isLiveState(detail.value.state))
    } else if (e.kinds.includes('messages') && detailId.value !== null && isRunningChat(detail.value)) {
      // a running chat job's partial answer moves only the messages mark
      rereadJob = true
    }
    // an approval's state or outcome may change without a new step (settled,
    // acknowledged): an activity change reads the outcomes again, once (a
    // reread of the job reads them too)
    const rereadResults =
      e.type === 'changed' &&
      e.kinds.includes('activity') &&
      detailId.value !== null &&
      (resultsMutable || isLiveState(detail.value?.state))
    if (rereadResults) {
      resultsKey = ''
      resultsGen++
    }
    if (rereadJob) work.push(detailRefresh())
    else if (rereadResults) work.push(resultsRefresh())
    await Promise.all(work)
  }

  // resultsRefresh rereads the outcomes alone; a burst of changes shares
  // one read in flight and at most one after it (coalesce)
  const resultsRefresh = coalesce(async () => {
    const s = session()
    const id = detailId.value
    const d = detail.value
    if (!s || id === null || d === null || d.id !== id) return
    await loadResults(s, detailGen, id, d.steps)
  })

  // attach subscribes to the agent store's events while the tasks screen
  // is shown; it returns the function that detaches again.
  const attach = (): (() => void) => {
    session()
    return agent.subscribe(onEvent)
  }

  const reset = () => {
    clearList()
    filter.value = ''
    listed = false
    detailGen++
    detailRefresh.clear()
    clearDetail()
    detailId.value = null
    cancelling.value = false
    undoing.value = false
    bound = agent.session()
  }

  return {
    jobs,
    cursor,
    filter,
    loading,
    loaded,
    error,
    moreLoading,
    detailId,
    detail,
    detailLoading,
    detailLoaded,
    detailError,
    detailMissing,
    detailApprovals,
    detailResults,
    detailResultsCapped,
    cancelling,
    actionError,
    undoing,
    undoStarted,
    attach,
    syncSession,
    refresh,
    loadMore,
    setFilter,
    openJob,
    closeJob,
    refreshDetail,
    cancel,
    undo,
    reset
  }
})
