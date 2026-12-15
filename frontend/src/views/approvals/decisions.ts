import { inject, provide, reactive, toRaw, type InjectionKey } from 'vue'
import { useGettext } from 'vue3-gettext'
import { usePlatform } from '../../platform'
import { useAgentStore } from '../../stores/agent'
import { ApiError, describeError, isAbortError } from '../../api/errors'
import type { Approval, ApprovalState, Decision, DecisionItem, Risk } from '../../api/types'
import { quote, targetsOf } from './targets'
import { allItemIds, countOps, itemsPayload, parseReorgPreview, reorgCounts, UNDO_TOOL } from './reorg'
import { countsLine } from './reorgText'

// The most approvals one bulk decision may carry (the server's limit).
export const MAX_BULK = 100
// The most items a bulk confirmation lists.
export const MAX_CONFIRM_ITEMS = 10

// inflight holds the ids of the approvals being decided, shared by every
// page and card, so a page mounted again during a decision keeps them
// locked.
const inflight = reactive(new Set<string>())

// selections holds what the user ticked in a proposal with items, by
// approval id, for the args_hash it was made for (a selection made for
// other arguments counts as nothing chosen yet: everything ticked). It is
// shared like inflight, so the inbox, the task view and a bulk decision
// see the same choice.
const selections = reactive(new Map<string, { session: unknown; hash: string; ids: string[]; partial: boolean }>())
// clearSelections forgets every choice (the session ended).
export const clearSelections = () => selections.clear()
// the agent stores whose session end clears the selections
const subscribed = new WeakSet<object>()

// ITEMS_TOOLS are the tools whose calls are made of items (args.items),
// which the server can run in part. A call of one of them is always
// confirmed with its counts and never approved when its items cannot be
// read (reorgCounts), whether or not its preview can be drawn; any other
// tool is a plain call, whatever its arguments or preview hold.
export const ITEMS_TOOLS: readonly string[] = ['files.reorganize', UNDO_TOOL]
export const isItemsCall = (a: Approval) => ITEMS_TOOLS.includes(a.tool)
// isUndoCall: an undo proposal (files.undo), named and counted as an undo
export const isUndoCall = (a: Pick<Approval, 'tool'>) => a.tool === UNDO_TOOL
// itemCounts counts the items of a call with items for its tool (null
// when they cannot be read).
export const itemCounts = (a: Pick<Approval, 'tool' | 'args'>) => reorgCounts(a.args, a.tool)
const argItemsOf = (a: Approval): unknown[] => {
  const args = a.args as { items?: unknown } | null
  return args && typeof args === 'object' && Array.isArray(args.items) ? args.items : []
}
export const approvable = (a: Approval) => !isItemsCall(a) || itemCounts(a) !== null

// drawable: a readable call with items whose preview has both trees and
// draws every item of its arguments (an argument item the preview does not
// show could not be seen or unticked, so such a proposal is shown as data
// and approved only as a whole). (memoised per approval object, which a
// refetch replaces)
const drawCache = new WeakMap<Approval, boolean>()
export const drawable = (a: Approval): boolean => {
  const hit = drawCache.get(a)
  if (hit !== undefined) return hit
  let ok = false
  const p = isItemsCall(a) && approvable(a) ? parseReorgPreview(a.preview) : null
  if (p) {
    const shown = new Set(p.items.map((it) => it.id))
    ok = allItemIds(argItemsOf(a)).every((id) => shown.has(id))
  }
  drawCache.set(a, ok)
  return ok
}

// needsReview: a call with items that moves something to the trash needs
// the full review (the trees) before it is approved: the compact forms
// offer no Approve for it and leave it out of approving all.
export const needsReview = (a: Approval) => isItemsCall(a) && (itemCounts(a)?.trash ?? 0) > 0

// itemIdsOf returns the item ids of a proposal whose items may be ticked
// one by one: a pending, drawable one (the ids of its arguments, what the
// server subsets); else null.
const itemIdsOf = (a: Approval): string[] | null => {
  if (a.state !== ('pending' satisfies ApprovalState) || a.job_ended || !drawable(a)) return null
  return allItemIds(argItemsOf(a))
}

// The server's limits of a request body (backend/internal/api/json.go:
// defaultMaxBody and maxBodyValues): a bulk decision over them is refused
// before it is sent.
export const MAX_BODY_BYTES = 64 << 10
export const MAX_BODY_VALUES = 2048

