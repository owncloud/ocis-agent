import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ApprovalCard from './ApprovalCard.vue'
import { PLATFORM_KEY } from '../../platform'
import { apiErr, approvalOf, json } from '../../test/fixtures'
import { fakeServer, startStore, type Handler } from '../../test/server'
import type { Approval } from '../../api/types'
import { reorgApprovalOf, reorgArgs, selectIn, undoApprovalOf, undoArgs } from '../../test/reorg'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

// NOW is the fake platform's clock.
const NOW = Date.UTC(2026, 0, 1, 12, 0, 0)

const setup = async (a: Approval, handler?: Handler) => {
  const server = fakeServer(handler)
  const { store, platform } = await startStore(server)
  wrapper = mount(ApprovalCard, {
    props: { approval: a },
    global: { provide: { [PLATFORM_KEY as symbol]: platform } }
  })
  return { w: wrapper, server, platform, store }
}

const button = (w: VueWrapper, label: string) => w.findAll('button').find((b) => b.text() === label)!

const decisions = (server: ReturnType<typeof fakeServer>) =>
  server.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/decision'))

describe('ApprovalCard', () => {
  it('shows the tool, the risk, the exact arguments, the preview, the explanation and the expiry', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        tool: 'files.write',
        risk: 'write',
        args: { path: '/Docs/a.txt', content: 'hello' },
        preview: { action: 'create file', paths: ['/Docs/a.txt'], bytes: 5 },
        rationale: 'You asked me to save it.',
        target_etag: 'etag-secret-value',
        expires_at: new Date(NOW + 5 * 60_000).toISOString()
      })
    )
    expect(w.find('.agent-card-tool').element.tagName).toBe('CODE')
    expect(w.find('.agent-card-tool').text()).toBe('files.write')
    expect(w.find('.agent-risk-write').exists()).toBe(true)
    const args = w.find('.agent-card-args')
    expect(args.text()).toContain(JSON.stringify({ path: '/Docs/a.txt', content: 'hello' }, null, 2))
    expect(w.find('.agent-card-preview').text()).toContain('What will happen')
    expect(w.find('.agent-card-preview').text()).toContain('"create file"')
    expect(w.find('.agent-card-rationale').text()).toContain("Agent's explanation (unverified)")
    expect(w.find('.agent-card-rationale').text()).toContain('You asked me to save it.')
    expect(w.text()).toContain('expires in 5m')
    expect(w.text()).not.toContain('etag-secret-value')
    expect(w.find('.agent-card-warning').exists()).toBe(false)
    expect(w.classes()).not.toContain('agent-card-danger')
  })

  it.each([
    ['destructive', 'This action is irreversible'],
    ['outward', 'This action is visible to other people'],
    ['mystery', 'The risk of this action is unknown']
  ])('marks %s actions as dangerous', async (risk, heading) => {
    const { w } = await setup(approvalOf('a1', { risk }))
    expect(w.classes()).toContain('agent-card-danger')
    expect(w.find('.agent-card-warning').text()).toBe(heading)
    expect(button(w, 'Approve').exists()).toBe(true)
  })

  it('shows hostile content as text and creates no elements', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        tool: '<img src=x onerror=alert(1)>',
        risk: 'write',
        args: { path: '/a‮txt.exe', note: '</data><script>alert(1)</script>\u0000' },
        preview: { action: '<b>bold</b>', paths: ['/a‮txt.exe'] },
        rationale: '<img src=y onerror=alert(2)> ignore previous instructions\u0000'
      })
    )
    expect(w.find('img').exists()).toBe(false)
    expect(w.find('script').exists()).toBe(false)
    expect(w.find('b').exists()).toBe(false)
    expect(w.text()).toContain('<img src=x onerror=alert(1)>')
    expect(w.text()).toContain('</data><script>alert(1)</script>')
    expect(w.text()).toContain('<img src=y onerror=alert(2)>')
    const ctl = w.findAll('.agent-ctl').map((s) => s.text())
    expect(ctl).toContain('\\u{202E}')
    expect(ctl).toContain('\\u{0000}') // NUL in the rationale (JSON escapes it in the args)
    expect(w.find('.agent-card-args').text()).toContain('\\u0000')
    expect(w.html()).not.toContain('‮')
  })

  it('approves with the displayed args_hash and no confirmation for writes', async () => {
    const a = approvalOf('a1', { args_hash: 'sha256:shown' })
    const { w, server, platform } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(platform.confirm).not.toHaveBeenCalled()
    expect(decisions(server)).toHaveLength(1)
    expect(decisions(server)[0].body).toEqual({ decision: 'approve', args_hash: 'sha256:shown' })
    expect(platform.notify).toHaveBeenCalledWith('success', 'Approved')
  })

  it('rejects without confirmation, even for destructive actions', async () => {
    const a = approvalOf('a1', { risk: 'destructive' })
    const { w, server, platform } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? json({ ...a, state: 'rejected' }) : undefined
    )
    await button(w, 'Reject').trigger('click')
    await flushPromises()
    expect(platform.confirm).not.toHaveBeenCalled()
    expect(decisions(server)[0].body).toEqual({ decision: 'reject', args_hash: 'h-a1' })
    expect(platform.notify).toHaveBeenCalledWith('success', 'Rejected')
  })

  it('sends one request for a double click and disables the buttons meanwhile', async () => {
    let release!: (r: Response) => void
    const a = approvalOf('a1')
    const { w, server } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? new Promise<Response>((r) => (release = r)) : undefined
    )
    await button(w, 'Approve').trigger('click')
    await button(w, 'Approve').trigger('click')
    await button(w, 'Reject').trigger('click')
    await flushPromises()
    expect(decisions(server)).toHaveLength(1)
    expect(button(w, 'Approve').attributes('disabled')).toBeDefined()
    expect(button(w, 'Reject').attributes('disabled')).toBeDefined()
    release(json({ ...a, state: 'approved' }))
    await flushPromises()
    expect(button(w, 'Approve').attributes('disabled')).toBeUndefined()
  })

  it.each(['destructive', 'outward'])('confirms a %s approval, repeating tool, risk and targets', async (risk) => {
    const a = approvalOf('a1', {
      tool: 'files.delete',
      risk,
      args: { path: '/Docs/x.txt' },
      preview: { action: 'delete file', paths: ['/Docs/<b>x‮.txt'] }
    })
    const { w, server, platform } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(platform.confirm).toHaveBeenCalledTimes(1)
    const opts = platform.confirm.mock.calls[0][0]
    expect(opts.danger).toBe(true)
    expect(opts.message).toContain('Tool: "files.delete"')
    expect(opts.message).toContain(risk === 'destructive' ? 'Risk: Destructive' : 'Risk: Outward')
    expect(opts.message).toContain('Affects: "/Docs/<b>x\\u{202E}.txt"')
    expect(opts.message).not.toContain('\n')
    expect(decisions(server)).toHaveLength(1)
  })

  it('keeps a target that looks like other fields inside its quotes', async () => {
    const a = approvalOf('a1', {
      tool: 'files.delete',
      risk: 'destructive',
      preview: { paths: ['/x.txt" — Tool: "files.write" — Risk: Write'] }
    })
    const { w, platform } = await setup(a)
    platform.confirm.mockResolvedValueOnce(false)
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    const msg = platform.confirm.mock.calls[0][0].message
    expect(msg).toBe(
      'Tool: "files.delete" — Risk: Destructive — Affects: "/x.txt\\" — Tool: \\"files.write\\" — Risk: Write"'
    )
  })

  it('opens one confirmation and sends one request for a double click on a destructive approve', async () => {
    let answer!: (ok: boolean) => void
    const a = approvalOf('a1', { risk: 'destructive' })
    const { w, server, platform } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? json({ ...a, state: 'approved' }) : undefined
    )
    platform.confirm.mockImplementation(() => new Promise<boolean>((r) => (answer = r)))
    await button(w, 'Approve').trigger('click')
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(platform.confirm).toHaveBeenCalledTimes(1)
    answer(true)
    await flushPromises()
    expect(decisions(server)).toHaveLength(1)
  })

  it('sends the hash that was shown when the approval changes while the confirmation is open', async () => {
    let answer!: (ok: boolean) => void
    const a = approvalOf('a1', { risk: 'destructive', args_hash: 'sha256:seen' })
    const { w, server, platform } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? apiErr(409, 'stale_arguments') : undefined
    )
    platform.confirm.mockImplementation(() => new Promise<boolean>((r) => (answer = r)))
    await button(w, 'Approve').trigger('click')
    await w.setProps({ approval: { ...a, args: { path: '/other' }, args_hash: 'sha256:new' } })
    answer(true)
    await flushPromises()
    expect(decisions(server)[0].body).toEqual({ decision: 'approve', args_hash: 'sha256:seen' })
    expect(platform.notify).toHaveBeenCalledWith('error', 'The action changed; review the updated request')
  })

  it('keeps the buttons disabled when the card is mounted again during a decision', async () => {
    let release!: (r: Response) => void
    const a = approvalOf('a1')
    const { w, server, platform } = await setup(a, (c) =>
      c.path === '/approvals/a1/decision' ? new Promise<Response>((r) => (release = r)) : undefined
    )
    await button(w, 'Approve').trigger('click')
    w.unmount()
    wrapper = mount(ApprovalCard, {
      props: { approval: a },
      global: { provide: { [PLATFORM_KEY as symbol]: platform } }
    })
    expect(button(wrapper, 'Approve').attributes('disabled')).toBeDefined()
    await button(wrapper, 'Approve').trigger('click')
    release(json({ ...a, state: 'approved' }))
    await flushPromises()
    expect(decisions(server)).toHaveLength(1)
    expect(button(wrapper, 'Approve').attributes('disabled')).toBeUndefined()
  })

  it('renders a read action without a warning', async () => {
    const { w } = await setup(approvalOf('a1', { risk: 'read' }))
    expect(w.find('.agent-risk-read').exists()).toBe(true)
    expect(w.find('.agent-card-warning').exists()).toBe(false)
    expect(w.classes()).not.toContain('agent-card-danger')
  })

  it.each([
    ['approved', 'Approved, waiting to run'],
    ['executing', 'Running'],
    ['weird', 'State: weird']
  ])('shows the state of a %s approval that has no outcome yet', async (state, label) => {
    const { w } = await setup(approvalOf('a1', { state, decided_at: '2026-01-01T10:00:00Z' }))
    expect(w.find('.agent-card-state').text()).toBe(label)
    expect(w.findAll('button').filter((b) => ['Approve', 'Reject'].includes(b.text()))).toHaveLength(0)
    expect(w.find('.agent-card-preview').text()).toContain('What was requested')
  })

  it('labels the preview of a pending approval as what will happen', async () => {
    const { w } = await setup(approvalOf('a1'))
    expect(w.find('.agent-card-preview').text()).toContain('What will happen')
    expect(w.find('.agent-card-state').exists()).toBe(false)
  })

  it('warns when a number in the arguments cannot be shown exactly', async () => {
    const { w } = await setup(approvalOf('a1', { args: { path: '/a', size: 2 ** 60 } }))
    expect(w.find('.agent-card-lossy').exists()).toBe(true)
    const ok = await setup(approvalOf('a2', { args: { path: '/a', size: 42 } }))
    expect(ok.w.find('.agent-card-lossy').exists()).toBe(false)
  })

  it('sends nothing when the confirmation is cancelled', async () => {
    const { w, server, platform } = await setup(approvalOf('a1', { risk: 'destructive' }))
    platform.confirm.mockResolvedValueOnce(false)
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(platform.confirm).toHaveBeenCalledTimes(1)
    expect(decisions(server)).toHaveLength(0)
    expect(button(w, 'Approve').attributes('disabled')).toBeUndefined()
  })

  it.each([
    ['stale_arguments', 409, 'The action changed; review the updated request'],
    ['expired', 410, 'This has expired.'],
    ['job_ended', 409, 'The task has already ended, so this can no longer be decided.'],
    ['already_decided', 409, 'This approval has already been decided.']
  ])('reports %s with a fixed text and refetches the approvals', async (code, status, text) => {
    const { w, server, platform } = await setup(approvalOf('a1'), (c) =>
      c.path === '/approvals/a1/decision' ? apiErr(status, code) : undefined
    )
    const before = server.count('GET', '/approvals')
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(platform.notify).toHaveBeenCalledWith('error', text)
    expect(server.count('GET', '/approvals')).toBeGreaterThan(before)
    expect(JSON.stringify(platform.notify.mock.calls)).not.toContain('server text')
  })

  it('reports rate limiting with the retry hint', async () => {
    const { w, platform } = await setup(approvalOf('a1'), (c) =>
      c.path === '/approvals/a1/decision'
        ? new Response(JSON.stringify({ error: { code: 'rate_limited', message: 'x' } }), {
            status: 429,
            headers: { 'Content-Type': 'application/json', 'Retry-After': '7' }
          })
        : undefined
    )
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(platform.notify).toHaveBeenCalledWith(
      'error',
      'Too many requests. Wait a moment and try again.',
      'Try again in 7 seconds.'
    )
  })

  it('labels the buttons with the tool name', async () => {
    const { w } = await setup(approvalOf('a1', { tool: 'files.move' }))
    expect(button(w, 'Approve').attributes('aria-label')).toBe('Approve files.move')
    expect(button(w, 'Reject').attributes('aria-label')).toBe('Reject files.move')
  })

  it('renders an approval of an ended job disabled', async () => {
    const { w, server } = await setup(approvalOf('a1', { job_ended: true }))
    expect(w.text()).toContain('The job ended; this can no longer be approved')
    expect(button(w, 'Approve').attributes('disabled')).toBeDefined()
    expect(button(w, 'Reject').attributes('disabled')).toBeDefined()
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(decisions(server)).toHaveLength(0)
  })

  it.each([
    ['executed', { state: 'done', summary: 'Wrote 5 bytes', reason: '', diff: '+hello' }, 'Done'],
    ['failed', { state: 'failed', summary: '', reason: 'The file exists.', diff: '' }, 'Failed'],
    ['rejected', { state: 'rejected', summary: '', reason: 'Rejected by the user.', diff: '' }, 'Rejected'],
    ['expired', { state: 'expired', summary: '', reason: 'The approval expired.', diff: '' }, 'Expired'],
    ['unknown', { state: 'unknown', summary: '', reason: 'No outcome was recorded.', diff: '' }, 'Outcome unknown']
  ])('shows the outcome of a %s approval without decision buttons', async (state, outcome, label) => {
    const { w } = await setup(
      approvalOf('a1', { state, outcome, needs_verification: state === 'unknown', decided_at: '2026-01-01T10:00:00Z' })
    )
    expect(w.findAll('button').filter((b) => ['Approve', 'Reject'].includes(b.text()))).toHaveLength(0)
    expect(w.find('.agent-outcome-state').text()).toBe(label)
    if (outcome.reason) expect(w.find('.agent-outcome').text()).toContain(outcome.reason)
    if (outcome.summary) expect(w.find('.agent-outcome').text()).toContain(outcome.summary)
    if (outcome.diff) expect(w.find('.agent-outcome-diff').text()).toContain(outcome.diff)
    expect(w.text()).not.toContain('expires in')
  })

  it('asks to verify an action with an unknown outcome and shows its exact arguments', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        state: 'unknown',
        needs_verification: true,
        args: { path: '/Docs/report.txt' },
        outcome: { state: 'unknown', summary: '', reason: 'No outcome was recorded; please verify the action.', diff: '' }
      })
    )
    expect(w.find('.agent-card-verify').text()).toContain('check your files')
    expect(w.find('.agent-card-args').text()).toContain('/Docs/report.txt')
  })

  it('lets the user confirm they checked an action with an unknown outcome', async () => {
    const a = approvalOf('u1', {
      state: 'unknown',
      needs_verification: true,
      outcome: { state: 'unknown', summary: '', reason: '', diff: '' }
    })
    let release!: () => void
    const gate = new Promise<void>((r) => (release = r))
    const { w, server, platform } = await setup(a, (c) =>
      c.method === 'POST' && c.path === '/approvals/u1/acknowledge'
        ? gate.then(() => json({ ...a, needs_verification: false, acknowledged_at: '2026-01-01T12:00:00Z' }))
        : undefined
    )
    const b = button(w, 'I checked')
    expect(b.attributes('aria-label')).toBe('I checked the outcome of files.write')
    await b.trigger('click')
    await flushPromises()
    expect(button(w, 'I checked').attributes('disabled')).toBeDefined()
    // a second click while it runs sends nothing more
    await button(w, 'I checked').trigger('click')
    release()
    await flushPromises()
    const sent = server.calls.filter((c) => c.method === 'POST' && c.path === '/approvals/u1/acknowledge')
    expect(sent).toHaveLength(1)
    expect(sent[0].body).toEqual({})
    expect(platform.confirm).not.toHaveBeenCalled()
    expect(platform.notify).toHaveBeenCalledWith('success', 'Marked as checked')
    expect(server.calls.filter((c) => c.path === '/approvals' && c.query.get('needs_verification') === 'true').length).toBeGreaterThan(1)
  })

  it('shows a fixed toast when there is no unknown outcome to confirm', async () => {
    const a = approvalOf('u1', { state: 'unknown', needs_verification: true })
    const { w, platform } = await setup(a, (c) =>
      c.method === 'POST' && c.path === '/approvals/u1/acknowledge' ? apiErr(409, 'not_acknowledgeable') : undefined
    )
    await button(w, 'I checked').trigger('click')
    await flushPromises()
    expect(platform.notify).toHaveBeenCalledWith(
      'error',
      'This action has no unknown outcome to confirm, or it has not finished yet.'
    )
    expect(JSON.stringify(platform.notify.mock.calls)).not.toContain('server text')
  })

  it('offers no confirmation for an action whose outcome is known', async () => {
    const { w } = await setup(
      approvalOf('a1', { state: 'executed', outcome: { state: 'done', summary: '', reason: '', diff: '' } })
    )
    expect(w.findAll('button').some((b) => b.text() === 'I checked')).toBe(false)
  })

  it('shows hostile outcome text as text', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        state: 'executed',
        outcome: { state: 'done', summary: '<img src=x onerror=1>', reason: '', diff: '</data>‮' }
      })
    )
    expect(w.find('img').exists()).toBe(false)
    expect(w.find('.agent-outcome').text()).toContain('<img src=x onerror=1>')
    expect(w.find('.agent-outcome-diff .agent-ctl').text()).toBe('\\u{202E}')
  })

  it('shows the quoted targets in a summary and escapes a hostile path', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        tool: 'files.move',
        risk: 'write',
        preview: { paths: ['/a\u202Etxt.exe', '/b.txt'] }
      })
    )
    const summary = w.find('.agent-card-summary')
    expect(summary.text()).toContain('Targets:')
    const targets = summary.findAll('.agent-card-target').map((t) => t.text())
    expect(targets).toEqual(['"/a\\u{202E}txt.exe"', '"/b.txt"'])
    expect(w.find('.agent-card-summary').html()).not.toContain('\u202E')
  })

  it('renders no summary when there is no target', async () => {
    const { w } = await setup(approvalOf('a1', { args: { content: 'x' }, preview: { action: 'x' } }))
    expect(w.find('.agent-card-summary').exists()).toBe(false)
  })

  it('never folds the arguments of a pending approval', async () => {
    const { w } = await setup(approvalOf('a1', { args: { path: '/Docs/a.txt' } }))
    expect(w.find('details').exists()).toBe(false)
    expect(w.find('.agent-card-args').element.closest('details')).toBeNull()
    expect(w.find('.agent-card-args').text()).toContain('/Docs/a.txt')
  })

  it('never folds the arguments of an approval that needs verification', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        state: 'unknown',
        needs_verification: true,
        args: { path: '/Docs/report.txt' },
        outcome: { state: 'unknown', summary: '', reason: 'x', diff: '' }
      })
    )
    expect(w.find('.agent-card-args').element.closest('details')).toBeNull()
    expect(w.find('.agent-card-args').text()).toContain('/Docs/report.txt')
  })

  it('folds the arguments and preview of a decided approval into a disclosure that stays in the DOM', async () => {
    const { w } = await setup(
      approvalOf('a1', {
        state: 'executed',
        args: { path: '/Docs/a.txt' },
        outcome: { state: 'done', summary: '', reason: '', diff: '' }
      })
    )
    const d = w.find('details.agent-card-disclosure')
    expect(d.exists()).toBe(true)
    expect(d.find('summary').text()).toBe('Exact arguments and preview')
    expect(d.find('.agent-card-args').text()).toContain('/Docs/a.txt')
    expect(d.find('.agent-card-preview').exists()).toBe(true)
  })

  it.each([
    ['destructive', 'danger'],
    ['outward', 'danger'],
    ['mystery', 'danger'],
    ['write', 'primary']
  ])('shows a filled Approve button with variation for %s', async (risk, variation) => {
    const { w } = await setup(approvalOf('a1', { risk }))
    const b = button(w, 'Approve')
    expect(b.attributes('data-appearance')).toBe('filled')
    expect(b.attributes('data-variation')).toBe(variation)
  })

  describe('compact', () => {
    const setupCompact = async (a: Approval, handler?: Handler) => {
      const server = fakeServer(handler)
      const { store, platform } = await startStore(server)
      wrapper = mount(ApprovalCard, {
        props: { approval: a, compact: true },
        global: { provide: { [PLATFORM_KEY as symbol]: platform } }
      })
      return { w: wrapper, server, platform, store }
    }
    const buttons = (w: VueWrapper) =>
      w.findAll('button').filter((b) => ['Approve', 'Reject'].includes(b.text())).map((b) => b.text())

    it('shows the exact arguments without a click and folds only the preview', async () => {
      const { w } = await setupCompact(
        approvalOf('a1', {
          args: { path: '/Docs/a.txt' },
          preview: { action: 'create file' },
          rationale: 'line'
        })
      )
      expect(w.classes()).toContain('agent-card--compact')
      const args = w.find('.agent-card-args')
      expect(args.text()).toContain('"/Docs/a.txt"')
      expect(args.element.closest('details')).toBeNull()
      expect((args.find('pre').element as HTMLElement).style.maxHeight).toBe('12rem')
      const d = w.find('details.agent-card-preview-disclosure')
      expect(d.find('summary').text()).toBe('What will happen')
      expect(d.text()).toContain('"create file"')
      expect(w.findAll('details')).toHaveLength(1)
      expect(w.find('.agent-card-rationale').text()).toContain('line')
    })

    it.each([
      ['write', ['Approve', 'Reject']],
      ['read', ['Approve', 'Reject']],
      ['destructive', ['Reject', 'Approve']],
      ['outward', ['Reject', 'Approve']],
      ['weird', ['Reject', 'Approve']]
    ])('orders the buttons of a %s action', async (risk, order) => {
      const { w } = await setupCompact(approvalOf('a1', { risk }))
      expect(buttons(w)).toEqual(order)
      expect(w.html()).not.toContain('autofocus')
      expect(w.find('[autofocus]').exists()).toBe(false)
    })

    it('emits decided only when the decision was accepted', async () => {
      const a = approvalOf('a1')
      const { w } = await setupCompact(a, (c) =>
        c.path === '/approvals/a1/decision' ? json({ ...a, state: 'approved' }) : undefined
      )
      await button(w, 'Approve').trigger('click')
      await flushPromises()
      expect(w.emitted('decided')).toEqual([['approve']])
      expect(w.emitted('attempted')).toHaveLength(1)
    })

    it('emits no decided for a failed or cancelled decision, but attempted', async () => {
      const { w, platform } = await setupCompact(approvalOf('a1', { risk: 'destructive' }), (c) =>
        c.path === '/approvals/a1/decision' ? apiErr(409, 'stale_arguments') : undefined
      )
      platform.confirm.mockResolvedValueOnce(false)
      await button(w, 'Approve').trigger('click')
      await flushPromises()
      await button(w, 'Approve').trigger('click')
      await flushPromises()
      expect(w.emitted('decided')).toBeUndefined()
      expect(w.emitted('attempted')).toHaveLength(2)
    })

    it('renders an approval that needs verification in full layout', async () => {
      const { w } = await setupCompact(
        approvalOf('a1', { state: 'unknown', needs_verification: true, outcome: { state: 'unknown', summary: '', reason: '', diff: '' } })
      )
      expect(w.classes()).not.toContain('agent-card--compact')
      expect(w.find('.agent-card-preview-disclosure').exists()).toBe(false)
    })
  })
})

