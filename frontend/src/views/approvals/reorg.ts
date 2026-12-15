// A proposal made of items (files.reorganize, files.undo) as the server
// prepares it (docs/api.md, "Reorganize proposals", "Undo proposals"): the
// flat list of items
// and the before and after trees, drawn from the preview alone. Everything
// in it is untrusted text (names chosen by the model or read from oCIS):
// show it only as text.

import type { ItemOp } from '../../api/types'

// The most items and tree nodes drawn; a larger preview is shown as JSON.
export const MAX_ITEMS = 500
export const MAX_NODES = 5000
// A tree with at most this many nodes opens fully; a larger one shows only
// the base and its direct children, with every subtree collapsed.
export const OPEN_ALL_NODES = 80

export interface ReorgItem {
  id: string
  op: string // mkdir, move, trash, restore or restore_version (open: shown raw otherwise)
  path?: string
  from?: string
  to?: string
  kind: string // file or folder
  size?: number
}

export interface ReorgNode {
  path: string
  kind: string
  item?: string
  op?: string
}

// CannotUndo is an item an undo proposal leaves out, with the server's
// fixed reason (preview.cannot_undo); it is shown, never ticked.
export interface CannotUndo {
  id?: string
  op?: string
  path?: string
  from?: string
  to?: string
  reason: string
}

export interface ReorgPreview {
  action: string // reorganize or undo ('' when absent)
  job: string // an undo's undone job id ('' otherwise)
  base: string
  items: ReorgItem[]
  before: ReorgNode[]
  after: ReorgNode[]
  cannotUndo: CannotUndo[]
  // how many changes cannot be undone in all (the list is capped), never
  // fewer than the list holds
  cannotUndoTotal: number
  // the server left the trees out (too large to draw): show the list only
  treesOmitted: boolean
}

// The action of an undo proposal (preview.action).
export const UNDO_ACTION = 'undo'

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)
const optStr = (v: unknown): string | undefined => (typeof v === 'string' ? v : undefined)

const node = (v: unknown): ReorgNode | null => {
  if (!isObj(v) || typeof v.path !== 'string' || typeof v.kind !== 'string') return null
  return { path: v.path, kind: v.kind, item: optStr(v.item), op: optStr(v.op) }
}

const nodes = (v: unknown): ReorgNode[] | null => {
  if (!Array.isArray(v) || v.length > MAX_NODES) return null
  const out: ReorgNode[] = []
  for (const x of v) {
    const n = node(x)
    if (!n) return null
    out.push(n)
  }
  return out
}

// parsed memoises parseReorgPreview per preview object (a refetch brings
// new objects), so a toggle or a re-render never parses 500 items again.
const parsed = new WeakMap<object, ReorgPreview | null>()

// parseReorgPreview reads a preview with items and both trees; null for
// anything else (the card then shows the preview as JSON). The result is
// shared: never change it.
export const parseReorgPreview = (v: unknown): ReorgPreview | null => {
  if (!isObj(v)) return null
  const hit = parsed.get(v)
  if (hit !== undefined) return hit
  const out = parse(v)
  parsed.set(v, out)
  return out
}

const parse = (v: Record<string, unknown>): ReorgPreview | null => {
  if (typeof v.base !== 'string' || !Array.isArray(v.items)) return null
  if (v.items.length === 0 || v.items.length > MAX_ITEMS) return null
  const items: ReorgItem[] = []
  const ids = new Set<string>()
  for (const x of v.items) {
    if (!isObj(x) || typeof x.id !== 'string' || typeof x.op !== 'string' || ids.has(x.id)) return null
    ids.add(x.id)
    items.push({
      id: x.id,
      op: x.op,
      path: optStr(x.path),
      from: optStr(x.from),
      to: optStr(x.to),
      kind: typeof x.kind === 'string' ? x.kind : 'file',
      size: typeof x.size === 'number' && Number.isFinite(x.size) ? x.size : undefined
    })
  }
  const before = nodes(v.before)
  const after = nodes(v.after)
  if (!before || !after) return null
  const cannotUndo: CannotUndo[] = []
  if (Array.isArray(v.cannot_undo)) {
    for (const x of v.cannot_undo.slice(0, MAX_ITEMS)) {
      if (!isObj(x) || typeof x.reason !== 'string') continue
      cannotUndo.push({
        id: optStr(x.id),
        op: optStr(x.op),
        path: optStr(x.path),
        from: optStr(x.from),
        to: optStr(x.to),
        reason: x.reason
      })
    }
  }
  const total =
    typeof v.cannot_undo_total === 'number' && Number.isSafeInteger(v.cannot_undo_total) ? v.cannot_undo_total : 0
  return {
    action: typeof v.action === 'string' ? v.action : '',
    job: typeof v.job === 'string' ? v.job : '',
    base: v.base,
    items,
    before,
    after,
    cannotUndo,
    cannotUndoTotal: Math.max(total, cannotUndo.length),
    treesOmitted: v.trees_omitted === true
  }
}

