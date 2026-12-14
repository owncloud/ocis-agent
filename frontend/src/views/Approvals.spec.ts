import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import Approvals from './Approvals.vue'
import { PLATFORM_KEY } from '../platform'
import { apiErr, gatewayErr, approvalOf, json } from '../test/fixtures'
import { fakeServer, startStore, type Call, type Handler } from '../test/server'
import type { Approval } from '../api/types'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

const jobOf = (id: string, goal: string) => ({
  id,
  trigger_kind: 'chat',
  goal,
  state: 'waiting_approval',
  attempt: 1,
  runs: 1,
  created_at: null,
  updated_at: null,
  error: '',
  steps_count: 0,
  steps: [],
  answer: ''
})

// serve answers GET /approvals from the given lists (pending without a
// state, verify for needs_verification=true) and GET /jobs/{id} with goals.
const serve = (
  lists: { pending?: Approval[]; verify?: Approval[] },
  goals: Record<string, string> = {},
  extra?: Handler
): Handler => {
  return (c: Call) => {
    const r = extra?.(c)
    if (r) return r
    if (c.method === 'GET' && c.path === '/approvals' && !c.query.has('cursor')) {
      const state = c.query.get('state')
      const job = c.query.get('job_id')
      if (c.query.get('needs_verification') === 'true') return json({ approvals: lists.verify ?? [], next_cursor: null })
      if (state === null && job !== null) {
        return json({ approvals: (lists.pending ?? []).filter((a) => a.job_id === job), next_cursor: null })
      }
      if (state === null) return json({ approvals: lists.pending ?? [], next_cursor: null })
    }
    const m = /^\/jobs\/([^/]+)$/.exec(c.path)
    if (c.method === 'GET' && m) {
      const id = decodeURIComponent(m[1])
      return id in goals ? json(jobOf(id, goals[id])) : apiErr(404, 'not_found')
    }
    return undefined
  }
}

// isPendingList: the store's read of the pending approvals (not the list to
// verify, the history or a job's list)
const isPendingList = (c: Call) =>
  c.path === '/approvals' && !c.query.has('state') && !c.query.has('needs_verification')

const setup = async (handler: Handler, props: { job?: string; approval?: string } = {}) => {
  const server = fakeServer(handler)
  const { store, platform } = await startStore(server)
  wrapper = mount(Approvals, { props, attachTo: document.body, global: { provide: { [PLATFORM_KEY as symbol]: platform } } })
  await flushPromises()
  return { w: wrapper, server, platform, store }
}

const button = (w: VueWrapper, label: string) => w.findAll('button').find((b) => b.text() === label)