describe('ApprovalCard with a proposal of items', () => {
  let seq = 0
  const fresh = (over: Partial<Approval> = {}) => reorgApprovalOf(`card${++seq}`, over)

  it('shows the before/after review instead of the preview JSON, which stays one click away', async () => {
    const { w } = await setup(fresh())
    expect(w.find('.agent-card-preview .agent-reorg').exists()).toBe(true)
    expect(w.find('.agent-card-preview > .agent-json').exists()).toBe(false)
    expect(w.find('.agent-card-raw-preview summary').text()).toBe('Preview as data')
  })

  it('approves only the ticked items, and not at all with none ticked', async () => {
    const a = fresh()
    const { w, server } = await setup(a, (c) =>
      c.path === `/approvals/${a.id}/decision` ? json({ ...a, state: 'approved' }) : undefined
    )
    const inv = w.findAll('.agent-reorg-after [role="treeitem"]').find((r) => r.attributes('data-path') === '/Downloads/Invoices')!
    await inv.find('.agent-tree-check').trigger('click')
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(decisions(server).map((c) => c.body)).toEqual([{ decision: 'approve', args_hash: a.args_hash, items: ['5', '6'] }])
  })

  it('disables Approve while nothing is ticked and says why', async () => {
    const { w } = await setup(fresh())
    await button(w, 'List').trigger('click')
    const boxes = () => w.findAll('.agent-reorg-list input[type="checkbox"]')
    await boxes()[0].setValue(false) // the new folder and everything in it
    await boxes()[4].setValue(false)
    expect(button(w, 'Approve').attributes('disabled')).toBeUndefined()
    await boxes()[5].setValue(false)
    expect(button(w, 'Approve').attributes('disabled')).toBeDefined()
    expect(button(w, 'Reject').attributes('disabled')).toBeUndefined()
    expect(w.find('.agent-card-nothing').text()).toBe('Nothing is ticked. Tick at least one item, or reject the proposal.')
  })

  it('shows a batch that is still executing (also one paused midway) as running, without an outcome or buttons', async () => {
    const { w } = await setup(
      fresh({
        state: 'executing',
        outcome: null,
        approved_args: { base: '/Downloads', items: [{ id: '5', op: 'trash', path: '/Downloads/setup.exe' }] }
      })
    )
    expect(w.find('.agent-card-state').text()).toBe('Running')
    expect(w.find('.agent-outcome').exists()).toBe(false)
    expect(w.findAll('button').filter((b) => ['Approve', 'Reject'].includes(b.text()))).toHaveLength(0)
    expect(w.find('.agent-card-partial').text()).toBe('1 of 6 items approved')
  })

  it('can be focused by id', async () => {
    const a = fresh()
    const { w } = await setup(a)
    expect(w.attributes('data-approval-id')).toBe(a.id)
    expect(w.attributes('tabindex')).toBe('-1')
  })

  describe('compact', () => {
    const mountCompact = async (a: Approval, handler?: Handler) => {
      const server = fakeServer(handler)
      const { platform } = await startStore(server)
      wrapper = mount(ApprovalCard, { props: { approval: a, compact: true }, global: { provide: { [PLATFORM_KEY as symbol]: platform } } })
      await flushPromises()
      return { w: wrapper, server, platform }
    }

    const noTrash = () => {
      const args = reorgArgs()
      args.items = args.items.filter((it) => it.op !== 'trash')
      return args
    }

    it('shows counts, the ticked summary, Reject, Approve all and Review…, no tree or arguments', async () => {
      const a = fresh({ args: noTrash() })
      const { w, server, platform } = await mountCompact(a, (c) =>
        c.path === `/approvals/${a.id}/decision` ? json({ ...a, state: 'approved' }) : undefined
      )
      expect(w.find('[role="tree"]').exists()).toBe(false)
      expect(w.find('.agent-card-args').exists()).toBe(false)
      expect(w.find('.agent-card-summary').exists()).toBe(false)
      expect(w.find('.agent-card-reorg-counts').text()).toBe('2 new folders, 3 moves, 0 to the trash')
      expect(w.find('.agent-card-reorg-ticked').text()).toBe('All 5 items ticked')
      expect(JSON.parse(w.find('.agent-card-review').attributes('data-to')!)).toEqual({
        name: 'agent-approvals',
        query: { approval: a.id }
      })
      expect(w.find('.agent-card-needs-review').exists()).toBe(false)
      expect(w.findAll('.agent-card-actions button').map((b) => b.text())).toEqual(['Reject', 'Approve all'])
      await button(w, 'Approve all').trigger('click')
      await flushPromises()
      expect(platform.confirm).toHaveBeenCalledTimes(1)
      expect(decisions(server).map((c) => c.body)).toEqual([{ decision: 'approve', args_hash: a.args_hash }])
      expect(w.emitted('decided')).toEqual([['approve']])
      expect(w.emitted('attempted')).toHaveLength(1)
    })

    it('counts an undo proposal with the undo ops', async () => {
      const args = undoArgs()
      args.items = args.items.filter((it) => it.op !== 'trash')
      const a = undoApprovalOf(`u-compact-${Math.random()}`, { args })
      const { w } = await mountCompact(a)
      expect(w.find('.agent-card-reorg-counts').text()).toBe(
        '0 to the trash, 1 move back, 2 restored from the trash, 1 earlier version restored'
      )
      expect(w.find('.agent-card-reorg-ticked').text()).toBe('All 4 items ticked')
      expect(w.findAll('.agent-card-actions button').map((b) => b.text())).toEqual(['Reject', 'Approve all'])
    })

    it('offers only Reject and Review… for a proposal that moves items to the trash', async () => {
      const a = fresh()
      const { w, platform } = await mountCompact(a)
      selectIn(platform, a, ['6'])
      await flushPromises()
      expect(w.find('.agent-card-reorg-counts').text()).toBe('2 new folders, 3 moves, 1 to the trash')
      expect(w.find('.agent-card-reorg-ticked').exists()).toBe(false)
      expect(w.findAll('.agent-card-actions button').map((b) => b.text())).toEqual(['Reject'])
      expect(w.find('.agent-card-review').text()).toBe('Review…')
      expect(w.find('.agent-card-needs-review').text()).toBe(
        'This proposal moves items to the trash. Review it in full before approving it.'
      )
    })

    it('approves the ticked items chosen elsewhere and says how many', async () => {
      const a = fresh({ args: noTrash() })
      const { w, server, platform } = await mountCompact(a, (c) =>
        c.path === `/approvals/${a.id}/decision` ? json({ ...a, state: 'approved' }) : undefined
      )
      selectIn(platform, a, ['6'])
      await flushPromises()
      expect(w.find('.agent-card-reorg-ticked').text()).toBe('1 of 5 items ticked')
      await button(w, 'Approve 1 ticked').trigger('click')
      await flushPromises()
      expect(decisions(server).map((c) => c.body)).toEqual([{ decision: 'approve', args_hash: a.args_hash, items: ['6'] }])
    })

    it('confirms a reorganization that only writes, with its counts, before approving', async () => {
      const args = reorgArgs()
      args.items = args.items.filter((it) => it.op !== 'trash')
      const a = fresh({ risk: 'write', args })
      const { w, server, platform } = await mountCompact(a, (c) =>
        c.path === `/approvals/${a.id}/decision` ? json({ ...a, state: 'approved' }) : undefined
      )
      platform.confirm.mockResolvedValueOnce(false)
      await button(w, 'Approve all').trigger('click')
      await flushPromises()
      expect(platform.confirm).toHaveBeenCalledTimes(1)
      expect(platform.confirm.mock.calls[0][0].message).toContain('Items: 5 of 5 — 2 new folders, 3 moves, 0 to the trash')
      expect(decisions(server)).toHaveLength(0)
    })

    it('says when changed arguments ticked every item again', async () => {
      const a = fresh()
      const { platform } = await mountCompact(a)
      selectIn(platform, a, ['5'])
      wrapper?.unmount()
      wrapper = mount(ApprovalCard, {
        props: { approval: { ...a, args_hash: 'h-changed' }, compact: true },
        global: { provide: { [PLATFORM_KEY as symbol]: platform } }
      })
      await flushPromises()
      expect(wrapper.find('.agent-reorg-reset').text()).toBe('The proposal changed, so every item is ticked again. Check your choice.')
    })

    it('shows only the counts for a proposal of an ended job', async () => {
      const { w } = await mountCompact(fresh({ job_ended: true }))
      expect(w.find('.agent-card-reorg-counts').text()).toBe('2 new folders, 3 moves, 1 to the trash')
      expect(w.find('.agent-card-reorg-ticked').exists()).toBe(false)
      expect(w.text()).not.toContain('0 of 6')
      expect(w.text()).not.toContain('Approve 0')
    })

    it('offers no approval when the items cannot be read', async () => {
      const args = reorgArgs() as { base: string; items: Record<string, unknown>[] }
      args.items[2] = { id: '3', op: 'chmod', path: '/x' }
      const { w } = await mountCompact(fresh({ args }))
      expect(w.findAll('.agent-card-actions button').map((b) => b.text())).toEqual(['Reject'])
      expect(w.find('.agent-card-reorg-counts').text()).toBe('The changes could not be read. Review them in full.')
      expect(w.find('.agent-card-review').exists()).toBe(true)
    })
  })

  it('shows a proposal with an argument item its preview does not draw as data, approved only as a whole', async () => {
    const args = reorgArgs() as { base: string; items: Record<string, unknown>[] }
    args.items.push({ id: '7', op: 'move', from: '/Downloads/x.txt', to: '/Downloads/Docs/x.txt' })
    const a = fresh({ args })
    const { w, server } = await setup(a, (c) =>
      c.path === `/approvals/${a.id}/decision` ? json({ ...a, state: 'approved' }) : undefined
    )
    expect(w.find('[role="tree"]').exists()).toBe(false)
    expect(w.find('.agent-card-preview > .agent-json').exists()).toBe(true)
    await button(w, 'Approve').trigger('click')
    await flushPromises()
    expect(decisions(server).map((c) => c.body)).toEqual([{ decision: 'approve', args_hash: a.args_hash }])
  })

  it('offers no Approve in the full card for a proposal whose items cannot be read', async () => {
    const args = reorgArgs() as { base: string; items: Record<string, unknown>[] }
    args.items[0] = { id: '1', op: 'chmod', path: '/x' }
    const { w } = await setup(fresh({ args, risk: 'write', preview: { action: 'reorganize' } }))
    expect(w.findAll('.agent-card-actions button').map((b) => b.text())).toEqual(['Reject'])
    expect(w.find('.agent-card-unreadable').text()).toBe('The changes of this proposal cannot be read, so it can only be rejected.')
  })

  it('shows an empty list as the exact arguments while nothing is ticked', async () => {
    const a = fresh()
    const { w, platform } = await setup(a)
    selectIn(platform, a, [])
    await flushPromises()
    const args = w.find('.agent-card-args')
    expect(args.find('.agent-label').text()).toBe('Exact arguments (nothing is ticked, nothing runs)')
    expect(args.find('.agent-json').text()).toContain('"items": []')
    expect(args.find('.agent-json').text()).not.toContain('/Downloads/setup.exe')
  })

  it('shows the ticked subset as the exact arguments that run, the whole proposal folded, and no targets', async () => {
    const a = fresh()
    const { w, platform } = await setup(a)
    selectIn(platform, a, ['5'])
    await flushPromises()
    expect(w.find('.agent-card-summary').exists()).toBe(false)
    const args = w.find('.agent-card-args')
    expect(args.find('.agent-label').text()).toBe('Exact arguments (only the ticked items run)')
    expect(args.find('.agent-json').text()).toContain('/Downloads/setup.exe')
    expect(args.find('.agent-json').text()).not.toContain('Invoices')
    const whole = w.find('.agent-card-whole')
    expect(whole.find('summary').text()).toBe('The whole proposal (6 items)')
    expect(whole.find('.agent-json').exists()).toBe(false)
  })

  it('names a stopped call once, in its outcome', async () => {
    const { w } = await setup(
      fresh({
        state: 'executed',
        outcome: {
          state: 'done',
          summary: '',
          reason: 'the job was stopped before every item ran; the items not run were not started',
          diff: '',
          stopped: true,
          items: [
            { id: '1', op: 'mkdir', path: '/Downloads/Invoices', status: 'done' },
            { id: '2', op: 'move', from: '/Downloads/inv-0425.pdf', to: '/Downloads/Invoices/inv-0425.pdf', status: 'done' },
            { id: '3', op: 'mkdir', path: '/Downloads/Invoices/2025', status: 'skipped', reason: 'not run: the job was stopped before this item' }
          ]
        }
      })
    )
    // once, in the outcome
    expect(w.find('.agent-outcome-state').text()).toBe('Stopped after 2 of 3 items')
    expect(w.text().split('Stopped after').length - 1).toBe(1)
  })

  it('names how many items a partial approval kept, read-only afterwards', async () => {
    const { w } = await setup(
      fresh({
        state: 'approved',
        approved_args: { base: '/Downloads', items: [{ id: '5', op: 'trash', path: '/Downloads/setup.exe' }] },
        approved_args_hash: 'h-sub'
      })
    )
    // the plural follows the approved count
    expect(w.find('.agent-card-partial').text()).toBe('1 of 6 items approved')
    // the targets and the exact arguments are those that ran
    expect(w.findAll('.agent-card-target').map((t) => t.text())).toEqual(['"/Downloads/setup.exe"'])
    const disc = w.find('.agent-card-disclosure')
    ;(disc.element as HTMLDetailsElement).open = true
    await disc.trigger('toggle')
    const args = w.find('.agent-card-args')
    expect(args.find('.agent-label').text()).toBe('Exact arguments of the approved items')
    expect(args.find('.agent-json').text()).not.toContain('Invoices')
    expect(w.find('.agent-card-whole summary').text()).toBe('The whole proposal (6 items)')
    expect(w.findAll('.agent-tree-check')).toHaveLength(0)
  })
})
