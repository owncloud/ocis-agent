import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { useDecisions, type Decisions } from './decisions'
import { PLATFORM_KEY } from '../../platform'
import { apiErr, approvalOf, json } from '../../test/fixtures'
import { fakeServer, startStore, type Handler } from '../../test/server'
import { bigReorg, reorgApprovalOf, reorgArgs, undoApprovalOf, undoArgs } from '../../test/reorg'
import { allItemIds } from './reorg'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

const setup = async (handler?: Handler) => {
  const server = fakeServer(handler)
  const { platform } = await startStore(server)
  let d!: Decisions
  wrapper = mount(
    defineComponent({
      setup() {
        d = useDecisions()
        return () => h('div')
      }
    }),
    { global: { provide: { [PLATFORM_KEY as symbol]: platform } } }
  )
  return { d, platform }
}

describe('decisions return values', () => {
  it('is true only for an accepted decision', async () => {
    const a = approvalOf('a1')
    const { d } = await setup((c) => (c.path === '/approvals/a1/decision' ? json({ ...a, state: 'approved' }) : undefined))
    expect(await d.decide(a, 'approve')).toBe(true)
  })

  it('is false for a cancelled confirmation, an ended job, a decided one and an error', async () => {
    const { d, platform } = await setup((c) => (c.path === '/approvals/a2/decision' ? apiErr(409, 'stale_arguments') : undefined))
    platform.confirm.mockResolvedValueOnce(false)
    expect(await d.decide(approvalOf('a1', { risk: 'destructive' }), 'approve')).toBe(false)
    expect(await d.decide(approvalOf('a1', { job_ended: true }), 'approve')).toBe(false)
    expect(await d.decide(approvalOf('a1', { state: 'approved' }), 'approve')).toBe(false)
    expect(await d.decide(approvalOf('a2'), 'approve')).toBe(false)
  })

  it('is false for a second call while the first is in flight', async () => {
    let release!: (r: Response) => void
    const a = approvalOf('a1')
    const { d } = await setup((c) => (c.path === '/approvals/a1/decision' ? new Promise<Response>((r) => (release = r)) : undefined))
    const first = d.decide(a, 'approve')
    expect(await d.decide(a, 'approve')).toBe(false)
    release(json({ ...a, state: 'approved' }))
    expect(await first).toBe(true)
  })

  it('decideAll is true on success and false on cancel, error or an empty list', async () => {
    const items = [approvalOf('a1'), approvalOf('a2', { risk: 'destructive' })]
    const { d, platform } = await setup((c) =>
      c.path === '/approvals/bulk-decision' && (c.body as { decision: string }).decision === 'reject'
        ? apiErr(409, 'stale_arguments')
        : c.path === '/approvals/bulk-decision'
          ? json({ approvals: items })
          : undefined
    )
    platform.confirm.mockResolvedValueOnce(false)
    expect(await d.decideAll(items, 'approve')).toBe(false)
    expect(await d.decideAll(items, 'approve')).toBe(true)
    expect(await d.decideAll(items, 'reject')).toBe(false)
    expect(await d.decideAll([], 'approve')).toBe(false)
    await flushPromises()
  })
})

