import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type DOMWrapper, type VueWrapper } from '@vue/test-utils'
import { defineComponent, h, shallowRef } from 'vue'
import ReorgReview from './ReorgReview.vue'
import { useDecisions, type Decisions } from './decisions'
import { PLATFORM_KEY } from '../../platform'
import { fakeServer, startStore } from '../../test/server'
import { bigReorg, reorgApprovalOf, reorgArgs, reorgPreview, undoApprovalOf, undoPreview } from '../../test/reorg'
import type { Approval } from '../../api/types'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

// the selection is shared by id across mounts, so every test uses ids of its own
let seq = 0
const fresh = (over: Partial<Approval> = {}) => reorgApprovalOf(`t${++seq}`, over)

const setup = async (a: Approval, editable = true) => {
  const server = fakeServer()
  const { platform } = await startStore(server)
  let d!: Decisions
  const shown = shallowRef(a)
  const Host = defineComponent({
    setup() {
      d = useDecisions()
      return () => h(ReorgReview, { approval: shown.value, editable })
    }
  })
  wrapper = mount(Host, { attachTo: document.body, global: { provide: { [PLATFORM_KEY as symbol]: platform } } })
  await flushPromises()
  // show replaces the approval, as a refetch of the list does
  const show = async (next: Approval) => {
    shown.value = next
    await flushPromises()
  }
  return { w: wrapper, d: () => d, show }
}

const tree = (w: VueWrapper, side: 'before' | 'after') => w.find(`.agent-reorg-${side} [role="tree"]`)
const rows = (t: DOMWrapper<Element>) => t.findAll('[role="treeitem"]')
const row = (t: DOMWrapper<Element>, path: string) => rows(t).find((r) => r.attributes('data-path') === path)!
const sorted = (s: Set<string>) => [...s].sort()

