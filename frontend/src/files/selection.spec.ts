import { describe, expect, it } from 'vitest'
import { selectionKey, selectionOf, type HostContext } from './selection'

const PERSONAL = 'store$u1'
const file = (path: string, over: Record<string, unknown> = {}) => ({
  id: `${PERSONAL}!${path}`,
  fileId: `${PERSONAL}!${path}`,
  storageId: PERSONAL,
  path,
  name: path.split('/').pop(),
  type: 'file',
  isFolder: false,
  ...over
})
const folder = (path: string, over: Record<string, unknown> = {}) =>
  file(path, { type: 'folder', isFolder: true, ...over })
const personal = { id: PERSONAL, driveType: 'personal' }

describe('selectionOf', () => {
  it('takes items of the own personal space', () => {
    const ctx: HostContext = { root: personal, items: [folder('/Downloads'), file('/a.pdf')] }
    expect(selectionOf(ctx, PERSONAL)).toEqual({
      kind: 'personal',
      items: [
        { path: '/Downloads', name: 'Downloads', type: 'folder', fileId: `${PERSONAL}!/Downloads` },
        { path: '/a.pdf', name: 'a.pdf', type: 'file', fileId: `${PERSONAL}!/a.pdf` }
      ]
    })
  })

  it('takes items without a root (search, favourites) by their storage id', () => {
    expect(selectionOf({ items: [file('/a.pdf')] }, PERSONAL).kind).toBe('personal')
    expect(selectionOf({ items: [file('/a.pdf', { storageId: 'store$other' })] }, PERSONAL).kind).toBe('other')
  })

  it('is none without items, for the drive root, the trash and unusable items', () => {
    expect(selectionOf({ root: personal, items: [] }, PERSONAL).kind).toBe('none')
    expect(selectionOf({ root: personal }, PERSONAL).kind).toBe('none')
    expect(selectionOf({ root: personal, items: [folder('/')] }, PERSONAL).kind).toBe('none')
    expect(selectionOf({ root: personal, items: [file('a.pdf')] }, PERSONAL).kind).toBe('none')
    expect(selectionOf({ root: personal, items: [file('/a', { fileId: '' })] }, PERSONAL).kind).toBe('none')
    expect(selectionOf({ root: personal, items: [file('/a', { type: 'space' })] }, PERSONAL).kind).toBe('none')
    expect(
      selectionOf({ items: [file('/', { type: 'space', driveType: 'project', storageId: 'store$p' })] }, PERSONAL).kind
    ).toBe('none')
  })

  it('names shares and mount points as other', () => {
    expect(
      selectionOf({ items: [file('/x', { type: 'space', driveType: 'mountpoint', storageId: 'store$m' })] }, PERSONAL).kind
    ).toBe('other')
    expect(selectionOf({ root: { id: 's', driveType: 'share' }, items: [file('/', { storageId: 'store$s' })] }, PERSONAL).kind).toBe(
      'other'
    )
    // shared with me: items of other storages without a space
    expect(selectionOf({ items: [file('/shared.pdf', { storageId: 'store$x', fileId: '' })] }, PERSONAL).kind).toBe('other')
  })

  it('names other spaces as such', () => {
    expect(selectionOf({ root: { id: 'store$p', driveType: 'project' }, items: [file('/a')] }, PERSONAL).kind).toBe(
      'other'
    )
    // another user's personal space
    expect(
      selectionOf({ root: { id: 'store$u2', driveType: 'personal' }, items: [file('/a', { storageId: 'store$u2' })] }, PERSONAL)
        .kind
    ).toBe('other')
    expect(selectionOf({ root: { id: 's', driveType: 'share' }, items: [file('/a')] }, PERSONAL).kind).toBe('other')
    // no personal space known: never personal
    expect(selectionOf({ root: personal, items: [file('/a')] }, undefined).kind).toBe('other')
  })

  it('refuses more than 20 items', () => {
    const items = Array.from({ length: 21 }, (_, i) => file('/f' + i))
    expect(selectionOf({ root: personal, items }, PERSONAL).kind).toBe('too_many')
    expect(selectionOf({ root: personal, items: items.slice(1) }, PERSONAL).kind).toBe('personal')
  })
})

describe('the agent folder', () => {
  it('is never selectable, nor anything under it (memory.IsReserved)', () => {
    for (const p of ['/.ocis-agent', '/.ocis-agent/memory', '/.OCIS-Agent/memory/profile.md', '/x/../.ocis-agent/a', '/./.ocis-agent']) {
      expect(selectionOf({ root: personal, items: [folder(p)] }, PERSONAL).kind, p).toBe('reserved')
      expect(selectionOf({ root: personal, items: [file('/a.pdf'), file(p)] }, PERSONAL).kind, p).toBe('reserved')
    }
    for (const p of ['/.ocis-agents', '/.ocis-agent.md', '/x/.ocis-agent']) {
      expect(selectionOf({ root: personal, items: [folder(p)] }, PERSONAL).kind, p).toBe('personal')
    }
  })
})

describe('selectionKey', () => {
  it('is the sorted file ids', () => {
    const a = selectionOf({ root: personal, items: [file('/b'), file('/a')] }, PERSONAL)
    const b = selectionOf({ root: personal, items: [file('/a'), file('/b')] }, PERSONAL)
    expect(selectionKey(a)).toBe(selectionKey(b))
    expect(selectionKey({ kind: 'other' })).toBe('')
  })
})