describe('Approvals', () => {
  it('shows the empty state and the count in the title', async () => {
    const { w } = await setup(serve({}))
    expect(w.find('h1').text()).toBe('Approvals (0)')
    expect(w.text()).toContain('Nothing needs your approval')
  })

  it('counts only approvals that can still be decided in the title', async () => {
    const { w } = await setup(
      serve({ pending: [approvalOf('a1'), approvalOf('a2'), approvalOf('a3', { job_ended: true })] })
    )
    expect(w.find('h1').text()).toBe('Approvals (2)')
    expect(w.text()).not.toContain('Nothing needs your approval')
  })

  it('shows only the approvals of one job when filtered, with a way back to all', async () => {
    const { w, server } = await setup(
      serve({ pending: [approvalOf('a1', { job_id: 'j1' }), approvalOf('a2', { job_id: 'j2' })] }),
      { job: 'j2' }
    )
    expect(w.findAll('.agent-group')).toHaveLength(1)
    expect(w.findAll('.agent-group .agent-card')).toHaveLength(1)
    const q = server.calls.find((c) => c.path === '/approvals' && c.query.has('job_id'))!.query
    expect(q.get('job_id')).toBe('j2')
    expect(w.find('.agent-approvals-filter').text()).toContain('Showing the approvals of one task.')
    const all = w.find('.agent-approvals-filter a')
    expect(all.text()).toBe('Show all approvals')
    expect(JSON.parse(all.attributes('data-to')!)).toEqual({ name: 'agent-approvals' })
  })

  it('reads a filtered job from the API, beyond the loaded pages', async () => {
    // the inbox list (cut off) does not hold j9's approval; the job filter does
    const { w } = await setup(
      serve({ pending: [approvalOf('a1', { job_id: 'j1' }), approvalOf('a9', { job_id: 'j9' })] }, {}, (c) =>
        c.path === '/approvals' && !c.query.has('job_id') && c.query.get('state') === null
          ? json({ approvals: [approvalOf('a1', { job_id: 'j1' })], next_cursor: 'more' })
          : undefined
      ),
      { job: 'j9' }
    )
    expect(w.findAll('.agent-group')).toHaveLength(1)
    expect(w.findAll('.agent-group .agent-card')).toHaveLength(1)
    expect(w.text()).not.toContain('Nothing of this task needs your approval')
  })

  it('shows a failed job filter read with a retry, not an empty claim', async () => {
    let fail = true
    const { w } = await setup(
      serve({ pending: [] }, {}, (c) =>
        fail && c.path === '/approvals' && c.query.has('job_id') ? apiErr(503, 'unavailable') : undefined
      ),
      { job: 'j1' }
    )
    expect(w.text()).not.toContain('Nothing of this task needs your approval')
    expect(w.find('.agent-approvals-job-error .agent-state-title').text()).toBe(
      'The agent service is not reachable right now. Try again later.'
    )
    fail = false
    await w.find('.agent-approvals-job-error button').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('Nothing of this task needs your approval')
  })

  it('says so when the filtered job has nothing waiting', async () => {
    const { w } = await setup(serve({ pending: [approvalOf('a1', { job_id: 'j1' })] }), { job: 'gone' })
    expect(w.findAll('.agent-group')).toHaveLength(0)
    expect(w.text()).toContain('Nothing of this task needs your approval')
  })

  it('shows a spinner while the approvals load', async () => {
    let release!: (r: Response) => void
    const { w } = await setup(
      serve({}, {}, (c) =>
        isPendingList(c)
          ? new Promise<Response>((r) => (release = r))
          : undefined
      )
    )
    expect(w.find('[data-stub=OcSpinner]').exists()).toBe(true)
    expect(w.text()).not.toContain('Nothing needs your approval')
    release(json({ approvals: [], next_cursor: null }))
    await flushPromises()
    expect(w.find('[data-stub=OcSpinner]').exists()).toBe(false)
    expect(w.text()).toContain('Nothing needs your approval')
  })

  it('shows the fixed error with a retry when the approvals cannot be loaded', async () => {
    let fail = true
    const { w } = await setup(
      serve({ pending: [approvalOf('a1')] }, {}, (c) =>
        fail && c.path === '/approvals' ? apiErr(503, 'unavailable') : undefined
      )
    )
    expect(w.find('[role=alert] .agent-state-title').text()).toBe('The agent service is not reachable right now. Try again later.')
    expect(w.text()).not.toContain('Nothing needs your approval')
    fail = false
    await button(w, 'Try again')!.trigger('click')
    await flushPromises()
    expect(w.find('[role=alert]').exists()).toBe(false)
    expect(w.findAll('.agent-card')).toHaveLength(1)
  })

  it('groups pending approvals by job, newest group first, with the goal as text', async () => {
    const { w, server } = await setup(
      serve(
        {
          pending: [
            approvalOf('b2', { job_id: 'jb' }),
            approvalOf('a1', { job_id: 'ja' }),
            approvalOf('b1', { job_id: 'jb' })
          ]
        },
        { jb: '<img src=x onerror=1> tidy ‮ up', ja: 'save the report' }
      )
    )
    const groups = w.findAll('.agent-group')
    expect(groups).toHaveLength(2)
    expect(groups[0].findAll('.agent-card')).toHaveLength(2)
    expect(groups[0].find('.agent-group-goal').text()).toContain('<img src=x onerror=1> tidy \\u{202E} up')
    expect(groups[0].find('img').exists()).toBe(false)
    expect(groups[0].text()).toContain('2 approvals')
    expect(groups[1].find('.agent-group-goal').text()).toContain('save the report')
    expect(groups[1].text()).toContain('1 approval')
    expect(server.count('GET', '/jobs/jb')).toBe(1)
    expect(server.count('GET', '/jobs/ja')).toBe(1)
  })

  it.each([
    ['schedule', 'Scheduled review'],
    ['file_event', 'File change'],
    ['manual', 'Review on request']
  ])('names a proactive job (%s) in its group and says nothing was done yet', async (kind, label) => {
    const { w } = await setup(
      serve({ pending: [approvalOf('a1', { job_id: 'jp' })] }, {}, (c) =>
        c.method === 'GET' && c.path === '/jobs/jp'
          ? json({ ...jobOf('jp', 'Review my recent file changes'), trigger_kind: kind })
          : undefined
      )
    )
    const g = w.find('.agent-group')
    expect(g.find('.agent-group-trigger').text()).toBe(label)
    expect(g.find('.agent-group-proposal').text()).toBe(
      'The agent proposes these actions on its own. Nothing has been done yet; each one runs only if you approve it.'
    )
    expect(g.find('.agent-group-goal').text()).toContain('Review my recent file changes')
  })

  it('shows no trigger for a chat job and an unknown one as text', async () => {
    const { w } = await setup(
      serve({ pending: [approvalOf('a1', { job_id: 'jc' }), approvalOf('a2', { job_id: 'jx' })] }, { jc: 'q' }, (c) =>
        c.method === 'GET' && c.path === '/jobs/jx' ? json({ ...jobOf('jx', 'g'), trigger_kind: '<i>hook</i>' }) : undefined
      )
    )
    const [chat, odd] = w.findAll('.agent-group')
    expect(chat.find('.agent-group-trigger').exists()).toBe(false)
    expect(chat.find('.agent-group-proposal').exists()).toBe(false)
    expect(odd.find('.agent-group-trigger').text()).toBe('<i>hook</i>')
    expect(odd.find('.agent-group-trigger i').exists()).toBe(false)
  })

  it('tolerates a failed goal lookup', async () => {
    const { w } = await setup(serve({ pending: [approvalOf('a1', { job_id: 'job-12345678-x' })] }))
    const g = w.find('.agent-group')
    expect(g.find('.agent-group-goal').exists()).toBe(false)
    expect(g.find('.agent-group-title').text()).toContain('job-1234')
    expect(g.findAll('.agent-card')).toHaveLength(1)
  })

  it('bulk approves a group with every displayed args_hash', async () => {
    const items = [approvalOf('a1', { args_hash: 'h1' }), approvalOf('a2', { args_hash: 'h2' })]
    const { w, server, platform } = await setup(
      serve({ pending: items }, {}, (c) =>
        c.path === '/approvals/bulk-decision' ? json({ approvals: items }) : undefined
      )
    )
    await button(w, 'Approve all 2')!.trigger('click')
    await flushPromises()
    const bulk = server.calls.filter((c) => c.path === '/approvals/bulk-decision')
    expect(bulk).toHaveLength(1)
    expect(bulk[0].body).toEqual({
      decision: 'approve',
      items: [
        { id: 'a1', args_hash: 'h1' },
        { id: 'a2', args_hash: 'h2' }
      ]
    })
    expect(platform.confirm).not.toHaveBeenCalled()
    expect(platform.notify).toHaveBeenCalledWith('success', 'Approved 2 actions')
  })

  it('bulk rejects a group without confirmation', async () => {
    const items = [approvalOf('a1', { risk: 'destructive' }), approvalOf('a2')]
    const { w, server, platform } = await setup(
      serve({ pending: items }, {}, (c) =>
        c.path === '/approvals/bulk-decision' ? json({ approvals: items }) : undefined
      )
    )
    await button(w, 'Reject all 2')!.trigger('click')
    await flushPromises()
    expect(platform.confirm).not.toHaveBeenCalled()
    const bulk = server.calls.filter((c) => c.path === '/approvals/bulk-decision')
    expect(bulk[0].body).toEqual({
      decision: 'reject',
      items: [
        { id: 'a1', args_hash: 'h-a1' },
        { id: 'a2', args_hash: 'h-a2' }
      ]
    })
  })

  it('confirms a bulk approval that contains a dangerous action; cancel sends nothing', async () => {
    const items = [
      approvalOf('a1', { tool: 'files.delete', risk: 'destructive', preview: { paths: ['/old.txt'] } }),
      approvalOf('a2')
    ]
    const { w, server, platform } = await setup(serve({ pending: items }))
    platform.confirm.mockResolvedValueOnce(false)
    await button(w, 'Approve all 2')!.trigger('click')
    await flushPromises()
    expect(platform.confirm).toHaveBeenCalledTimes(1)
    const opts = platform.confirm.mock.calls[0][0]
    expect(opts.danger).toBe(true)
    expect(opts.message).toContain('files.delete')
    expect(opts.message).toContain('/old.txt')
    expect(server.count('POST', '/approvals/bulk-decision')).toBe(0)
  })

  it('keeps the whole group when a bulk decision has stale arguments', async () => {
    const items = [approvalOf('a1'), approvalOf('a2')]
    const { w, server, platform } = await setup(
      serve({ pending: items }, {}, (c) =>
        c.path === '/approvals/bulk-decision' ? apiErr(409, 'stale_arguments') : undefined
      )
    )
    const before = server.count('GET', '/approvals')
    await button(w, 'Approve all 2')!.trigger('click')
    await flushPromises()
    expect(platform.notify).toHaveBeenCalledWith('error', 'The action changed; review the updated request')
    expect(server.count('GET', '/approvals')).toBeGreaterThan(before)
    expect(w.findAll('.agent-card')).toHaveLength(2)
    expect(button(w, 'Approve all 2')!.attributes('disabled')).toBeUndefined()
  })

  it('locks the group cards while a bulk decision is in flight', async () => {
    let release!: (r: Response) => void
    const items = [approvalOf('a1'), approvalOf('a2')]
    const { w, server } = await setup(
      serve({ pending: items }, {}, (c) =>
        c.path === '/approvals/bulk-decision' ? new Promise<Response>((r) => (release = r)) : undefined
      )
    )
    await button(w, 'Approve all 2')!.trigger('click')
    await button(w, 'Approve all 2')!.trigger('click')
    await flushPromises()
    expect(server.count('POST', '/approvals/bulk-decision')).toBe(1)
    const decide = w.findAll('.agent-card button').filter((b) => ['Approve', 'Reject'].includes(b.text()))
    expect(decide).toHaveLength(4)
    for (const b of decide) expect(b.attributes('disabled')).toBeDefined()
    release(json({ approvals: items }))
    await flushPromises()
  })

  it('offers no bulk decision for a single approval or for ended jobs', async () => {
    const { w } = await setup(
      serve({
        pending: [
          approvalOf('a1'),
          approvalOf('e1', { job_id: 'je', job_ended: true }),
          approvalOf('e2', { job_id: 'je', job_ended: true })
        ]
      })
    )
    expect(w.findAll('.agent-group')).toHaveLength(2)
    expect(w.findAll('button').some((b) => b.text().startsWith('Approve all'))).toBe(false)
  })

  it('disables the bulk decision above the server limit', async () => {
    const many = Array.from({ length: 101 }, (_, i) => approvalOf('m' + i))
    const { w } = await setup(serve({ pending: many }))
    expect(button(w, 'Approve all 101')!.attributes('disabled')).toBeDefined()
    expect(button(w, 'Reject all 101')!.attributes('disabled')).toBeDefined()
    expect(w.text()).toContain('decide them one by one')
  })

  it('shows actions with an unknown outcome at the top for verification', async () => {
    const { w } = await setup(
      serve({
        pending: [approvalOf('a1')],
        verify: [
          approvalOf('u1', {
            state: 'unknown',
            needs_verification: true,
            args: { path: '/Docs/x.txt' },
            outcome: { state: 'unknown', summary: '', reason: 'No outcome was recorded.', diff: '' }
          })
        ]
      })
    )
    const sections = w.findAll('.agent-page-body > section')
    expect(sections[0].classes()).toContain('agent-verify')
    const verify = w.find('.agent-verify')
    expect(verify.find('h2').text()).toBe('Outcome unknown — please verify')
    expect(verify.text()).toContain('/Docs/x.txt')
    expect(verify.findAll('button').filter((b) => b.text() === 'Approve')).toHaveLength(0)
  })

  it('loads the history lazily and pages it with the cursor', async () => {
    const h = (id: string, state: string) =>
      approvalOf(id, { state, outcome: { state: state === 'executed' ? 'done' : state, summary: '', reason: 'r-' + id, diff: '' } })
    const { w, server } = await setup(
      serve({ pending: [approvalOf('p1')] }, {}, (c) => {
        if (c.path !== '/approvals' || c.query.get('state') !== 'all') return undefined
        if (!c.query.has('cursor'))
          return json({ approvals: [approvalOf('p1'), h('h1', 'executed'), h('h2', 'rejected')], next_cursor: 'h2' })
        if (c.query.get('cursor') === 'h2') return json({ approvals: [h('h3', 'expired')], next_cursor: null })
        return undefined
      })
    )
    const all = () => server.calls.filter((c) => c.path === '/approvals' && c.query.get('state') === 'all')
    expect(all()).toHaveLength(0)
    const toggle = button(w, 'History')!
    expect(toggle.attributes('aria-expanded')).toBe('false')
    await toggle.trigger('click')
    await flushPromises()
    expect(button(w, 'History')!.attributes('aria-expanded')).toBe('true')
    const history = () => w.find('.agent-history')
    expect(history().findAll('.agent-card')).toHaveLength(2)
    expect(history().text()).toContain('r-h1')
    await button(w, 'Load more')!.trigger('click')
    await flushPromises()
    expect(all()[1].query.get('cursor')).toBe('h2')
    expect(history().findAll('.agent-card')).toHaveLength(3)
    expect(history().text()).toContain('r-h3')
    expect(button(w, 'Load more')).toBeUndefined()
    await button(w, 'History')!.trigger('click')
    await button(w, 'History')!.trigger('click')
    await flushPromises()
    expect(all()).toHaveLength(2)
  })

  it('shows a history error with a retry', async () => {
    let fail = true
    const { w } = await setup(
      serve({}, {}, (c) =>
        c.query.get('state') === 'all'
          ? fail
            ? apiErr(500, 'internal')
            : json({ approvals: [approvalOf('h1', { state: 'rejected' })], next_cursor: null })
          : undefined
      )
    )
    await button(w, 'History')!.trigger('click')
    await flushPromises()
    expect(w.find('.agent-history [role=alert] .agent-state-title').text()).toBe('Something went wrong in the agent service.')
    fail = false
    await w.find('.agent-history').findAll('button').find((b) => b.text() === 'Try again')!.trigger('click')
    await flushPromises()
    expect(w.find('.agent-history').findAll('.agent-card')).toHaveLength(1)
  })

  it('removes a decided card from the pending list', async () => {
    let pending = [approvalOf('a1'), approvalOf('a2', { job_id: 'j2' })]
    const { w } = await setup((c) => {
      if (c.path === '/approvals/a1/decision') {
        pending = pending.filter((a) => a.id !== 'a1')
        return json({ ...approvalOf('a1'), state: 'approved' })
      }
      if (isPendingList(c)) return json({ approvals: pending, next_cursor: null })
      return undefined
    })
    expect(w.findAll('.agent-card')).toHaveLength(2)
    await w.findAll('button').find((b) => b.text() === 'Approve')!.trigger('click')
    await flushPromises()
    expect(w.findAll('.agent-card')).toHaveLength(1)
    expect(w.find('h1').text()).toBe('Approvals (1)')
  })

  it('approves a dangerous bulk with every hash once the confirmation is accepted', async () => {
    const items = [
      approvalOf('a1', { risk: 'destructive', args_hash: 'h1' }),
      approvalOf('a2', { risk: 'outward', args_hash: 'h2' }),
      approvalOf('a3', { args_hash: 'h3' })
    ]
    const { w, server, platform } = await setup(
      serve({ pending: items }, {}, (c) =>
        c.path === '/approvals/bulk-decision' ? json({ approvals: items }) : undefined
      )
    )
    await button(w, 'Approve all 3')!.trigger('click')
    await flushPromises()
    expect(platform.confirm).toHaveBeenCalledTimes(1)
    const bulk = server.calls.filter((c) => c.path === '/approvals/bulk-decision')
    expect(bulk).toHaveLength(1)
    expect(bulk[0].body).toEqual({
      decision: 'approve',
      items: [
        { id: 'a1', args_hash: 'h1' },
        { id: 'a2', args_hash: 'h2' },
        { id: 'a3', args_hash: 'h3' }
      ]
    })
  })

  it('numbers the dangerous items of a bulk confirmation and lists at most ten', async () => {
    const items = Array.from({ length: 12 }, (_, i) =>
      approvalOf('d' + i, { tool: 'files.delete', risk: 'destructive', preview: { paths: ['/f' + i] } })
    )
    const { w, platform } = await setup(serve({ pending: items }))
    platform.confirm.mockResolvedValueOnce(false)
    await button(w, 'Approve all 12')!.trigger('click')
    await flushPromises()
    const msg = platform.confirm.mock.calls[0][0].message
    expect(msg).toContain('[1] Tool: "files.delete" — Risk: Destructive — Affects: "/f0"')
    expect(msg).toContain('[10] Tool: "files.delete"')
    expect(msg).not.toContain('[11]')
    expect(msg).not.toContain('"/f10"')
    expect(msg).toContain('… and 2 more')
    expect(msg).not.toContain('\n')
  })

  it('names the task in the bulk button labels', async () => {
    const { w } = await setup(
      serve(
        {
          pending: [
            approvalOf('a1', { job_id: 'ja' }),
            approvalOf('a2', { job_id: 'ja' }),
            approvalOf('b1', { job_id: 'jb-12345678' }),
            approvalOf('b2', { job_id: 'jb-12345678' })
          ]
        },
        { ja: 'tidy up' }
      )
    )
    const labels = w
      .findAll('button')
      .filter((b) => b.text() === 'Approve all 2' || b.text() === 'Reject all 2')
      .map((b) => b.attributes('aria-label'))
    expect(labels).toEqual([
      'Approve all 2 actions of the task "tidy up"',
      'Reject all 2 actions of the task "tidy up"',
      'Approve all 2 actions of task jb-12345',
      'Reject all 2 actions of task jb-12345'
    ])
  })

  it('looks a failed goal up again only after a minute, on a later refresh', async () => {
    let fail = true
    const { w, server, store, platform } = await setup(
      serve({ pending: [approvalOf('a1', { job_id: 'ja' })] }, {}, (c) =>
        c.path === '/jobs/ja' ? (fail ? apiErr(503, 'unavailable') : json(jobOf('ja', 'later goal'))) : undefined
      )
    )
    expect(server.count('GET', '/jobs/ja')).toBe(1)
    fail = false
    await store.refreshApprovals()
    await flushPromises()
    expect(server.count('GET', '/jobs/ja')).toBe(1)
    platform.now.mockReturnValue(Date.UTC(2026, 0, 1, 12, 1, 1))
    await store.refreshApprovals()
    await flushPromises()
    expect(server.count('GET', '/jobs/ja')).toBe(2)
    expect(w.find('.agent-group-goal').text()).toContain('later goal')
  })

  it('updates a card in the history once the user confirmed they checked it', async () => {
    const u1 = approvalOf('u1', { state: 'unknown', needs_verification: true, args: { path: '/Docs/x.txt' } })
    const lists = { verify: [u1] }
    const { w } = await setup(
      serve(lists, {}, (c) => {
        if (c.path === '/approvals' && c.query.get('state') === 'all') return json({ approvals: [u1], next_cursor: null })
        if (c.method !== 'POST' || c.path !== '/approvals/u1/acknowledge') return undefined
        lists.verify = []
        return json({ ...u1, needs_verification: false, acknowledged_at: '2026-01-01T12:00:00Z' })
      })
    )
    await button(w, 'History')!.trigger('click')
    await flushPromises()
    const hist = () => w.find('.agent-history')
    expect(hist().find('.agent-card-verify').exists()).toBe(true)
    await w.find('.agent-verify').findAll('button').find((b) => b.text() === 'I checked')!.trigger('click')
    await flushPromises()
    expect(w.find('.agent-verify').exists()).toBe(false)
    expect(hist().findAll('.agent-card')).toHaveLength(1)
    expect(hist().find('.agent-card-verify').exists()).toBe(false)
    expect(hist().findAll('button').some((b) => b.text() === 'I checked')).toBe(false)
  })

  it('lists every action the server says needs verification, without scanning the history', async () => {
    const odd = approvalOf('x1', {
      state: 'executed',
      needs_verification: true,
      args: { path: '/Docs/odd.txt' },
      outcome: { state: 'unknown', summary: '', reason: 'The stored outcome is unreadable.', diff: '' }
    })
    const { w, server } = await setup(serve({ verify: [odd] }))
    expect(server.calls.some((c) => c.query.get('state') === 'executed' || c.query.get('state') === 'failed')).toBe(false)
    const verify = w.find('.agent-verify')
    expect(verify.findAll('.agent-card')).toHaveLength(1)
    expect(verify.text()).toContain('/Docs/odd.txt')
  })

  it('removes an action from the list once the user confirmed they checked it', async () => {
    const lists = {
      verify: [
        approvalOf('u1', { state: 'unknown', needs_verification: true, args: { path: '/Docs/x.txt' } }),
        approvalOf('u2', { state: 'unknown', needs_verification: true, args: { path: '/Docs/y.txt' } })
      ]
    }
    const { w, server, platform } = await setup(
      serve(lists, {}, (c) => {
        if (c.method !== 'POST' || c.path !== '/approvals/u1/acknowledge') return undefined
        lists.verify = lists.verify.filter((a) => a.id !== 'u1')
        return json(approvalOf('u1', { state: 'unknown', acknowledged_at: '2026-01-01T12:00:00Z' }))
      })
    )
    expect(w.findAll('.agent-verify .agent-card')).toHaveLength(2)
    await w.findAll('.agent-verify .agent-card')[0].findAll('button').find((b) => b.text() === 'I checked')!.trigger('click')
    await flushPromises()
    expect(server.calls.some((c) => c.path === '/approvals/u1/acknowledge')).toBe(true)
    expect(platform.notify).toHaveBeenCalledWith('success', 'Marked as checked')
    const cards = w.findAll('.agent-verify .agent-card')
    expect(cards).toHaveLength(1)
    expect(cards[0].text()).toContain('/Docs/y.txt')
  })

  it('does not say that nothing needs attention while actions must be verified', async () => {
    const { w } = await setup(
      serve({
        verify: [
          approvalOf('u1', {
            state: 'unknown',
            needs_verification: true,
            outcome: { state: 'unknown', summary: '', reason: '', diff: '' }
          })
        ]
      })
    )
    expect(w.text()).not.toContain('Nothing needs your approval')
    expect(w.text()).toContain('No other actions are waiting for your decision')
  })

  it('keeps "Load more" after an empty history page that has a cursor', async () => {
    const { w, server } = await setup(
      serve({}, {}, (c) => {
        if (c.query.get('state') !== 'all') return undefined
        if (!c.query.has('cursor')) return json({ approvals: [], next_cursor: 'k1' })
        return json({ approvals: [approvalOf('h1', { state: 'rejected' })], next_cursor: null })
      })
    )
    await button(w, 'History')!.trigger('click')
    await flushPromises()
    expect(w.find('.agent-history').text()).not.toContain('No decided approvals yet')
    await button(w, 'Load more')!.trigger('click')
    await flushPromises()
    expect(server.calls.filter((c) => c.query.get('cursor') === 'k1')).toHaveLength(1)
    expect(w.find('.agent-history').findAll('.agent-card')).toHaveLength(1)
  })

  it('shows the spinner, not the empty state, after the store was reset', async () => {
    let release!: (r: Response) => void
    let hang = false
    const { w, store, platform } = await setup(
      serve({}, {}, (c) =>
        hang && isPendingList(c)
          ? new Promise<Response>((r) => (release = r))
          : undefined
      )
    )
    expect(w.text()).toContain('Nothing needs your approval')
    hang = true
    store.stop()
    store.start({ platform, gettext: (s) => s, createEvents: () => ({ start() {}, stop() {} }) })
    await flushPromises()
    expect(w.text()).not.toContain('Nothing needs your approval')
    expect(w.find('.agent-pending [data-stub=OcSpinner]').exists()).toBe(true)
    release(json({ approvals: [], next_cursor: null }))
    await flushPromises()
    expect(w.text()).toContain('Nothing needs your approval')
  })

  it('takes the count in the title from the status when the list is cut off', async () => {
    const { w, store } = await setup(serve({ pending: [approvalOf('a1'), approvalOf('a2')] }))
    expect(w.find('h1').text()).toBe('Approvals (2)')
    store.status = { ...store.status!, pending_approvals: 345 }
    store.approvals = { ...store.approvals, complete: false }
    await flushPromises()
    expect(w.find('h1').text()).toBe('Approvals (345)')
    // never below what is shown, even with an older status
    store.status = { ...store.status!, pending_approvals: 1 }
    await flushPromises()
    expect(w.find('h1').text()).toBe('Approvals (2)')
  })

  it('says when more approvals exist than are shown', async () => {
    const { w, store } = await setup(serve({ pending: [approvalOf('a1')] }))
    store.approvals = { ...store.approvals, complete: false }
    await flushPromises()
    expect(w.text()).toContain('More approvals are waiting than are shown here')
  })
})