describe('ReorgReview trees', () => {
  it('draws the before and after trees from the preview', async () => {
    const { w } = await setup(fresh())
    const before = tree(w, 'before')
    const after = tree(w, 'after')
    expect(before.attributes('aria-label')).toBe('Before')
    expect(after.attributes('aria-label')).toBe('After')
    expect(rows(before).map((r) => r.attributes('data-path'))).toEqual([
      '/Downloads',
      '/Downloads/Docs',
      '/Downloads/old',
      '/Downloads/old/notes.txt',
      '/Downloads/inv-0425.pdf',
      '/Downloads/inv-2025.pdf',
      '/Downloads/setup.exe'
    ])
    // new folders are marked
    const inv = row(after, '/Downloads/Invoices')
    expect(inv.classes()).toContain('agent-tree-row--new')
    expect(inv.find('.agent-tree-tag').text()).toBe('New folder')
    // the trashed item is struck through in "before"
    const trash = row(before, '/Downloads/setup.exe')
    expect(trash.classes()).toContain('agent-tree-row--trash')
    expect(trash.find('.agent-tree-name').element.tagName).toBe('DEL')
    expect(trash.text()).toContain('To the trash')
    // a moved item stands in its new place and names its old path (hover: title; focus: text)
    const moved = row(after, '/Downloads/Invoices/inv-0425.pdf')
    expect(moved.classes()).toContain('agent-tree-row--moved')
    expect(moved.attributes('title')).toBe('Moved from /Downloads/inv-0425.pdf')
    expect(moved.find('.agent-tree-from').text()).toBe('from /Downloads/inv-0425.pdf')
    expect(row(before, '/Downloads/inv-0425.pdf').text()).toContain('Moves away')
  })

  it('has tree semantics: levels, positions, expansion, checked state and one tab stop', async () => {
    const { w } = await setup(fresh())
    const after = tree(w, 'after')
    const base = row(after, '/Downloads')
    expect(base.attributes()).toMatchObject({ 'aria-level': '1', 'aria-expanded': 'true', tabindex: '0' })
    // neither root holds every item (the trash only shows before, new folders
    // only after): no checkbox there; Tick all and Untick all cover everything
    expect(base.attributes('aria-checked')).toBeUndefined()
    expect(base.find('.agent-tree-check').exists()).toBe(false)
    expect(row(tree(w, 'before'), '/Downloads').find('.agent-tree-check').exists()).toBe(false)
    const y2025 = row(after, '/Downloads/Invoices/2025')
    expect(y2025.attributes()).toMatchObject({ 'aria-level': '3', 'aria-posinset': '1', 'aria-setsize': '2', 'aria-checked': 'true' })
    const file = row(after, '/Downloads/Invoices/inv-0425.pdf')
    expect(file.attributes('aria-expanded')).toBeUndefined()
    expect(rows(after).filter((r) => r.attributes('tabindex') === '0')).toHaveLength(1)
    // an unchanged folder with no item below it has no checkbox
    const docs = row(tree(w, 'before'), '/Downloads/Docs')
    expect(docs.attributes('aria-checked')).toBeUndefined()
    expect(docs.find('.agent-tree-check').exists()).toBe(false)
  })

  it('a folder toggles its items (with their dependants) and shows a mixed state', async () => {
    const a = fresh()
    const { w, d } = await setup(a)
    await row(tree(w, 'after'), '/Downloads/Invoices').find('.agent-tree-check').trigger('click')
    expect(sorted(d().selection(a))).toEqual(['5', '6'])
    expect(row(tree(w, 'after'), '/Downloads/Invoices/2025').attributes('aria-checked')).toBe('false')
    expect(row(tree(w, 'after'), '/Downloads/Invoices').attributes('aria-checked')).toBe('false')
    expect(row(tree(w, 'after'), '/Downloads/Invoices/inv-0425.pdf').classes()).toContain('agent-tree-row--off')
    // the same choice shows in the other tree
    expect(row(tree(w, 'before'), '/Downloads/inv-0425.pdf').attributes('aria-checked')).toBe('false')
    // ticking a moved item ticks the new folder it goes into
    await row(tree(w, 'before'), '/Downloads/inv-2025.pdf').find('.agent-tree-check').trigger('click')
    expect(sorted(d().selection(a))).toEqual(['1', '3', '4', '5', '6'])
    expect(w.find('.agent-reorg-count').text()).toBe('5 of 6 items ticked')
    await w.findAll('button').find((b) => b.text() === 'Tick all')!.trigger('click')
    expect(d().selection(a).size).toBe(6)
    await w.findAll('button').find((b) => b.text() === 'Untick all')!.trigger('click')
    expect(d().selection(a).size).toBe(0)
  })

  it('toggles an item by a click on its name, and opens or closes a folder by a click on its name', async () => {
    const a = fresh()
    const { w, d } = await setup(a)
    await row(tree(w, 'before'), '/Downloads/setup.exe').find('.agent-tree-name').trigger('click')
    expect(sorted(d().selection(a))).toEqual(['1', '2', '3', '4', '6'])
    // a folder's name (also a new one's) opens or closes it and leaves the selection alone
    const inv = () => row(tree(w, 'after'), '/Downloads/Invoices')
    expect(inv().attributes('aria-expanded')).toBe('true')
    await inv().find('.agent-tree-name').trigger('click')
    expect(inv().attributes('aria-expanded')).toBe('false')
    expect(inv().attributes('tabindex')).toBe('0')
    expect(d().selection(a).size).toBe(5)
    await inv().find('.agent-tree-name').trigger('click')
    expect(inv().attributes('aria-expanded')).toBe('true')
    // its checkbox still ticks it
    await inv().find('.agent-tree-check').trigger('click')
    expect(sorted(d().selection(a))).toEqual(['6'])
    // a checkbox click makes its row the active one
    const notes = () => row(tree(w, 'after'), '/Downloads/Docs/notes.txt')
    expect(notes().attributes('tabindex')).toBe('-1')
    await notes().find('.agent-tree-check').trigger('click')
    expect(notes().attributes('tabindex')).toBe('0')
    expect(inv().attributes('tabindex')).toBe('-1')
    await notes().find('.agent-tree-check').trigger('click')
    await row(tree(w, 'before'), '/Downloads').find('.agent-tree-name').trigger('click')
    expect(sorted(d().selection(a))).toEqual(['6'])
  })

  it('is navigable by keyboard; space toggles', async () => {
    const a = fresh()
    const { w, d } = await setup(a)
    const after = () => tree(w, 'after')
    const focused = () => (document.activeElement as HTMLElement | null)?.dataset.path
    const key = async (k: string) => {
      await after().find(`[data-path="${focused()}"]`).trigger('keydown', { key: k })
      await flushPromises()
    }
    ;(row(after(), '/Downloads').element as HTMLElement).focus()
    await key('ArrowDown')
    expect(focused()).toBe('/Downloads/Docs')
    await key('ArrowDown')
    expect(focused()).toBe('/Downloads/Docs/notes.txt')
    await key('ArrowLeft') // a file: to its parent
    expect(focused()).toBe('/Downloads/Docs')
    await key('ArrowLeft') // an open folder: collapses
    expect(row(after(), '/Downloads/Docs').attributes('aria-expanded')).toBe('false')
    expect(rows(after()).some((r) => r.attributes('data-path') === '/Downloads/Docs/notes.txt')).toBe(false)
    await key('ArrowRight') // opens
    expect(row(after(), '/Downloads/Docs').attributes('aria-expanded')).toBe('true')
    await key('ArrowRight') // to the first child
    expect(focused()).toBe('/Downloads/Docs/notes.txt')
    await key(' ')
    expect(sorted(d().selection(a))).toEqual(['1', '2', '3', '4', '5'])
    expect(row(after(), '/Downloads/Docs/notes.txt').attributes('tabindex')).toBe('0')
    await key('End')
    expect(focused()).toBe('/Downloads/old')
    await key('Home')
    expect(focused()).toBe('/Downloads')
    await key('ArrowUp')
    expect(focused()).toBe('/Downloads')
  })

  it('keeps a large proposal usable: subtrees start collapsed', async () => {
    const { args, preview } = bigReorg(500)
    const { w } = await setup(fresh({ args, preview }))
    expect(rows(tree(w, 'after'))).toHaveLength(11)
    const f = row(tree(w, 'after'), '/Big/F000')
    expect(f.attributes('aria-expanded')).toBe('false')
    await f.find('.agent-tree-twist').trigger('click')
    expect(rows(tree(w, 'after'))).toHaveLength(60)
  })

  it('is read-only when it cannot be decided', async () => {
    const { w } = await setup(fresh({ state: 'approved' }), false)
    expect(w.findAll('.agent-tree-check')).toHaveLength(0)
    expect(w.findAll('[aria-checked]')).toHaveLength(0)
    expect(w.find('.agent-reorg-count').exists()).toBe(false)
  })

  it('shows names as text with control characters visible', async () => {
    const p = reorgPreview()
    p.after[2].path = '/Downloads/Docs/evil‮txt.exe'
    const { w } = await setup(fresh({ preview: p }))
    const r = row(tree(w, 'after'), '/Downloads/Docs/evil‮txt.exe')
    expect(r.find('.agent-tree-name').text()).toBe('evil\\u{202E}txt.exe')
    expect(r.find('.agent-tree-name').element.innerHTML).not.toContain('<script')
  })
})

