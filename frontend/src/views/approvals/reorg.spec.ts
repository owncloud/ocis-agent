import { describe, expect, it } from 'vitest'
import {
  allItemIds,
  buildTree,
  checkState,
  cleanPath,
  dependencies,
  initialExpanded,
  itemsPayload,
  parseReorgPreview,
  reorgCounts,
  setItems,
  visibleRows,
  type TreeNode
} from './reorg'
import { bigReorg, reorgArgs, reorgPreview, undoArgs, undoPreview } from '../../test/reorg'

const preview = () => parseReorgPreview(reorgPreview())!

const find = (n: TreeNode, path: string): TreeNode | undefined => {
  if (n.path === path) return n
  for (const c of n.children) {
    const f = find(c, path)
    if (f) return f
  }
  return undefined
}

describe('parseReorgPreview', () => {
  it('reads a reorganize preview', () => {
    const p = preview()
    expect(p.base).toBe('/Downloads')
    expect(p.items.map((i) => i.id)).toEqual(['1', '2', '3', '4', '5', '6'])
    expect(p.items[1]).toMatchObject({ op: 'move', from: '/Downloads/inv-0425.pdf', to: '/Downloads/Invoices/inv-0425.pdf' })
    expect(p.before).toHaveLength(7)
    expect(p.after).toHaveLength(8)
    expect(p.cannotUndo).toEqual([])
  })

  it('parses one preview object once', () => {
    const raw = reorgPreview()
    expect(parseReorgPreview(raw)).toBe(parseReorgPreview(raw))
    expect(parseReorgPreview(reorgPreview())).not.toBe(parseReorgPreview(raw))
  })

  it('refuses anything that is not tree-shaped', () => {
    expect(parseReorgPreview(null)).toBeNull()
    expect(parseReorgPreview({ action: 'move', paths: ['/a'] })).toBeNull()
    expect(parseReorgPreview({ ...reorgPreview(), base: 3 })).toBeNull()
    expect(parseReorgPreview({ ...reorgPreview(), items: 'x' })).toBeNull()
    expect(parseReorgPreview({ ...reorgPreview(), items: [{ id: 1, op: 'move' }] })).toBeNull()
    expect(parseReorgPreview({ ...reorgPreview(), before: [{ path: 2, kind: 'file' }] })).toBeNull()
    expect(parseReorgPreview({ ...reorgPreview(), after: undefined })).toBeNull()
    // duplicate ids cannot be selected one by one
    const dup = reorgPreview()
    dup.items[1].id = '1'
    expect(parseReorgPreview(dup)).toBeNull()
  })

  it('reads the items that cannot be undone, with their fixed reason', () => {
    const p = parseReorgPreview({
      ...reorgPreview(),
      cannot_undo: [
        { id: 'u1', op: 'move', from: '/Downloads/a', to: '/Downloads/b', reason: 'it was changed since' },
        { path: '/Downloads/c', reason: 'it is no longer in the trash' },
        { reason: 3 },
        'junk'
      ]
    })!
    expect(p.cannotUndo).toEqual([
      { id: 'u1', op: 'move', from: '/Downloads/a', to: '/Downloads/b', path: undefined, reason: 'it was changed since' },
      { id: undefined, op: undefined, from: undefined, to: undefined, path: '/Downloads/c', reason: 'it is no longer in the trash' }
    ])
    // without cannot_undo_total the list is all there is
    expect(p.cannotUndoTotal).toBe(1 + 1)
  })

  it('reads an undo preview: its action, the undone job and how many changes cannot be undone in all', () => {
    const p = parseReorgPreview(undoPreview())!
    expect(p.action).toBe('undo')
    expect(p.job).toBe('j-done')
    expect(p.items.map((it) => it.op)).toEqual(['restore', 'move', 'trash', 'restore_version', 'restore'])
    expect(p.cannotUndo).toHaveLength(1)
    expect(p.cannotUndoTotal).toBe(3)
    // a total below the list (or not a count) is the list's length
    expect(parseReorgPreview({ ...undoPreview(), cannot_undo_total: 0 })!.cannotUndoTotal).toBe(1)
    expect(parseReorgPreview({ ...undoPreview(), cannot_undo_total: '9' })!.cannotUndoTotal).toBe(1)
    expect(parseReorgPreview(reorgPreview())!.action).toBe('reorganize')
  })
})