describe('Approvals during an outage', () => {
  it('keeps the approvals and shows no inline error while the service is down', async () => {
    let fail = false
    const { w, store } = await setup(
      serve({ pending: [approvalOf('a1')] }, {}, (c) =>
        fail && (c.path === '/approvals' || c.path === '/status') ? gatewayErr() : undefined
      )
    )
    fail = true
    await store.refreshApprovals()
    await flushPromises()
    expect(store.serviceDown).toBe(true)
    expect(w.find('[role=alert]').exists()).toBe(false)
    expect(w.findAll('.agent-card')).toHaveLength(1)
  })

  it('shows exactly one error card with no data', async () => {
    const { w } = await setup(
      serve({ pending: [approvalOf('a1')] }, {}, (c) => ((c.path === '/approvals' || c.path === '/status') ? gatewayErr() : undefined))
    )
    expect(w.findAll('[role=alert]')).toHaveLength(1)
    expect(w.find('[role=alert] [data-stub=OcIcon]').attributes('data-icon')).toBe('wifi-off')
  })

  it('shows an empty state with an icon', async () => {
    const { w } = await setup(serve({ pending: [] }))
    expect(w.find('.agent-approvals-empty [data-stub=OcIcon]').attributes('data-icon')).toBe('checkbox-circle')
  })

  describe('focusing one approval (?approval=)', () => {
    const focusedId = () => (document.activeElement as HTMLElement | null)?.dataset.approvalId

    it('scrolls to a listed approval and focuses it', async () => {
      const { w } = await setup(serve({ pending: [approvalOf('a1'), approvalOf('a2')] }), { approval: 'a2' })
      await flushPromises()
      expect(focusedId()).toBe('a2')
      expect(w.find('.agent-approvals-focus').exists()).toBe(false)
      // highlighted until the focus leaves it
      const card = w.find('[data-approval-id="a2"]')
      expect(card.classes()).toContain('agent-card--focused')
      expect(w.find('[data-approval-id="a1"]').classes()).not.toContain('agent-card--focused')
      await card.trigger('focusout', { relatedTarget: null })
      expect(w.find('[data-approval-id="a2"]').classes()).not.toContain('agent-card--focused')
    })

    it('fetches an approval that is not listed and shows it first', async () => {
      const { w, server } = await setup(
        serve({ pending: [approvalOf('a1')] }, {}, (c) =>
          c.path === '/approvals/a9' ? json(approvalOf('a9', { state: 'executed' })) : undefined
        ),
        { approval: 'a9' }
      )
      await flushPromises()
      expect(server.count('GET', '/approvals/a9')).toBe(1)
      expect(w.find('.agent-approvals-focus [data-approval-id="a9"]').exists()).toBe(true)
      expect(focusedId()).toBe('a9')
    })

    it('reads a fetched approval again once it is decided there', async () => {
      let state = 'pending'
      const { w, server } = await setup(
        serve({ pending: [] }, {}, (c) =>
          c.method === 'GET' && c.path === '/approvals/a9'
            ? json(approvalOf('a9', { state }))
            : c.path === '/approvals/a9/decision'
              ? ((state = 'approved'), json(approvalOf('a9', { state: 'approved' })))
              : undefined
        ),
        { approval: 'a9' }
      )
      await flushPromises()
      expect(button(w, 'Approve')).toBeDefined()
      await button(w, 'Approve')!.trigger('click')
      await flushPromises()
      expect(server.count('GET', '/approvals/a9')).toBe(2)
      expect(button(w, 'Approve')).toBeUndefined()
      expect(w.find('.agent-approvals-focus').text()).toContain('Approved, waiting to run')
      // the pressed button is gone: the focus goes back to the card
      expect(focusedId()).toBe('a9')
    })

    it('reads the approval shown on its own again when the approvals change, so it never shows stale buttons', async () => {
      let a9 = approvalOf('a9')
      const { w, store, server } = await setup(
        serve({ pending: [] }, {}, (c) => (c.method === 'GET' && c.path === '/approvals/a9' ? json(a9) : undefined)),
        { approval: 'a9' }
      )
      await flushPromises()
      expect(button(w, 'Approve')).toBeDefined()
      ;(document.activeElement as HTMLElement).blur()
      // decided elsewhere (another tab, the chat)
      a9 = approvalOf('a9', { state: 'rejected', outcome: { state: 'rejected', summary: '', reason: '', diff: '' } })
      await store.refreshApprovals()
      await flushPromises()
      expect(server.count('GET', '/approvals/a9')).toBe(2)
      expect(button(w, 'Approve')).toBeUndefined()
      // a background reread does not move the focus
      expect(focusedId()).toBeUndefined()
      // a settled one that cannot change any more is not read again
      await store.refreshApprovals()
      await flushPromises()
      expect(server.count('GET', '/approvals/a9')).toBe(2)
    })

    it('moves the focus to the listed card when the one read on its own goes', async () => {
      const pending: Approval[] = []
      const { w, store } = await setup(
        serve({ pending }, {}, (c) => (c.method === 'GET' && c.path === '/approvals/a7' ? json(approvalOf('a7')) : undefined)),
        { approval: 'a7' }
      )
      await flushPromises()
      expect(w.find('.agent-approvals-focus [data-approval-id="a7"]').exists()).toBe(true)
      expect(focusedId()).toBe('a7')
      pending.push(approvalOf('a7'))
      await store.refreshApprovals()
      await flushPromises()
      expect(w.find('.agent-approvals-focus').exists()).toBe(false)
      expect(focusedId()).toBe('a7')
      expect(document.activeElement?.closest('.agent-pending')).not.toBeNull()
    })

    it('reads the approval again after a failure other than not found', async () => {
      let fail = true
      const pending: Approval[] = []
      const { w, store, server } = await setup(
        serve({ pending }, {}, (c) =>
          c.method === 'GET' && c.path === '/approvals/a8' ? (fail ? apiErr(503, 'unavailable') : json(approvalOf('a8'))) : undefined
        ),
        { approval: 'a8' }
      )
      await flushPromises()
      expect(w.find('.agent-approvals-focus .agent-notice').exists()).toBe(true)
      fail = false
      await store.refreshApprovals()
      await flushPromises()
      expect(server.count('GET', '/approvals/a8')).toBe(2)
      expect(w.find('.agent-approvals-focus [data-approval-id="a8"]').exists()).toBe(true)
    })

    it('drops the error once a list holds the approval', async () => {
      const pending: Approval[] = []
      const { w, store } = await setup(serve({ pending }), { approval: 'a5' })
      await flushPromises()
      expect(w.find('.agent-approvals-focus').text()).toBe('This approval no longer exists.')
      pending.push(approvalOf('a5'))
      await store.refreshApprovals()
      await flushPromises()
      expect(w.find('.agent-approvals-focus').exists()).toBe(false)
      expect((document.activeElement as HTMLElement | null)?.dataset.approvalId).toBe('a5')
    })

    it('does not focus again when only another part of the query changes', async () => {
      const a1 = approvalOf('a1', { job_id: 'j1' })
      const { w } = await setup(serve({ pending: [a1, approvalOf('a2', { job_id: 'j2' })] }), { approval: 'a1' })
      await flushPromises()
      expect(focusedId()).toBe('a1')
      ;(document.activeElement as HTMLElement).blur()
      await w.setProps({ approval: 'a1', job: 'j1' })
      await flushPromises()
      expect(focusedId()).toBeUndefined()
    })

    it('focuses again on every navigation to an approval', async () => {
      const { w } = await setup(serve({ pending: [approvalOf('a1'), approvalOf('a2')] }), { approval: 'a2' })
      await flushPromises()
      expect(focusedId()).toBe('a2')
      ;(document.activeElement as HTMLElement).blur()
      await w.setProps({ approval: undefined })
      await w.setProps({ approval: 'a2' })
      await flushPromises()
      expect(focusedId()).toBe('a2')
    })

    it('shows the opened approval once, also when the history lists it', async () => {
      const done = approvalOf('a9', { state: 'executed' })
      const { w } = await setup(
        serve({ pending: [] }, {}, (c) => {
          if (c.method === 'GET' && c.path === '/approvals/a9') return json(done)
          if (c.method === 'GET' && c.path === '/approvals' && c.query.get('state') === 'all')
            return json({ approvals: [done, approvalOf('h2', { state: 'rejected' })], next_cursor: null })
          return undefined
        }),
        { approval: 'a9' }
      )
      await flushPromises()
      await w.find('#agent-history-toggle').trigger('click')
      await flushPromises()
      expect(w.findAll('[data-approval-id="a9"]')).toHaveLength(1)
      expect(w.find('#agent-history-body [data-approval-id="h2"]').exists()).toBe(true)
      expect(document.activeElement?.closest('.agent-approvals-focus')).not.toBeNull()
    })

    it('scrolls the opened approval to the middle, clear of the sticky header', async () => {
      const calls: unknown[] = []
      const orig = HTMLElement.prototype.scrollIntoView
      HTMLElement.prototype.scrollIntoView = function (o?: boolean | ScrollIntoViewOptions) {
        calls.push(o)
      }
      try {
        await setup(serve({ pending: [approvalOf('a1')] }), { approval: 'a1' })
        await flushPromises()
        expect(calls).toEqual([{ block: 'center' }])
      } finally {
        HTMLElement.prototype.scrollIntoView = orig
      }
    })

    it('says so when the approval does not exist', async () => {
      const { w } = await setup(serve({}), { approval: 'gone' })
      await flushPromises()
      expect(w.find('.agent-approvals-focus').text()).toBe('This approval no longer exists.')
    })
  })
})