// allItemIds returns the ids of the items (of the arguments or the
// preview), in order.
export const allItemIds = (items: unknown): string[] => {
  if (!Array.isArray(items)) return []
  const out: string[] = []
  for (const x of items) if (isObj(x) && typeof x.id === 'string') out.push(x.id)
  return out
}

// ReorgCounts counts the items of a proposal's arguments per op.
export interface ReorgCounts {
  mkdir: number
  move: number
  trash: number
  restore: number
  restore_version: number
  total: number
}

export type OpCounts = Omit<ReorgCounts, 'total'>

// The tool of an undo proposal, and the ops of the items of each tool with
// items (the server refuses any other).
export const UNDO_TOOL = 'files.undo'
const TOOL_OPS: Record<string, readonly string[]> = {
  'files.reorganize': ['mkdir' satisfies ItemOp, 'move' satisfies ItemOp, 'trash' satisfies ItemOp],
  [UNDO_TOOL]: [
    'trash' satisfies ItemOp,
    'move' satisfies ItemOp,
    'restore' satisfies ItemOp,
    'restore_version' satisfies ItemOp
  ]
}

// countOps counts these items per op (an op it does not know counts nowhere).
export const countOps = (items: unknown[]): OpCounts => {
  const c: OpCounts = { mkdir: 0, move: 0, trash: 0, restore: 0, restore_version: 0 }
  for (const it of items) {
    const op = isObj(it) ? it.op : undefined
    if (typeof op === 'string' && Object.hasOwn(c, op)) c[op as keyof OpCounts]++
  }
  return c
}

// reorgCounts counts the items of the arguments (args.items, what the
// server runs) of this tool (files.reorganize by default) per op; null when
// they cannot be read: no items, an item without a string id or with an op
// the tool does not have, or a repeated id. Shared with every compact view
// of a proposal.
export const reorgCounts = (args: unknown, tool = 'files.reorganize'): ReorgCounts | null => {
  if (!isObj(args) || !Array.isArray(args.items) || args.items.length === 0) return null
  const ops = Object.hasOwn(TOOL_OPS, tool) ? TOOL_OPS[tool] : []
  const ids = new Set<string>()
  for (const it of args.items) {
    if (!isObj(it) || typeof it.id !== 'string' || ids.has(it.id)) return null
    ids.add(it.id)
    if (typeof it.op !== 'string' || !ops.includes(it.op)) return null
  }
  return { ...countOps(args.items), total: args.items.length }
}

// --- trees ---

export interface TreeNode {
  path: string
  name: string // the last segment (the base: its whole path)
  kind: string
  item?: string
  op?: string
  level: number // 1 for the base
  children: TreeNode[]
  itemIds: string[] // the items of this node and its subtree
}

// dirname is the parent of an absolute, cleaned path ('/' for a top-level
// one). It is not Go's path.Dir for relative paths ("a" gives '/', not
// '.'), which never reach it: the server refuses relative paths and every
// path it compares is absolute (cleanPath of the arguments, or a preview
// path the server wrote).
const dirname = (p: string) => {
  const i = p.lastIndexOf('/')
  return i <= 0 ? '/' : p.slice(0, i)
}

// cleanPath is Go's path.Clean, which the server applies to every path
// of the arguments: repeated and trailing slashes go, "." and ".." are
// resolved (the server refuses those segments anyway).
export const cleanPath = (p: string): string => {
  const rooted = p.startsWith('/')
  const out: string[] = []
  for (const seg of p.split('/')) {
    if (seg === '' || seg === '.') continue
    if (seg === '..') {
      if (out.length > 0 && out[out.length - 1] !== '..') out.pop()
      else if (!rooted) out.push('..')
      continue
    }
    out.push(seg)
  }
  const j = out.join('/')
  return rooted ? '/' + j : j === '' ? '.' : j
}

const inside = (base: string, p: string) => (base === '/' ? p !== '/' && p.startsWith('/') : p.startsWith(base + '/'))

const byKindThenName = (a: TreeNode, b: TreeNode) => {
  const fa = a.kind === 'folder' ? 0 : 1
  const fb = b.kind === 'folder' ? 0 : 1
  if (fa !== fb) return fa - fb
  return a.name < b.name ? -1 : a.name > b.name ? 1 : 0
}