describe('reorgCounts', () => {
  it('counts the items of the arguments per op', () => {
    expect(reorgCounts(reorgArgs())).toEqual({ mkdir: 2, move: 3, trash: 1, restore: 0, restore_version: 0, total: 6 })
    expect(reorgCounts(reorgArgs(), 'files.reorganize')).toEqual(reorgCounts(reorgArgs()))
  })

  it('counts the items of an undo, whose ops differ', () => {
    expect(reorgCounts(undoArgs(), 'files.undo')).toEqual({ mkdir: 0, move: 1, trash: 1, restore: 2, restore_version: 1, total: 5 })
    // an op of the other tool makes the arguments unreadable
    expect(reorgCounts(undoArgs(), 'files.reorganize')).toBeNull()
    expect(reorgCounts(reorgArgs(), 'files.undo')).toBeNull()
  })

  it('is null when the arguments cannot be read', () => {
    expect(reorgCounts(null)).toBeNull()
    expect(reorgCounts({ items: 'x' })).toBeNull()
    expect(reorgCounts({ items: [] })).toBeNull()
    expect(reorgCounts({ items: [{ id: '1', op: 'copy' }] })).toBeNull()
    expect(reorgCounts({ items: [{ id: 1, op: 'move' }] })).toBeNull()
    expect(reorgCounts({ items: [{ id: '1', op: 'move' }, { id: '1', op: 'move' }] })).toBeNull()
  })
})

describe('buildTree', () => {
  it('builds the before tree by path, folders first', () => {
    const t = buildTree(preview().before, '/Downloads')
    expect(t.path).toBe('/Downloads')
    expect(t.name).toBe('/Downloads')
    expect(t.children.map((c) => c.name)).toEqual(['Docs', 'old', 'inv-0425.pdf', 'inv-2025.pdf', 'setup.exe'])
    expect(find(t, '/Downloads/old/notes.txt')).toMatchObject({ name: 'notes.txt', item: '6', op: 'move', level: 3 })
    expect(find(t, '/Downloads/setup.exe')).toMatchObject({ item: '5', op: 'trash' })
    // a folder's items are the items of its subtree
    // in tree order
    expect(t.itemIds).toEqual(['6', '2', '4', '5'])
    expect(find(t, '/Downloads/old')!.itemIds).toEqual(['6'])
    expect(find(t, '/Downloads/Docs')!.itemIds).toEqual([])
  })

  it('builds the after tree with the new folders and the moved items in their new place', () => {
    const t = buildTree(preview().after, '/Downloads')
    const inv = find(t, '/Downloads/Invoices')!
    expect(inv).toMatchObject({ item: '1', op: 'mkdir', kind: 'folder' })
    expect(inv.children.map((c) => c.name)).toEqual(['2025', 'inv-0425.pdf'])
    expect(inv.itemIds).toEqual(['1', '3', '4', '2'])
    expect(find(t, '/Downloads/Invoices/2025/inv-2025.pdf')).toMatchObject({ item: '4', level: 4 })
  })

  it('drops the item of a node whose id is not in the arguments', () => {
    const t = buildTree(preview().after, '/Downloads', new Set(['1', '2']))
    expect(find(t, '/Downloads/Invoices')).toMatchObject({ item: '1', op: 'mkdir' })
    const n = find(t, '/Downloads/Invoices/2025')!
    expect(n.item).toBeUndefined()
    expect(n.op).toBeUndefined()
    expect(t.itemIds).toEqual(['1', '2'])
  })

  it('hangs a node whose parent is missing under the base and ignores nodes outside it', () => {
    const t = buildTree(
      [
        { path: '/B', kind: 'folder' },
        { path: '/B/x/y.txt', kind: 'file', item: '1', op: 'move' },
        { path: '/Other/z', kind: 'file', item: '2', op: 'move' },
        { path: '/B/x/y.txt', kind: 'file', item: '3', op: 'move' }
      ],
      '/B'
    )
    expect(t.children.map((c) => c.path)).toEqual(['/B/x/y.txt'])
    expect(t.children[0].item).toBe('1')
  })
})

describe('cleanPath', () => {
  it('cleans like Go path.Clean', () => {
    expect(cleanPath('/Projects/2024/')).toBe('/Projects/2024')
    expect(cleanPath('//a//b')).toBe('/a/b')
    expect(cleanPath('/a/./b/../c')).toBe('/a/c')
    expect(cleanPath('/..')).toBe('/')
    expect(cleanPath('/')).toBe('/')
    expect(cleanPath('')).toBe('.')
  })
})