describe('partial approval of a proposal with items', () => {
  const posted = (server: ReturnType<typeof fakeServer>, path: string) =>
    server.calls.filter((c) => c.method === 'POST' && c.path === path).map((c) => c.body)

  const setupWith = async (handler?: Handler) => {
    const server = fakeServer(handler)
    const { platform, store } = await startStore(server)
    let d!: Decisions
    wrapper = mount(
      defineComponent({
        setup() {
          d = useDecisions()
          return () => h('div')
        }
      }),
      { global: { provide: { [PLATFORM_KEY as symbol]: platform } } }
    )
    return { d, platform, server, store }
  }

  it('forgets every choice when the session ends', async () => {
    const a = reorgApprovalOf('r-session')
    const { d, store, platform } = await setupWith()
    d.select(a, new Set(['5']))
    expect(d.selection(a).size).toBe(1)
    store.stop()
    store.start({ platform, gettext: (x) => x, createEvents: () => ({ start() {}, stop() {} }) })
    await flushPromises()
    expect(d.selection(a).size).toBe(6)
  })

  it('names only the ticked items in a partial confirmation', async () => {
    const a = reorgApprovalOf('r-conf')
    const { d, platform } = await setupWith((c) => (c.path === '/approvals/r-conf/decision' ? json({ ...a, state: 'approved' }) : undefined))
    // only the trash item: no new folder or move may be named
    d.select(a, new Set(['5']))
    expect(await d.decide(a, 'approve')).toBe(true)
    const msg = platform.confirm.mock.calls[0][0].message
    expect(msg).toContain('"/Downloads/setup.exe"')
    for (const p of ['Invoices', 'inv-0425', 'inv-2025', 'notes.txt', '/Downloads/old']) expect(msg).not.toContain(p)
    expect(msg).toContain('Items: 1 of 6 — 0 new folders, 0 moves, 1 to the trash')
  })

  it('confirms every reorganization, also a whole one and one that only writes, with its counts', async () => {
    const args = reorgArgs()
    args.items = args.items.filter((it) => it.op !== 'trash')
    const a = reorgApprovalOf('r-write', { risk: 'write', args })
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/r-write/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    platform.confirm.mockResolvedValueOnce(false)
    expect(await d.decide(a, 'approve')).toBe(false)
    expect(posted(server, '/approvals/r-write/decision')).toEqual([])
    const msg = platform.confirm.mock.calls[0][0].message
    expect(msg).toContain('Items: 5 of 5 — 2 new folders, 3 moves, 0 to the trash')
  })

  it('approves part of an undo proposal like a reorganization, with the undo counts', async () => {
    const a = undoApprovalOf('u-part')
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/u-part/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    expect(d.selectable(a)).toBe(true)
    expect(d.drawable(a)).toBe(true)
    expect(d.approvable(a)).toBe(true)
    // it trashes a folder the job created: reviewed in full first
    expect(d.needsReview(a)).toBe(true)
    d.select(a, new Set(['u4', 'u5']))
    expect(await d.decide(a, 'approve')).toBe(true)
    expect(platform.confirm.mock.calls[0][0].message).toContain(
      'Items: 2 of 5 — 0 to the trash, 0 moves back, 1 restored from the trash, 1 earlier version restored'
    )
    expect(posted(server, '/approvals/u-part/decision')).toEqual([
      { decision: 'approve', args_hash: 'h-u-part', items: ['u4', 'u5'] }
    ])
  })

  it('cannot approve an undo whose items hold an op an undo does not have', async () => {
    const args = undoArgs()
    args.items.push({ id: 'u9', ref: 'a4', op: 'mkdir', path: '/Docs/Z' } as (typeof args.items)[number])
    const a = undoApprovalOf('u-bad', { args })
    const { d } = await setupWith()
    expect(d.approvable(a)).toBe(false)
    expect(await d.decide(a, 'approve')).toBe(false)
  })

  it('confirms a reorganization by its tool, also with a preview it cannot draw', async () => {
    const a = reorgApprovalOf('r-plain', { risk: 'write', preview: { action: 'reorganize', paths: ['/Downloads'] } })
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/r-plain/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    expect(d.selectable(a)).toBe(false)
    expect(d.approvable(a)).toBe(true)
    expect(await d.decide(a, 'approve')).toBe(true)
    expect(platform.confirm.mock.calls[0][0].message).toContain('Items: 6 of 6 — 2 new folders, 3 moves, 1 to the trash')
    expect(posted(server, '/approvals/r-plain/decision')).toEqual([{ decision: 'approve', args_hash: 'h-r-plain' }])
  })

  it('refuses to approve a proposal whose items it cannot read, in single and bulk decisions', async () => {
    const args = reorgArgs() as { base: string; items: Record<string, unknown>[] }
    args.items[1] = { id: '2', op: 'copy', from: '/a', to: '/b' }
    const a = reorgApprovalOf('r-bad', { args, job_id: 'jx' })
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/bulk-decision' ? json({ approvals: [a] }) : undefined
    )
    expect(d.approvable(a)).toBe(false)
    expect(await d.decide(a, 'approve')).toBe(false)
    expect(platform.confirm).not.toHaveBeenCalled()
    expect(platform.notify).toHaveBeenCalledWith('error', 'This proposal cannot be read, so it cannot be approved. Reject it, or ask the agent again.')
    expect(await d.decideAll([a, approvalOf('x2', { job_id: 'jx' })], 'approve')).toBe(false)
    expect(posted(server, '/approvals/bulk-decision')).toEqual([])
    // rejecting it is fine
    expect(await d.decideAll([a, approvalOf('x2', { job_id: 'jx' })], 'reject')).toBe(true)
  })

  it('lets nothing be ticked in a proposal whose items it cannot read', async () => {
    const args = reorgArgs() as { base: string; items: Record<string, unknown>[] }
    args.items[1] = { id: '2', op: 'copy', from: '/a', to: '/b' }
    const a = reorgApprovalOf('r-bad2', { args })
    const { d } = await setupWith()
    expect(d.selectable(a)).toBe(false)
    d.select(a, new Set(['1']))
    expect(d.selection(a).size).toBe(0)
  })

  it('treats a proposal with an argument item the preview does not draw as undrawable, sending no items', async () => {
    const args = reorgArgs() as { base: string; items: Record<string, unknown>[] }
    args.items.push({ id: '7', op: 'move', from: '/Downloads/x.txt', to: '/Downloads/Docs/x.txt' })
    const a = reorgApprovalOf('r-extra', { args })
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/r-extra/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    expect(d.selectable(a)).toBe(false)
    expect(d.drawable(a)).toBe(false)
    d.select(a, new Set(['1']))
    expect(await d.decide(a, 'approve')).toBe(true)
    expect(platform.confirm.mock.calls[0][0].message).toContain('Items: 7 of 7 — 2 new folders, 4 moves, 1 to the trash')
    expect(posted(server, '/approvals/r-extra/decision')).toEqual([{ decision: 'approve', args_hash: 'h-r-extra' }])
  })

  it('treats only the known tools with items as proposals of items', async () => {
    const a = reorgApprovalOf('r-other', { tool: 'files.other', risk: 'write' })
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/r-other/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    expect(d.selectable(a)).toBe(false)
    expect(d.drawable(a)).toBe(false)
    expect(d.needsReview(a)).toBe(false)
    d.select(a, new Set(['5']))
    expect(await d.decide(a, 'approve')).toBe(true)
    expect(platform.confirm).not.toHaveBeenCalled()
    expect(posted(server, '/approvals/r-other/decision')).toEqual([{ decision: 'approve', args_hash: 'h-r-other' }])
  })

  it('needs the full review for a proposal that moves items to the trash', async () => {
    const { d } = await setupWith()
    expect(d.needsReview(reorgApprovalOf('r-t'))).toBe(true)
    const args = reorgArgs()
    args.items = args.items.filter((it) => it.op !== 'trash')
    expect(d.needsReview(reorgApprovalOf('r-nt', { args }))).toBe(false)
    expect(d.needsReview(approvalOf('plain', { risk: 'destructive' }))).toBe(false)
  })

  it('totals the counts of the proposals a long bulk confirmation does not list', async () => {
    const list = Array.from({ length: 12 }, (_, i) => reorgApprovalOf(`many${i}`, { job_id: 'jm' }))
    const { d, platform } = await setupWith((c) =>
      c.path === '/approvals/bulk-decision' ? json({ approvals: list }) : undefined
    )
    expect(await d.decideAll(list, 'approve')).toBe(true)
    expect(platform.confirm.mock.calls[0][0].message).toContain('… and 2 more, with 4 new folders, 6 moves, 2 to the trash in all')
  })

  it('still approves a plain write without a confirmation', async () => {
    const { d, platform } = await setupWith((c) =>
      c.path === '/approvals/w1/decision' ? json(approvalOf('w1', { state: 'approved' })) : undefined
    )
    expect(await d.decide(approvalOf('w1'), 'approve')).toBe(true)
    expect(platform.confirm).not.toHaveBeenCalled()
  })

  it('refuses a bulk approval whose ticked items exceed what one request may carry', async () => {
    const { args, preview } = bigReorg(500)
    const list = Array.from({ length: 5 }, (_, i) =>
      reorgApprovalOf(`big${i}`, { args, preview, job_id: 'jb', risk: 'write' })
    )
    const { d, platform, server } = await setupWith((c) =>
      c.path === '/approvals/bulk-decision' ? json({ approvals: list }) : undefined
    )
    const ids = allItemIds(args.items)
    // 499 of 500 ticked in each: about 2500 values, over the server's 2048
    for (const a of list) d.select(a, new Set(ids.slice(1)))
    expect(await d.decideAll(list, 'approve')).toBe(false)
    expect(posted(server, '/approvals/bulk-decision')).toEqual([])
    expect(platform.notify).toHaveBeenCalledWith(
      'error',
      'Too many ticked items to approve these proposals together. Approve them one at a time.'
    )
    // four of them fit
    expect(await d.decideAll(list.slice(0, 4), 'approve')).toBe(true)
    expect(posted(server, '/approvals/bulk-decision')).toHaveLength(1)
  })

  it('ticks every item at first and sends no items then', async () => {
    const a = reorgApprovalOf('r1')
    const { d, server } = await setupWith((c) => (c.path === '/approvals/r1/decision' ? json({ ...a, state: 'approved' }) : undefined))
    expect(d.selectable(a)).toBe(true)
    expect([...d.selection(a)].sort()).toEqual(['1', '2', '3', '4', '5', '6'])
    expect(await d.decide(a, 'approve')).toBe(true)
    expect(posted(server, '/approvals/r1/decision')).toEqual([{ decision: 'approve', args_hash: 'h-r1' }])
  })

  it('sends the ticked items in order and names the count in the confirmation', async () => {
    const a = reorgApprovalOf('r1')
    const { d, server, platform } = await setupWith((c) =>
      c.path === '/approvals/r1/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    d.select(a, new Set(['6', '1', '2']))
    expect(await d.decide(a, 'approve')).toBe(true)
    expect(posted(server, '/approvals/r1/decision')).toEqual([{ decision: 'approve', args_hash: 'h-r1', items: ['1', '2', '6'] }])
    expect(platform.confirm.mock.calls[0][0].message).toContain('Items: 3 of 6 — 1 new folder, 2 moves, 0 to the trash')
    // the selection is dropped once decided
    expect(d.selection(a).size).toBe(6)
  })

  it('never sends items with a rejection', async () => {
    const a = reorgApprovalOf('r1')
    const { d, server } = await setupWith((c) => (c.path === '/approvals/r1/decision' ? json({ ...a, state: 'rejected' }) : undefined))
    d.select(a, new Set(['1']))
    expect(await d.decide(a, 'reject')).toBe(true)
    expect(posted(server, '/approvals/r1/decision')).toEqual([{ decision: 'reject', args_hash: 'h-r1' }])
  })

  it('refuses to approve with nothing ticked', async () => {
    const a = reorgApprovalOf('r1')
    const { d, server, platform } = await setupWith()
    d.select(a, new Set())
    expect(await d.decide(a, 'approve')).toBe(false)
    expect(posted(server, '/approvals/r1/decision')).toEqual([])
    expect(platform.notify).toHaveBeenCalledWith('error', 'Tick at least one item, or reject the proposal.')
  })

  it('forgets a selection made for other arguments', async () => {
    const a = reorgApprovalOf('r1')
    const { d } = await setupWith()
    d.select(a, new Set(['1']))
    expect(d.selectionReset(a)).toBe(false)
    const changed = { ...a, args_hash: 'h-new' }
    expect(d.selection(changed).size).toBe(6)
    // the card says the ticks were reset, until the user ticks again
    expect(d.selectionReset(changed)).toBe(true)
    d.select(changed, new Set(['2']))
    expect(d.selectionReset(changed)).toBe(false)
    // a choice of every item was nothing to lose: no notice
    const b = reorgApprovalOf('r-all')
    d.select(b, new Set(['1', '2', '3', '4', '5', '6']))
    expect(d.selectionReset({ ...b, args_hash: 'h-other' })).toBe(false)
  })

  it('shows fixed texts for an inconsistent selection and stale arguments, keeping the selection', async () => {
    const a = reorgApprovalOf('r1')
    const b = reorgApprovalOf('r2')
    const { d, platform } = await setupWith((c) =>
      c.path === '/approvals/r1/decision'
        ? apiErr(409, 'inconsistent_selection')
        : c.path === '/approvals/r2/decision'
          ? apiErr(409, 'stale_arguments')
          : undefined
    )
    d.select(a, new Set(['2']))
    expect(await d.decide(a, 'approve')).toBe(false)
    expect(platform.notify).toHaveBeenCalledWith(
      'error',
      'Some ticked items go into a new folder that is not ticked. Tick that folder too, or untick the items in it.'
    )
    expect([...d.selection(a)]).toEqual(['2'])
    expect(await d.decide(b, 'approve')).toBe(false)
    expect(platform.notify).toHaveBeenCalledWith('error', 'The action changed; review the updated request')
  })

  it('bulk decisions carry each proposal’s items, and refuse one with nothing ticked', async () => {
    const a = reorgApprovalOf('r1')
    const b = approvalOf('a2')
    const { d, server, platform } = await setupWith((c) =>
      c.path === '/approvals/bulk-decision' ? json({ approvals: [a, b] }) : undefined
    )
    d.select(a, new Set(['5']))
    expect(await d.decideAll([a, b], 'approve')).toBe(true)
    expect(posted(server, '/approvals/bulk-decision')).toEqual([
      {
        decision: 'approve',
        items: [
          { id: 'r1', args_hash: 'h-r1', items: ['5'] },
          { id: 'a2', args_hash: 'h-a2' }
        ]
      }
    ])
    d.select(a, new Set())
    expect(await d.decideAll([a, b], 'approve')).toBe(false)
    expect(platform.notify).toHaveBeenCalledWith('error', 'Tick at least one item, or reject the proposal.')
    // a rejection needs no ticked item
    d.select(a, new Set())
    expect(await d.decideAll([a, b], 'reject')).toBe(true)
    expect(posted(server, '/approvals/bulk-decision')[1]).toEqual({
      decision: 'reject',
      items: [
        { id: 'r1', args_hash: 'h-r1' },
        { id: 'a2', args_hash: 'h-a2' }
      ]
    })
  })
})
