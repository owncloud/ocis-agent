import type { ItemStatus, Outcome } from '../../api/types'
import type { ReorgCounts } from './reorg'

type NGettext = (singular: string, plural: string, n: number) => string
type Interpolate = (msgid: string, ctx: Record<string, unknown>, disableHtmlEscaping?: boolean) => string

// stoppedLine names a call with items that was stopped between its items
// ("Stopped after 2 of 5 items": its done records of all its records); ''
// for any other outcome (stopped counts only with state done).
export const stoppedLine = (o: Outcome | null | undefined, $ngettext: NGettext, interpolate: Interpolate): string => {
  if (!o || o.state !== 'done' || o.stopped !== true) return ''
  const recs = Array.isArray(o.items) ? (o.items as unknown[]) : []
  const ids = new Set<string>()
  let done = 0
  for (const r of recs) {
    if (typeof r !== 'object' || r === null) continue
    const x = r as { id?: unknown; status?: unknown }
    if (typeof x.id !== 'string' || ids.has(x.id)) continue
    ids.add(x.id)
    if (x.status === ('done' satisfies ItemStatus)) done++
  }
  const m = ids.size
  return interpolate($ngettext('Stopped after %{n} of %{m} item', 'Stopped after %{n} of %{m} items', m), { n: done, m }, true)
}

// countsLine names the counts of a proposal per op in words ("2 new
// folders, 3 moves, 1 to the trash"), for every view of a proposal. An
// undo (undo true) names its own four ops ("1 to the trash, 2 moves back,
// 1 restored from the trash, 0 earlier versions restored").
export const countsLine = (
  c: Pick<ReorgCounts, 'mkdir' | 'move' | 'trash'> & Partial<Pick<ReorgCounts, 'restore' | 'restore_version'>>,
  $ngettext: NGettext,
  interpolate: Interpolate,
  undo = false
) => {
  const trash = interpolate($ngettext('%{n} to the trash', '%{n} to the trash', c.trash), { n: c.trash }, true)
  if (undo) {
    const restore = c.restore ?? 0
    const version = c.restore_version ?? 0
    return [
      trash,
      interpolate($ngettext('%{n} move back', '%{n} moves back', c.move), { n: c.move }, true),
      interpolate($ngettext('%{n} restored from the trash', '%{n} restored from the trash', restore), { n: restore }, true),
      interpolate($ngettext('%{n} earlier version restored', '%{n} earlier versions restored', version), { n: version }, true)
    ].join(', ')
  }
  return [
    interpolate($ngettext('%{n} new folder', '%{n} new folders', c.mkdir), { n: c.mkdir }, true),
    interpolate($ngettext('%{n} move', '%{n} moves', c.move), { n: c.move }, true),
    trash
  ].join(', ')
}