// countValues counts the JSON values of v as the server does (every
// object, array, string, number, boolean and null; object keys are not
// values).
const countValues = (v: unknown): number => {
  if (Array.isArray(v)) return 1 + v.reduce((n: number, x) => n + countValues(x), 0)
  if (v !== null && typeof v === 'object') return 1 + Object.values(v).reduce((n: number, x) => n + countValues(x), 0)
  return 1
}
const utf8 = new TextEncoder()
const fitsRequest = (body: unknown) =>
  countValues(body) <= MAX_BODY_VALUES && utf8.encode(JSON.stringify(body)).length <= MAX_BODY_BYTES

// Sub is the ticked part of a proposal with items: its argument items and
// how many items the proposal has.
interface Sub {
  items: unknown[]
  total: number
  undo: boolean // of an undo proposal (counted with the undo's ops)
}

// Risks whose approval needs an explicit confirmation. Unknown risks are
// treated like the dangerous ones.
export const needsConfirm = (risk: Approval['risk']): boolean =>
  risk !== ('write' satisfies Risk) && risk !== ('read' satisfies Risk)

export interface Decisions {
  busy(id: string): boolean
  // decide and decideAll resolve true only when the request was sent and
  // the server accepted it; false for a refused, locked, cancelled or
  // failed call.
  decide(a: Approval, d: Decision): Promise<boolean>
  decideAll(list: Approval[], d: Decision): Promise<boolean>
  // acknowledge records that the user checked the outcome of an action
  // that needs verification (no confirmation: it changes no file).
  acknowledge(a: Approval): Promise<void>
  // selectable: the items of this approval can be ticked one by one.
  selectable(a: Approval): boolean
  // approvable: false for a call with items whose items cannot be read
  // (it can only be rejected)
  approvable(a: Approval): boolean
  // drawable: a call with items shown as trees (see drawable)
  drawable(a: Approval): boolean
  // needsReview: approved only from the full review (see needsReview)
  needsReview(a: Approval): boolean
  // selection is the set of ticked item ids (every item until the user
  // changes it); select replaces it. An approval sends only these items.
  selection(a: Approval): Set<string>
  select(a: Approval, ids: Set<string>): void
  // selectionReset: the user had ticked items of this proposal, but its
  // arguments changed since (another args_hash), so every item is ticked
  // again until they tick anew.
  selectionReset(a: Approval): boolean
}

const KEY: InjectionKey<Decisions> = Symbol('ocis-agent-decisions')