describe('dependencies and selection', () => {
  const items = preview().items
  const deps = dependencies(items)
  const all = new Set(allItemIds(items))

  it('finds the new folder each item lands in', () => {
    expect(deps.parent.get('2')).toBe('1')
    expect(deps.parent.get('3')).toBe('1')
    expect(deps.parent.get('4')).toBe('3')
    expect(deps.parent.has('5')).toBe(false)
    expect(deps.parent.has('6')).toBe(false)
  })

  it('compares cleaned paths, as the server does', () => {
    const d = dependencies([
      { id: 'a', op: 'mkdir', path: '/Projects/2024/', kind: 'folder' },
      { id: 'b', op: 'move', from: '/x.pdf', to: '/Projects//2024/x.pdf', kind: 'file' },
      { id: 'c', op: 'mkdir', path: '//Projects/2024/./Q1', kind: 'folder' },
      { id: 'd', op: 'move', from: '/y.pdf', to: '/Projects/2024/Q1/y.pdf/', kind: 'file' }
    ])
    expect(d.parent.get('b')).toBe('a')
    expect(d.parent.get('c')).toBe('a')
    expect(d.parent.get('d')).toBe('c')
  })

  it('unticking a new folder unticks everything that goes into it, also nested', () => {
    const s = setItems(all, ['1'], false, deps)
    expect([...s].sort()).toEqual(['5', '6'])
    const s2 = setItems(all, ['3'], false, deps)
    expect([...s2].sort()).toEqual(['1', '2', '5', '6'])
  })

  it('makes an undo item wait for the earlier restore of the folder it goes into', () => {
    const d = dependencies(parseReorgPreview(undoPreview())!.items)
    expect(d.parent.get('u2')).toBe('u1')
    expect([...d.parent.keys()]).toEqual(['u2'])
    const ids = new Set(allItemIds(undoArgs().items))
    expect([...setItems(ids, ['u1'], false, d)].sort()).toEqual(['u3', 'u4', 'u5'])
    expect([...setItems(new Set<string>(), ['u2'], true, d)].sort()).toEqual(['u1', 'u2'])
    // only an EARLIER restore counts
    const late = dependencies([
      { id: 'a', op: 'restore', path: '/D/b.txt', kind: 'file' },
      { id: 'b', op: 'restore', path: '/D/F/x', kind: 'file' },
      { id: 'c', op: 'restore', path: '/D/F', kind: 'folder' }
    ])
    expect(late.parent.size).toBe(0)
  })

  it('ticking an item ticks the new folders it needs', () => {
    const s = setItems(new Set<string>(), ['4'], true, deps)
    expect([...s].sort()).toEqual(['1', '3', '4'])
  })

  it('a folder is on, off or mixed', () => {
    expect(checkState(all, ['1', '2'])).toBe('on')
    expect(checkState(new Set(['2']), ['1', '2'])).toBe('mixed')
    expect(checkState(new Set(), ['1', '2'])).toBe('off')
    expect(checkState(all, [])).toBe('none')
  })

  it('sends items only when something is unticked, in the order of the arguments', () => {
    const ids = allItemIds(reorgArgs().items)
    expect(itemsPayload(ids, new Set(ids))).toBeUndefined()
    expect(itemsPayload(ids, new Set(['6', '2', '1']))).toEqual(['1', '2', '6'])
    expect(itemsPayload(ids, new Set())).toEqual([])
    // ids that are not in the arguments are never sent
    expect(itemsPayload(ids, new Set(['1', 'zz']))).toEqual(['1'])
  })
})

describe('visible rows', () => {
  it('lists the expanded part of a tree with level, position and set size', () => {
    const t = buildTree(preview().after, '/Downloads')
    const rows = visibleRows(t, new Set(['/Downloads', '/Downloads/Invoices']))
    expect(rows.map((r) => r.node.path)).toEqual([
      '/Downloads',
      '/Downloads/Docs',
      '/Downloads/Invoices',
      '/Downloads/Invoices/2025',
      '/Downloads/Invoices/inv-0425.pdf',
      '/Downloads/old'
    ])
    expect(rows[3]).toMatchObject({ posinset: 1, setsize: 2, parent: '/Downloads/Invoices' })
    expect(rows[0]).toMatchObject({ posinset: 1, setsize: 1, parent: null })
  })

  it('opens a small tree fully and only the top of a large one', () => {
    const small = buildTree(preview().after, '/Downloads')
    expect([...initialExpanded(small)].sort()).toEqual([
      '/Downloads',
      '/Downloads/Docs',
      '/Downloads/Invoices',
      '/Downloads/Invoices/2025'
    ])
    const { preview: p } = bigReorg(500)
    const big = buildTree(parseReorgPreview(p)!.after, '/Big')
    expect([...initialExpanded(big)]).toEqual(['/Big'])
    // 10 collapsed folders below the base: 11 rows instead of 501
    expect(visibleRows(big, initialExpanded(big))).toHaveLength(11)
  })
})