describe('ReorgReview across refetches and history', () => {
  it('keeps opened folders and the active row when the same proposal is read again', async () => {
    const { args, preview } = bigReorg(500)
    const a = fresh({ args, preview })
    const { w, show } = await setup(a)
    await row(tree(w, 'after'), '/Big/F003').find('.agent-tree-twist').trigger('click')
    const r = row(tree(w, 'after'), '/Big/F003')
    ;(r.element as HTMLElement).focus()
    await r.trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    const active = (document.activeElement as HTMLElement).dataset.path
    expect(active).toBe('/Big/F003/f3-000.txt')
    await show(JSON.parse(JSON.stringify(a)) as Approval)
    expect(row(tree(w, 'after'), '/Big/F003').attributes('aria-expanded')).toBe('true')
    expect(row(tree(w, 'after'), active!).attributes('tabindex')).toBe('0')
    expect((document.activeElement as HTMLElement).dataset.path).toBe(active)
    // other arguments are another proposal: it starts afresh
    await show({ ...JSON.parse(JSON.stringify(a)), args_hash: 'h-other' } as Approval)
    expect(row(tree(w, 'after'), '/Big/F003').attributes('aria-expanded')).toBe('false')
    expect(row(tree(w, 'after'), '/Big').attributes('tabindex')).toBe('0')
  })

  it('marks the items a partial approval left out in the read-only trees and list', async () => {
    const { w } = await setup(
      fresh({
        state: 'executed',
        approved_args: { base: '/Downloads', items: [{ id: '5', op: 'trash', path: '/Downloads/setup.exe' }] }
      }),
      false
    )
    expect(row(tree(w, 'before'), '/Downloads/setup.exe').classes()).not.toContain('agent-tree-row--off')
    expect(row(tree(w, 'before'), '/Downloads/inv-0425.pdf').classes()).toContain('agent-tree-row--off')
    expect(row(tree(w, 'after'), '/Downloads/Invoices').classes()).toContain('agent-tree-row--off')
    await w.findAll('button').find((b) => b.text() === 'List')!.trigger('click')
    const off = w.findAll('.agent-reorg-list > li').map((li) => li.classes().includes('agent-reorg-list--off'))
    expect(off).toEqual([true, true, true, true, false, true])
  })

  it('isolates every name and path for bidi and caps the indentation', async () => {
    const p = reorgPreview()
    let dir = '/Downloads/old'
    for (let i = 0; i < 20; i++) {
      dir += '/d' + i
      p.after.push({ path: dir, kind: 'folder' })
    }
    const { w } = await setup(fresh({ preview: p }))
    for (const n of w.findAll('.agent-tree-name')) expect(n.classes()).toContain('agent-bidi')
    for (const n of w.findAll('.agent-tree-from .agent-text')) expect(n.classes()).toContain('agent-bidi')
    const deep = row(tree(w, 'after'), dir)
    expect(deep.attributes('aria-level')).toBe('22')
    expect(deep.attributes('style')).toContain('--agent-tree-level: 12')
    await w.findAll('button').find((b) => b.text() === 'List')!.trigger('click')
    const paths = w.findAll('.agent-reorg-list .agent-item-line .agent-text')
    expect(paths.length).toBeGreaterThan(0)
    for (const n of paths) expect(n.classes()).toContain('agent-bidi')
  })

  it('counts ticked items with the total, the noun that follows, as the plural count', async () => {
    const a = fresh()
    const { w, d } = await setup(a)
    d().select(a, new Set(['5']))
    await flushPromises()
    expect(w.find('.agent-reorg-count').text()).toBe('1 of 6 items ticked')
  })
})