// createDecisions sends the user's decisions (and acknowledgements)
// through the store. Every
// decision carries the args_hash of the approval as it was displayed when
// the user clicked; an approval already being decided is never sent again.
// Failures become fixed toasts (the store refetches what is stale).
const createDecisions = (): Decisions => {
  const store = useAgentStore()
  const platform = usePlatform()
  // the end of the session drops every choice (one subscription per store)
  if (!subscribed.has(store)) {
    subscribed.add(store)
    store.subscribe((e) => {
      if (e.type === 'reset') clearSelections()
    })
  }
  const { $gettext, $ngettext, interpolate } = useGettext()

  const riskLabel = (risk: Approval['risk']) => {
    switch (risk) {
      case 'destructive' satisfies Risk:
        return $gettext('Destructive')
      case 'outward' satisfies Risk:
        return $gettext('Outward')
      case 'write' satisfies Risk:
        return $gettext('Write')
      case 'read' satisfies Risk:
        return $gettext('Read')
    }
    return interpolate($gettext('Unknown (%{risk})'), { risk: quote(risk) }, true)
  }

  // the values are already plain text with visible control characters,
  // and the dialog shows text: no HTML escaping
  const line = (msgid: string, ctx: Record<string, string | number>) => interpolate(msgid, ctx, true)

  // describe is one line (the dialog collapses newlines): fixed labels and
  // separators, every untrusted value quoted.
  // A proposal with items (sub) names only its ticked items: their paths
  // and their counts per op, never those of the items left out.
  const describe = (a: Approval, sub?: Sub) => {
    const parts = [
      line($gettext('Tool: %{tool}'), { tool: quote(a.tool) }),
      line($gettext('Risk: %{risk}'), { risk: riskLabel(a.risk) })
    ]
    const targets = sub ? targetsOf(undefined, { items: sub.items }) : targetsOf(a.preview, a.args)
    if (targets.length > 0) {
      parts.push(line($gettext('Affects: %{targets}'), { targets: targets.map(quote).join(', ') }))
    }
    if (sub) {
      parts.push(
        line($gettext('Items: %{picked} of %{total} — %{counts}'), {
          picked: sub.items.length,
          total: sub.total,
          counts: countsLine(countOps(sub.items), $ngettext, interpolate, sub.undo)
        })
      )
    }
    return parts.join(' — ')
  }

  const report = (e: unknown) => {
    if (isAbortError(e)) return
    if (e instanceof ApiError && e.code === 'stale_arguments') {
      platform.notify('error', $gettext('The action changed; review the updated request'))
      return
    }
    if (e instanceof ApiError && e.code === 'rate_limited' && e.retryAfter !== undefined) {
      platform.notify(
        'error',
        describeError(e, $gettext),
        line($gettext('Try again in %{seconds} seconds.'), { seconds: e.retryAfter })
      )
      return
    }
    platform.notify('error', describeError(e, $gettext))
  }

  // A selection belongs to the session it was made in: one of an earlier
  // session is never used, and the first choice in a new one drops them.
  const selection = (a: Approval): Set<string> => {
    const ids = itemIdsOf(a) ?? []
    const s = selections.get(a.id)
    if (!s || s.hash !== a.args_hash || toRaw(s.session) !== store.session()) return new Set(ids)
    const known = new Set(ids)
    return new Set(s.ids.filter((id) => known.has(id)))
  }
  const select = (a: Approval, ids: Set<string>) => {
    if (!itemIdsOf(a)) return
    const session = store.session()
    for (const [id, s] of selections) if (toRaw(s.session) !== session) selections.delete(id)
    const all = itemIdsOf(a) ?? []
    selections.set(a.id, { session, hash: a.args_hash, ids: [...ids], partial: all.some((id) => !ids.has(id)) })
  }

  // picked is what an approval of a carries: the items to send (undefined
  // for a whole approval) and, for a call with items, its ticked argument
  // items for the confirmation (all of them when its preview cannot be
  // drawn, so nothing can be ticked); null when nothing is ticked,
  // 'unreadable' when its items cannot be read.
  const picked = (a: Approval): { items?: string[]; sub?: Sub } | null | 'unreadable' => {
    if (!isItemsCall(a)) return {}
    if (itemCounts(a) === null) return 'unreadable'
    const argItems = argItemsOf(a)
    const undo = isUndoCall(a)
    const all = itemIdsOf(a)
    if (!all) return { sub: { items: argItems, total: argItems.length, undo } }
    const items = itemsPayload(all, selection(a))
    if (items && items.length === 0) return null
    const keep = new Set(items ?? all)
    const chosen = argItems.filter((it) => keep.has(String((it as { id?: unknown }).id)))
    return { items, sub: { items: chosen, total: all.length, undo } }
  }
  const unreadable = () =>
    platform.notify('error', $gettext('This proposal cannot be read, so it cannot be approved. Reject it, or ask the agent again.'))
  const nothingTicked = () => platform.notify('error', $gettext('Tick at least one item, or reject the proposal.'))

  const decide = async (a: Approval, d: Decision): Promise<boolean> => {
    if (inflight.has(a.id) || a.job_ended || a.state !== ('pending' satisfies ApprovalState)) return false
    const id = a.id
    const hash = a.args_hash
    const pick = d === 'approve' ? picked(a) : {}
    if (pick === 'unreadable') {
      unreadable()
      return false
    }
    if (!pick) {
      nothingTicked()
      return false
    }
    inflight.add(id)
    try {
      // a proposal with items is always confirmed, with its counts
      if (d === 'approve' && (needsConfirm(a.risk) || pick.sub)) {
        const ok = await platform.confirm({
          title: $gettext('Approve this action?'),
          message: describe(a, pick.sub),
          confirmText: $gettext('Approve'),
          danger: true
        })
        if (!ok) return false
      }
      await store.decide(id, d, hash, pick.items)
      selections.delete(id)
      platform.notify('success', d === 'approve' ? $gettext('Approved') : $gettext('Rejected'))
      return true
    } catch (e) {
      report(e)
      return false
    } finally {
      inflight.delete(id)
    }
  }

  // rest names the approvals a bulk confirmation does not list one by one,
  // with the summed counts of the items of those that have items.
  const rest = (left: Approval[], subOf: Map<string, Sub | undefined>) => {
    const subs = left.map((a) => subOf.get(a.id)).filter((x): x is Sub => x !== undefined)
    if (subs.length === 0) return line($gettext('… and %{count} more'), { count: left.length })
    // named as an undo only when all of them are undo proposals
    const undo = subs.every((sub) => sub.undo)
    return line($gettext('… and %{count} more, with %{counts} in all'), {
      count: left.length,
      counts: countsLine(countOps(subs.flatMap((sub) => sub.items)), $ngettext, interpolate, undo)
    })
  }

  const decideAll = async (list: Approval[], d: Decision): Promise<boolean> => {
    const items = list.filter((a) => !a.job_ended && a.state === ('pending' satisfies ApprovalState))
    if (items.length === 0 || items.length > MAX_BULK) return false
    if (items.some((a) => inflight.has(a.id))) return false
    if (new Set(items.map((a) => a.job_id)).size !== 1) return false
    const all = items.map((a) => (d === 'approve' ? picked(a) : {}))
    if (all.some((p) => p === 'unreadable')) {
      unreadable()
      return false
    }
    if (all.some((p) => p === null)) {
      nothingTicked()
      return false
    }
    const picks = all as { items?: string[]; sub?: Sub }[]
    const sent: DecisionItem[] = items.map((a, i) => {
      const sub = picks[i]?.items
      return sub ? { id: a.id, args_hash: a.args_hash, items: sub } : { id: a.id, args_hash: a.args_hash }
    })
    const subOf = new Map(items.map((a, i) => [a.id, picks[i]?.sub]))
    if (!fitsRequest({ decision: d, items: sent })) {
      platform.notify('error', $gettext('Too many ticked items to approve these proposals together. Approve them one at a time.'))
      return false
    }
    for (const it of sent) inflight.add(it.id)
    try {
      // the dangerous ones and every proposal with items are confirmed
      const dangerous = items.filter((a) => needsConfirm(a.risk) || subOf.get(a.id))
      const onlyRisky = dangerous.every((a) => needsConfirm(a.risk))
      if (d === 'approve' && dangerous.length > 0) {
        const ok = await platform.confirm({
          title: line($gettext('Approve all %{count} actions?'), { count: items.length }),
          message: [
            onlyRisky
              ? line($gettext('%{count} of them cannot be undone or are visible to other people:'), {
                  count: dangerous.length
                })
              : line($gettext('Check these %{count} of them before approving:'), { count: dangerous.length }),
            ...dangerous
              .slice(0, MAX_CONFIRM_ITEMS)
              .map((a, i) => line($gettext('[%{n}] %{action}'), { n: i + 1, action: describe(a, subOf.get(a.id)) })),
            ...(dangerous.length > MAX_CONFIRM_ITEMS ? [rest(dangerous.slice(MAX_CONFIRM_ITEMS), subOf)] : [])
          ].join('  '),
          confirmText: line($gettext('Approve all %{count}'), { count: items.length }),
          danger: true
        })
        if (!ok) return false
      }
      await store.bulkDecide(d, sent)
      for (const it of sent) selections.delete(it.id)
      platform.notify(
        'success',
        d === 'approve'
          ? line($gettext('Approved %{count} actions'), { count: sent.length })
          : line($gettext('Rejected %{count} actions'), { count: sent.length })
      )
      return true
    } catch (e) {
      report(e)
      return false
    } finally {
      for (const it of sent) inflight.delete(it.id)
    }
  }

  const acknowledge = async (a: Approval) => {
    if (inflight.has(a.id) || !a.needs_verification) return
    const id = a.id
    inflight.add(id)
    try {
      await store.acknowledge(id)
      platform.notify('success', $gettext('Marked as checked'))
    } catch (e) {
      report(e)
    } finally {
      inflight.delete(id)
    }
  }

  return {
    busy: (id) => inflight.has(id),
    decide,
    decideAll,
    acknowledge,
    selectable: (a) => itemIdsOf(a) !== null,
    approvable,
    drawable,
    needsReview,
    selection,
    select,
    selectionReset: (a) => {
      const s = selections.get(a.id)
      return !!s && s.partial && itemIdsOf(a) !== null && s.hash !== a.args_hash && toRaw(s.session) === store.session()
    }
  }
}

// provideDecisions shares one set of decisions (and the in-flight state)
// with every card and group below the calling component.
export const provideDecisions = (): Decisions => {
  const d = createDecisions()
  provide(KEY, d)
  return d
}

// useDecisions returns the provided decisions, or its own outside a page.
export const useDecisions = (): Decisions => inject(KEY, null) ?? createDecisions()
