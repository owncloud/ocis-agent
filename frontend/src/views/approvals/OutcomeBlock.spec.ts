import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import OutcomeBlock from './OutcomeBlock.vue'
import type { ItemRecord, Outcome } from '../../api/types'

// openDone opens the folded list of done items (rendered only while open)
const openDone = async (w: ReturnType<typeof mount>) => {
  const d = w.find('.agent-outcome-donelist')
  ;(d.element as HTMLDetailsElement).open = true
  await d.trigger('toggle')
}

const outcome = (items?: ItemRecord[]): Outcome => ({ state: 'done', summary: '', reason: '', diff: '', items })

describe('OutcomeBlock item records', () => {
  it('shows nothing extra for a call without items', () => {
    const w = mount(OutcomeBlock, { props: { outcome: outcome() } })
    expect(w.find('.agent-outcome-items').exists()).toBe(false)
  })

  it('counts the records per status, lists the ones that did not happen and folds the done ones', async () => {
    const w = mount(OutcomeBlock, {
      props: {
        outcome: outcome([
          { id: '1', op: 'mkdir', path: '/D/Inv', status: 'done' },
          { id: '2', op: 'move', from: '/D/a.pdf', to: '/D/Inv/a.pdf', status: 'done' },
          { id: '3', op: 'move', from: '/D/b.pdf', to: '/D/Inv/b.pdf', status: 'skipped', reason: 'the source changed since the approval' },
          { id: '4', op: 'trash', path: '/D/x.exe', status: 'failed', reason: 'access was not allowed' },
          { id: '5', op: 'trash', path: '/D/y.exe', status: 'unknown', reason: 'the outcome of this item is unknown; please verify it' },
          { id: '6', op: 'move', from: '/D/c', to: '/D/d', status: 'parked' }
        ])
      }
    })
    expect(w.find('.agent-outcome-counts').text()).toBe('2 done, 1 skipped, 1 failed, 1 unknown, 1 other')
    const open = w.findAll('.agent-outcome-open > li')
    expect(open.map((li) => li.text())).toEqual([
      'Skipped Move /D/b.pdf to /D/Inv/b.pdf — the source changed since the approval',
      'Failed To the trash /D/x.exe — access was not allowed',
      'Unknown To the trash /D/y.exe — the outcome of this item is unknown; please verify it',
      'parked Move /D/c to /D/d'
    ])
    expect(open[1].classes()).toContain('agent-outcome-item--failed')
    const done = w.find('.agent-outcome-donelist')
    expect(done.element.tagName).toBe('DETAILS')
    expect(done.find('summary').text()).toBe('Done (2)')
    expect(done.find('li').exists()).toBe(false)
    await openDone(w)
    expect(done.findAll('li').map((li) => li.text())).toEqual(['Done New folder /D/Inv', 'Done Move /D/a.pdf to /D/Inv/a.pdf'])
  })

  it('names the records of an undo, with its file ids, versions and refs left out', async () => {
    const w = mount(OutcomeBlock, {
      props: {
        outcome: outcome([
          { id: 'u1', ref: 'a1/3', op: 'restore', path: '/D/Old', trash_key: 'k1', status: 'done' },
          { id: 'u2', ref: 'a2', op: 'restore_version', path: '/D/c.md', file_id: 'f4', version: 'v4', status: 'skipped', reason: 'it was changed since' },
          { id: 'u3', ref: 'a1/1', op: 'trash', path: '/D/New', status: 'skipped', reason: 'kept: the folder is not empty' }
        ])
      }
    })
    expect(w.findAll('.agent-outcome-open > li').map((li) => li.text())).toEqual([
      'Skipped Restore the earlier version /D/c.md — it was changed since',
      'Skipped To the trash /D/New — kept: the folder is not empty'
    ])
    await openDone(w)
    expect(w.find('.agent-outcome-donelist li').text()).toBe('Done Restore from the trash /D/Old')
    expect(w.text()).not.toContain('f4')
    expect(w.text()).not.toContain('a1/3')
  })

  it('marks an item found already done rather than performed', async () => {
    const rec = { id: '1', op: 'mkdir', path: '/D/Inv', status: 'done', observed: true } as ItemRecord
    const w = mount(OutcomeBlock, { props: { outcome: outcome([rec]) } })
    await openDone(w)
    expect(w.find('.agent-outcome-donelist li').text()).toBe('Done New folder /D/Inv — found already so')
  })

  it('shows the reason and that it was found so for an observed record with a reason', async () => {
    const rec = { id: '1', op: 'move', from: '/D/a', to: '/D/b', status: 'done', observed: true, reason: 'it was already done' } as ItemRecord
    const w = mount(OutcomeBlock, { props: { outcome: outcome([rec]) } })
    await openDone(w)
    expect(w.find('.agent-outcome-donelist li').text()).toBe('Done Move /D/a to /D/b — it was already done — found already so')
  })

  it('drops malformed records and repeated ids', async () => {
    const bad = [
      { id: '1', op: 'mkdir', path: '/D/A', status: 'done' },
      { id: '1', op: 'mkdir', path: '/D/B', status: 'failed' },
      { id: '2', op: 3, path: '/D/C', status: 'done' },
      { id: '3', op: 'move', from: 7, to: '/D/x', status: 'done' },
      { id: '4', op: 'trash', path: '/D/y', status: null },
      { id: '5', op: 'trash', path: '/D/z', status: 'skipped' },
      { id: '6', op: 'trash', path: '/D/w', status: 'skipped', reason: 9 },
      null
    ] as unknown as ItemRecord[]
    const w = mount(OutcomeBlock, { props: { outcome: outcome(bad) } })
    expect(w.find('.agent-outcome-counts').text()).toBe('1 done, 1 skipped')
    await openDone(w)
    expect(w.find('.agent-outcome-donelist li').text()).toBe('Done New folder /D/A')
    expect(w.find('.agent-outcome-open li').text()).toBe('Skipped To the trash /D/z')
  })

  it('shows a stopped call as stopped after its done items, not as a plain success', () => {
    const w = mount(OutcomeBlock, {
      props: {
        outcome: {
          ...outcome([
            { id: '1', op: 'mkdir', path: '/D/Inv', status: 'done' },
            { id: '2', op: 'move', from: '/D/a', to: '/D/Inv/a', status: 'skipped', reason: 'not run: the job was stopped before this item' },
            { id: '3', op: 'move', from: '/D/b', to: '/D/Inv/b', status: 'skipped', reason: 'not run: the job was stopped before this item' }
          ]),
          stopped: true
        }
      }
    })
    expect(w.find('.agent-outcome-state').text()).toBe('Stopped after 1 of 3 items')
    expect(w.classes()).toContain('agent-notice--warning')
    // stopped is read only with state done
    const w2 = mount(OutcomeBlock, { props: { outcome: { ...outcome([]), state: 'failed', stopped: true } } })
    expect(w2.find('.agent-outcome-state').text()).toBe('Failed')
  })
})