describe('ReorgReview against the arguments', () => {
  it('offers no checkbox for a preview item the arguments do not hold, and counts the arguments only', async () => {
    const args = reorgArgs()
    args.items = args.items.filter((it) => it.id !== '6')
    const a = fresh({ args })
    const { w, d } = await setup(a)
    expect(row(tree(w, 'after'), '/Downloads/Docs/notes.txt').find('.agent-tree-check').exists()).toBe(false)
    expect(row(tree(w, 'after'), '/Downloads/Docs/notes.txt').attributes('aria-checked')).toBeUndefined()
    expect(w.find('.agent-reorg-count').text()).toBe('5 of 5 items ticked')
    d().select(a, new Set(['5']))
    await flushPromises()
    await w.findAll('button').find((b) => b.text() === 'Tick all')!.trigger('click')
    expect(sorted(d().selection(a))).toEqual(['1', '2', '3', '4', '5'])
    await w.findAll('button').find((b) => b.text() === 'List')!.trigger('click')
    const lis = w.findAll('.agent-reorg-list > li')
    expect(lis).toHaveLength(6)
    expect(lis[5].find('input').exists()).toBe(false)
  })

  it('takes what depends on a new folder from the arguments, not the preview', async () => {
    const p = reorgPreview()
    // the preview claims item 4 goes elsewhere; the arguments put it in folder 3
    Object.assign(p.items[3], { to: '/Downloads/elsewhere.pdf' })
    const a = fresh({ preview: p })
    const { w, d } = await setup(a)
    await w.findAll('button').find((b) => b.text() === 'List')!.trigger('click')
    await w.findAll('.agent-reorg-list input[type="checkbox"]')[2].setValue(false)
    expect(sorted(d().selection(a))).toEqual(['1', '2', '5', '6'])
  })

  it('marks a tree as multi-selectable only while items can be ticked', async () => {
    const { w } = await setup(fresh())
    expect(tree(w, 'after').attributes('aria-multiselectable')).toBe('true')
    wrapper?.unmount()
    const { w: ro } = await setup(fresh({ state: 'approved' }), false)
    expect(tree(ro, 'after').attributes('aria-multiselectable')).toBeUndefined()
  })

  it('tells screen readers which items a partial approval left out', async () => {
    const { w } = await setup(
      fresh({ state: 'executed', approved_args: { base: '/Downloads', items: [{ id: '5', op: 'trash', path: '/Downloads/setup.exe' }] } }),
      false
    )
    expect(row(tree(w, 'before'), '/Downloads/inv-0425.pdf').find('.agent-sr-only').text()).toBe('(not approved)')
    expect(row(tree(w, 'before'), '/Downloads/setup.exe').find('.agent-sr-only').exists()).toBe(false)
    await w.findAll('button').find((b) => b.text() === 'List')!.trigger('click')
    const lis = w.findAll('.agent-reorg-list > li')
    expect(lis[0].find('.agent-sr-only').text()).toBe('(not approved)')
    expect(lis[4].find('.agent-sr-only').exists()).toBe(false)
  })

  it('says when changed arguments ticked every item again', async () => {
    const a = fresh()
    const { w, d, show } = await setup(a)
    d().select(a, new Set(['5']))
    await show({ ...a, args_hash: 'h-changed' })
    expect(w.find('.agent-reorg-reset').text()).toBe('The proposal changed, so every item is ticked again. Check your choice.')
    await show({ ...a })
    expect(w.find('.agent-reorg-reset').exists()).toBe(false)
  })
})