// buildTree builds one of the preview's trees by path: the base is the
// root, every node hangs under its parent (under the base when its parent
// is not listed), folders before files, by name. Nodes outside the base
// and repeated paths (the first counts) are left out. With known (the ids
// of the arguments), a node naming another item keeps no item or op, so it
// gets no checkbox.
export const buildTree = (list: ReorgNode[], base: string, known?: Set<string>): TreeNode => {
  const root: TreeNode = { path: base, name: base, kind: 'folder', level: 1, children: [], itemIds: [] }
  const byPath = new Map<string, TreeNode>([[base, root]])
  const sorted = list.filter((n) => inside(base, n.path)).sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0))
  for (const n of sorted) {
    if (byPath.has(n.path)) continue
    byPath.set(n.path, {
      path: n.path,
      name: n.path.slice(n.path.lastIndexOf('/') + 1),
      kind: n.kind,
      ...(n.item !== undefined && (!known || known.has(n.item)) ? { item: n.item, op: n.op } : {}),
      level: 0,
      children: [],
      itemIds: []
    })
  }
  for (const n of sorted) {
    const t = byPath.get(n.path)!
    if (t.level !== 0) continue // a repeated path
    let parent: TreeNode | undefined
    for (let d = dirname(n.path); !parent; d = dirname(d)) {
      parent = byPath.get(d)
      if (d === base || d === '/') parent ??= root
    }
    t.level = -1 // attached
    parent.children.push(t)
  }
  const finish = (t: TreeNode, level: number): string[] => {
    t.level = level
    t.children.sort(byKindThenName)
    const ids = t.item ? [t.item] : []
    for (const c of t.children) ids.push(...finish(c, level + 1))
    t.itemIds = ids
    return ids
  }
  finish(root, 1)
  return root
}

// initialExpanded opens a small tree fully, and only the base of a large one.
export const initialExpanded = (root: TreeNode): Set<string> => {
  let count = 0
  const folders: string[] = []
  const walk = (t: TreeNode) => {
    count++
    if (t.children.length > 0) folders.push(t.path)
    t.children.forEach(walk)
  }
  walk(root)
  return count > OPEN_ALL_NODES ? new Set([root.path]) : new Set(folders)
}

export interface Row {
  node: TreeNode
  parent: string | null
  posinset: number
  setsize: number
}

// visibleRows lists the nodes a reader sees: the root and the children of
// every expanded node, depth first.
export const visibleRows = (root: TreeNode, expanded: Set<string>): Row[] => {
  const out: Row[] = [{ node: root, parent: null, posinset: 1, setsize: 1 }]
  const walk = (t: TreeNode) => {
    if (!expanded.has(t.path)) return
    t.children.forEach((c, i) => {
      out.push({ node: c, parent: t.path, posinset: i + 1, setsize: t.children.length })
      walk(c)
    })
  }
  walk(root)
  return out
}

// --- selection ---

// Dependencies: parent maps an item to the new folder (mkdir) or the
// restored item (an undo's restore) its target lies directly in (the
// server's rule: only an EARLIER mkdir or restore counts); children is the
// reverse. A target is the path of a mkdir or restore, the "to" of a move.
export interface Dependencies {
  parent: Map<string, string>
  children: Map<string, string[]>
}

export const dependencies = (items: ReorgItem[]): Dependencies => {
  const parent = new Map<string, string>()
  const children = new Map<string, string[]>()
  const mkdirs = new Map<string, string>() // path -> id, of the earlier items
  const makes = (op: string) => op === ('mkdir' satisfies ItemOp) || op === ('restore' satisfies ItemOp)
  for (const it of items) {
    const target = makes(it.op) ? it.path : it.op === ('move' satisfies ItemOp) ? it.to : undefined
    if (target !== undefined) {
      const dep = mkdirs.get(dirname(cleanPath(target)))
      if (dep !== undefined) {
        parent.set(it.id, dep)
        children.set(dep, [...(children.get(dep) ?? []), it.id])
      }
    }
    if (makes(it.op) && it.path !== undefined) {
      const p = cleanPath(it.path)
      if (!mkdirs.has(p)) mkdirs.set(p, it.id)
    }
  }
  return { parent, children }
}

// setItems returns the selection with these items ticked or unticked.
// Unticking a new folder unticks everything that goes into it (also
// nested); ticking an item ticks the new folders it needs, so the
// selection is always one the server accepts.
export const setItems = (sel: Set<string>, ids: string[], on: boolean, deps: Dependencies): Set<string> => {
  const out = new Set(sel)
  const todo = [...ids]
  const seen = new Set<string>()
  while (todo.length > 0) {
    const id = todo.pop()!
    if (seen.has(id)) continue
    seen.add(id)
    if (on) {
      out.add(id)
      const p = deps.parent.get(id)
      if (p !== undefined) todo.push(p)
    } else {
      out.delete(id)
      todo.push(...(deps.children.get(id) ?? []))
    }
  }
  return out
}

export type CheckState = 'on' | 'off' | 'mixed' | 'none'

// checkState is the state of a checkbox over these items: none when it
// covers no item.
export const checkState = (sel: Set<string>, ids: string[]): CheckState => {
  if (ids.length === 0) return 'none'
  let n = 0
  for (const id of ids) if (sel.has(id)) n++
  return n === 0 ? 'off' : n === ids.length ? 'on' : 'mixed'
}

// itemsPayload is the decision's "items": undefined when every item is
// ticked (a plain approval), else the ticked ids in the order of the
// arguments (an empty list means nothing is ticked).
export const itemsPayload = (allIds: string[], sel: Set<string>): string[] | undefined => {
  const picked = allIds.filter((id) => sel.has(id))
  return picked.length === allIds.length ? undefined : picked
}
