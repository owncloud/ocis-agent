import { mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { approvalOf } from './fixtures'
import { PLATFORM_KEY, type Platform } from '../platform'
import { useDecisions } from '../views/approvals/decisions'
import type { Approval } from '../api/types'

// A files.reorganize proposal as the server prepares it (docs/api.md,
// "Reorganize proposals"): two new folders (one inside the other), moves
// into them and into an existing folder, and one item to the trash.
export const reorgArgs = () => ({
  base: '/Downloads',
  items: [
    { id: '1', op: 'mkdir', path: '/Downloads/Invoices' },
    { id: '2', op: 'move', from: '/Downloads/inv-0425.pdf', to: '/Downloads/Invoices/inv-0425.pdf' },
    { id: '3', op: 'mkdir', path: '/Downloads/Invoices/2025' },
    { id: '4', op: 'move', from: '/Downloads/inv-2025.pdf', to: '/Downloads/Invoices/2025/inv-2025.pdf' },
    { id: '5', op: 'trash', path: '/Downloads/setup.exe' },
    { id: '6', op: 'move', from: '/Downloads/old/notes.txt', to: '/Downloads/Docs/notes.txt' }
  ]
})

export const reorgPreview = () => ({
  action: 'reorganize',
  base: '/Downloads',
  paths: ['/Downloads/Invoices'],
  detail: 'creates 2 folders, moves 3 items and moves 1 items to the trash, in order',
  counts: { mkdir: 2, move: 3, trash: 1 },
  items: [
    { id: '1', op: 'mkdir', path: '/Downloads/Invoices', kind: 'folder' },
    { id: '2', op: 'move', from: '/Downloads/inv-0425.pdf', to: '/Downloads/Invoices/inv-0425.pdf', kind: 'file', size: 1234, etag: '"e2"' },
    { id: '3', op: 'mkdir', path: '/Downloads/Invoices/2025', kind: 'folder' },
    { id: '4', op: 'move', from: '/Downloads/inv-2025.pdf', to: '/Downloads/Invoices/2025/inv-2025.pdf', kind: 'file', size: 10, etag: '"e4"' },
    { id: '5', op: 'trash', path: '/Downloads/setup.exe', kind: 'file', size: 99, etag: '"e5"' },
    { id: '6', op: 'move', from: '/Downloads/old/notes.txt', to: '/Downloads/Docs/notes.txt', kind: 'file', size: 5, etag: '"e6"' }
  ],
  before: [
    { path: '/Downloads', kind: 'folder' },
    { path: '/Downloads/Docs', kind: 'folder' },
    { path: '/Downloads/inv-0425.pdf', kind: 'file', item: '2', op: 'move' },
    { path: '/Downloads/inv-2025.pdf', kind: 'file', item: '4', op: 'move' },
    { path: '/Downloads/old', kind: 'folder' },
    { path: '/Downloads/old/notes.txt', kind: 'file', item: '6', op: 'move' },
    { path: '/Downloads/setup.exe', kind: 'file', item: '5', op: 'trash' }
  ],
  after: [
    { path: '/Downloads', kind: 'folder' },
    { path: '/Downloads/Docs', kind: 'folder' },
    { path: '/Downloads/Docs/notes.txt', kind: 'file', item: '6', op: 'move' },
    { path: '/Downloads/Invoices', kind: 'folder', item: '1', op: 'mkdir' },
    { path: '/Downloads/Invoices/2025', kind: 'folder', item: '3', op: 'mkdir' },
    { path: '/Downloads/Invoices/2025/inv-2025.pdf', kind: 'file', item: '4', op: 'move' },
    { path: '/Downloads/Invoices/inv-0425.pdf', kind: 'file', item: '2', op: 'move' },
    { path: '/Downloads/old', kind: 'folder' }
  ]
})

export const reorgApprovalOf = (id: string, over: Partial<Approval> = {}): Approval =>
  approvalOf(id, {
    tool: 'files.reorganize',
    risk: 'destructive',
    args: reorgArgs(),
    preview: reorgPreview(),
    args_hash: 'h-' + id,
    ...over
  })

// bigReorg is a proposal of n moves into n/50 new folders (n a multiple of 50).
export const bigReorg = (n: number) => {
  const items: Record<string, unknown>[] = []
  const before: Record<string, unknown>[] = [{ path: '/Big', kind: 'folder' }]
  const after: Record<string, unknown>[] = [{ path: '/Big', kind: 'folder' }]
  const folders = n / 50
  for (let f = 0; f < folders; f++) {
    const dir = `/Big/F${String(f).padStart(3, '0')}`
    items.push({ id: `m${f}`, op: 'mkdir', path: dir, kind: 'folder' })
    after.push({ path: dir, kind: 'folder', item: `m${f}`, op: 'mkdir' })
    for (let i = 0; i < 49; i++) {
      const name = `f${f}-${String(i).padStart(3, '0')}.txt`
      const id = `i${f}-${i}`
      items.push({ id, op: 'move', from: `/Big/${name}`, to: `${dir}/${name}`, kind: 'file', size: 1 })
      before.push({ path: `/Big/${name}`, kind: 'file', item: id, op: 'move' })
      after.push({ path: `${dir}/${name}`, kind: 'file', item: id, op: 'move' })
    }
  }
  const args = { base: '/Big', items: items.map(({ kind: _k, size: _s, ...rest }) => rest) }
  const preview = {
    action: 'reorganize',
    base: '/Big',
    paths: [],
    detail: '',
    counts: { mkdir: folders, move: n - folders, trash: 0 },
    items,
    before: before.sort((a, b) => String(a.path).localeCompare(String(b.path))),
    after: after.sort((a, b) => String(a.path).localeCompare(String(b.path)))
  }
  return { args, preview }
}

// selectIn ticks exactly these items of a proposal through the shared
// decisions, as a card elsewhere (the inbox) would.
export const selectIn = (platform: Platform, a: Approval, ids: string[]) => {
  const w = mount(
    defineComponent({
      setup() {
        useDecisions().select(a, new Set(ids))
        return () => h('div')
      }
    }),
    { global: { provide: { [PLATFORM_KEY as symbol]: platform } } }
  )
  w.unmount()
}

// A files.undo proposal as the server prepares it (docs/api.md, "Undo
// proposals"): restore a trashed folder and move an item back into it (the
// move depends on the restore), trash a folder the job created, restore the
// version an overwrite superseded and restore a trashed file; one change
// listed, of three, cannot be undone.
export const undoArgs = () => ({
  job: 'j-done',
  items: [
    { id: 'u1', ref: 'a1/3', op: 'restore', path: '/Docs/Old', key: 'k1', file_id: 'f1' },
    { id: 'u2', ref: 'a1/2', op: 'move', from: '/Docs/New/a.txt', to: '/Docs/Old/a.txt', etag: '"e2"' },
    { id: 'u3', ref: 'a1/1', op: 'trash', path: '/Docs/New', if_empty: true },
    { id: 'u4', ref: 'a2', op: 'restore_version', path: '/Docs/c.md', file_id: 'f4', version: 'v4', etag: '"e4"' },
    { id: 'u5', ref: 'a3', op: 'restore', path: '/Docs/b.txt', key: 'k5', file_id: 'f5' }
  ]
})

export const undoPreview = () => ({
  action: 'undo',
  job: 'j-done',
  base: '/Docs',
  paths: ['/Docs/Old', '/Docs/New/a.txt', '/Docs/Old/a.txt', '/Docs/New', '/Docs/c.md', '/Docs/b.txt'],
  detail: '',
  counts: { trash: 1, move: 1, restore: 2, restore_version: 1 },
  items: [
    { id: 'u1', op: 'restore', path: '/Docs/Old', kind: 'folder' },
    { id: 'u2', op: 'move', from: '/Docs/New/a.txt', to: '/Docs/Old/a.txt', kind: 'file', size: 3, etag: '"e2"' },
    { id: 'u3', op: 'trash', path: '/Docs/New', kind: 'folder' },
    { id: 'u4', op: 'restore_version', path: '/Docs/c.md', kind: 'file', size: 7, etag: '"e4"' },
    { id: 'u5', op: 'restore', path: '/Docs/b.txt', kind: 'file' }
  ],
  before: [
    { path: '/Docs', kind: 'folder' },
    { path: '/Docs/New', kind: 'folder', item: 'u3', op: 'trash' },
    { path: '/Docs/New/a.txt', kind: 'file', item: 'u2', op: 'move' },
    { path: '/Docs/Old', kind: 'folder' },
    { path: '/Docs/c.md', kind: 'file', item: 'u4', op: 'restore_version' }
  ],
  after: [
    { path: '/Docs', kind: 'folder' },
    { path: '/Docs/Old', kind: 'folder', item: 'u1', op: 'restore' },
    { path: '/Docs/Old/a.txt', kind: 'file', item: 'u2', op: 'move' },
    { path: '/Docs/b.txt', kind: 'file', item: 'u5', op: 'restore' },
    { path: '/Docs/c.md', kind: 'file', item: 'u4', op: 'restore_version' }
  ],
  cannot_undo: [{ id: 'a9', op: 'write_new', path: '/Docs/x.md', reason: 'it was changed since' }],
  cannot_undo_total: 3
})

export const undoApprovalOf = (id: string, over: Partial<Approval> = {}): Approval =>
  approvalOf(id, {
    tool: 'files.undo',
    risk: 'destructive',
    args: undoArgs(),
    preview: undoPreview(),
    args_hash: 'h-' + id,
    ...over
  })