describe('ReorgReview list', () => {
  it('offers the flat list with one checkbox per item', async () => {
    const a = fresh()
    const { w, d } = await setup(a)
    const listButton = w.findAll('button').find((b) => b.text() === 'List')!
    expect(listButton.attributes('aria-pressed')).toBe('false')
    await listButton.trigger('click')
    expect(listButton.attributes('aria-pressed')).toBe('true')
    expect(w.find('[role="tree"]').exists()).toBe(false)
    const items = w.findAll('.agent-reorg-list > li')
    expect(items.map((li) => li.text())).toEqual([
      'New folder /Downloads/Invoices',
      'Move /Downloads/inv-0425.pdf to /Downloads/Invoices/inv-0425.pdf',
      'New folder /Downloads/Invoices/2025',
      'Move /Downloads/inv-2025.pdf to /Downloads/Invoices/2025/inv-2025.pdf',
      'To the trash /Downloads/setup.exe',
      'Move /Downloads/old/notes.txt to /Downloads/Docs/notes.txt'
    ])
    const boxes = w.findAll<HTMLInputElement>('.agent-reorg-list input[type="checkbox"]')
    expect(boxes).toHaveLength(6)
    await boxes[0].setValue(false)
    expect(sorted(d().selection(a))).toEqual(['5', '6'])
    expect(boxes.map((b) => b.element.checked)).toEqual([false, false, false, false, true, true])
  })

  it('lists the items an undo cannot restore separately, without a checkbox', async () => {
    const a = fresh({
      preview: {
        ...reorgPreview(),
        cannot_undo: [{ id: 'x', op: 'move', from: '/Downloads/a', to: '/Downloads/b', reason: 'it was changed since' }]
      }
    })
    const { w } = await setup(a)
    const sec = w.find('.agent-reorg-cannot')
    expect(sec.find('h4').text()).toBe('Cannot be undone (1)')
    expect(sec.find('li').text()).toBe('Move /Downloads/a to /Downloads/b — it was changed since')
    expect(sec.find('input').exists()).toBe(false)
  })

  it('says that the cannot-undo list is cut off, with how many more there are', async () => {
    const { w } = await setup(undoApprovalOf(`t${++seq}`))
    const sec = w.find('.agent-reorg-cannot')
    expect(sec.find('h4').text()).toBe('Cannot be undone (3)')
    expect(sec.find('li').text()).toBe('New file /Docs/x.md — it was changed since')
    expect(sec.find('.agent-reorg-cannot-more').text()).toBe('… and 2 more')
  })
})

describe('ReorgReview of an undo', () => {
  const undo = (over: Partial<Approval> = {}) => undoApprovalOf(`t${++seq}`, over)

  it('says it undoes an earlier task and links to it, with the undo counts', async () => {
    const { w } = await setup(undo())
    expect(w.find('.agent-reorg-title').text()).toBe('Undo the changes of an earlier task')
    const link = w.find('.agent-reorg-undone')
    expect(JSON.parse(link.attributes('data-to')!)).toEqual({ name: 'agent-tasks-job', params: { id: 'j-done' } })
    expect(w.find('.agent-reorg-counts').text()).toBe(
      '1 to the trash, 1 move back, 2 restored from the trash, 1 earlier version restored'
    )
    expect(w.find('.agent-reorg-hint').text()).toBe(
      'Untick what you do not want. Unticking a restored folder also unticks everything that goes back into it.'
    )
  })

  it('shows only the list, with a note, when the server left the trees out', async () => {
    const { w } = await setup(undo({ preview: { ...undoPreview(), before: [], after: [], trees_omitted: true } }))
    expect(w.find('.agent-reorg-trees').exists()).toBe(false)
    expect(w.find('.agent-reorg-views').exists()).toBe(false)
    expect(w.findAll('.agent-reorg-list > li')).toHaveLength(5)
    expect(w.find('.agent-reorg-omitted').text()).toBe('This undo is too large to draw as trees; its changes are listed in order.')
  })

  it('has no undo title for a reorganization', async () => {
    const { w } = await setup(fresh())
    expect(w.find('.agent-reorg-title').exists()).toBe(false)
    expect(w.find('.agent-reorg-undone').exists()).toBe(false)
  })

  it('marks restored items and earlier versions in the trees', async () => {
    const { w } = await setup(undo())
    const before = tree(w, 'before')
    const after = tree(w, 'after')
    expect(row(after, '/Docs/Old').find('.agent-tree-tag').text()).toBe('Restored from the trash')
    expect(row(after, '/Docs/Old').classes()).toContain('agent-tree-row--restored')
    expect(row(after, '/Docs/b.txt').find('.agent-tree-tag').text()).toBe('Restored from the trash')
    expect(row(before, '/Docs/c.md').find('.agent-tree-tag').text()).toBe('Replaced by an earlier version')
    expect(row(after, '/Docs/c.md').find('.agent-tree-tag').text()).toBe('Earlier version restored')
    expect(row(after, '/Docs/c.md').classes()).toContain('agent-tree-row--version')
    expect(row(before, '/Docs/New').find('.agent-tree-tag').text()).toBe('To the trash')
    expect(row(after, '/Docs/Old/a.txt').find('.agent-tree-tag').text()).toBe('Moved here')
  })

  it('unticking a restored folder unticks what goes back into it', async () => {
    const a = undo()
    const { w, d } = await setup(a)
    const after = tree(w, 'after')
    await row(after, '/Docs/Old').find('.agent-tree-check').trigger('click')
    expect(sorted(d().selection(a))).toEqual(['u3', 'u4', 'u5'])
  })

  it('lists the undo items in words', async () => {
    const { w } = await setup(undo())
    await w.findAll('button').find((b) => b.text() === 'List')!.trigger('click')
    expect(w.findAll('.agent-reorg-list > li').map((li) => li.text())).toEqual([
      'Restore from the trash /Docs/Old',
      'Move /Docs/New/a.txt to /Docs/Old/a.txt',
      'To the trash /Docs/New',
      'Restore the earlier version /Docs/c.md',
      'Restore from the trash /Docs/b.txt'
    ])
  })

  it('names the kind of each change that cannot be undone, and shows an unknown one raw', async () => {
    const { w } = await setup(
      undo({
        preview: {
          ...undoPreview(),
          cannot_undo: [
            { id: 'a1', op: 'overwrite', path: '/Docs/o.md', reason: 'the earlier version was not found' },
            { id: 'a2', op: 'copy', from: '/Docs/p', to: '/Docs/q', reason: 'it was changed since' },
            { id: 'a3', op: 'delete', path: '/Docs/r', reason: 'it is no longer in the trash' },
            { id: 'a4', op: 'create_folder', path: '/Docs/S', reason: 'made before undo existed' },
            { id: 'a5', op: '<b>later</b>', path: '/Docs/t', reason: 'this kind of change cannot be undone' }
          ],
          cannot_undo_total: 5
        }
      })
    )
    const sec = w.find('.agent-reorg-cannot')
    expect(sec.findAll('li').map((li) => li.text())).toEqual([
      'Overwrite /Docs/o.md — the earlier version was not found',
      'Copy /Docs/p to /Docs/q — it was changed since',
      'Delete /Docs/r — it is no longer in the trash',
      'New folder /Docs/S — made before undo existed',
      '<b>later</b> /Docs/t — this kind of change cannot be undone'
    ])
    expect(sec.find('b').exists()).toBe(false)
    expect(sec.find('.agent-reorg-cannot-more').exists()).toBe(false)
    expect(sec.find('p').text()).toBe('These changes are not part of the undo and stay as they are.')
  })
})
