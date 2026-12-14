import { MAX_CONTEXT_ITEMS } from '../api/client'

// The Files app's sidebar and actions describe the selection with the
// host's resources. selectionOf turns them into what the agent may be asked
// about: plain values, read duck-typed, so nothing here depends on the host's
// packages (index.ts passes them in).

// HostResource is the part of a web-client Resource this reads.
export interface HostResource {
  id?: unknown
  fileId?: unknown
  storageId?: unknown
  path?: unknown
  name?: unknown
  type?: unknown
  isFolder?: unknown
  driveType?: unknown
}

// HostContext is the sidebar panel context (root is the space shown, if any).
export interface HostContext {
  root?: HostResource | null
  items?: HostResource[] | null
}

// One selected file or folder of the user's personal space. path and name
// are file data: untrusted text.
export interface FileItem {
  path: string
  name: string
  type: 'file' | 'folder'
  fileId: string
}

// personal: items the agent can be asked about; other: a space the agent
// does not work in yet (project spaces, shares, mount points); reserved:
// the agent's own folder or anything in it (memory.IsReserved); too_many:
// more items than a conversation takes; none: nothing to show the panel
// for (no selection, the drive root, a space itself). With nothing
// selected the host passes the current folder as the item.
export type Selection =
  | { kind: 'personal'; items: FileItem[] }
  | { kind: 'other' }
  | { kind: 'reserved' }
  | { kind: 'too_many' }
  | { kind: 'none' }

const str = (v: unknown): string => (typeof v === 'string' ? v : '')

// Drive types of what another user shares: the agent does not work there.
const SHARED_DRIVES: readonly string[] = ['share', 'mountpoint']

// The agent's own folder (memory.Root). isReserved mirrors the server's
// memory.IsReserved: the cleaned path, compared without case, is the folder
// or below it.
const AGENT_ROOT = '/.ocis-agent'
const cleanPath = (p: string): string => {
  const out: string[] = []
  for (const seg of p.split('/')) {
    if (seg === '' || seg === '.') continue
    if (seg === '..') out.pop()
    else out.push(seg)
  }
  return '/' + out.join('/')
}
export const isReserved = (p: string): boolean => {
  const c = cleanPath(p).toLowerCase()
  return c === AGENT_ROOT || c.startsWith(AGENT_ROOT + '/')
}

const itemOf = (r: HostResource): FileItem | null => {
  const path = str(r.path)
  const fileId = str(r.fileId)
  if (!path.startsWith('/') || path === '/' || fileId === '') return null
  const folder = r.isFolder === true || r.type === 'folder'
  const name = str(r.name) || path.slice(path.lastIndexOf('/') + 1)
  return { path, name, type: folder ? 'folder' : 'file', fileId }
}

// selectionOf describes ctx; personalSpaceId is the id of the user's own
// personal space (undefined while unknown: never personal then). An item
// belongs to it when the space shown is that space, or, without a space
// (search results, favourites), when its storage id is that space's id.
// Shares and mount points are another user's: other. A space itself and
// the drive root have nothing to ask about: none.
export const selectionOf = (ctx: HostContext, personalSpaceId: string | undefined): Selection => {
  const raw = (Array.isArray(ctx.items) ? ctx.items : []).filter((r): r is HostResource => !!r && typeof r === 'object')
  if (raw.length === 0 || raw.length !== (ctx.items?.length ?? 0)) return { kind: 'none' }
  if (raw.some((r) => SHARED_DRIVES.includes(str(r.driveType)))) return { kind: 'other' }
  if (raw.some((r) => r.type === 'space' || str(r.driveType) !== '')) return { kind: 'none' }
  const root = ctx.root
  if (root && SHARED_DRIVES.includes(str(root.driveType))) return { kind: 'other' }
  if (!personalSpaceId) return { kind: 'other' }
  const own = root
    ? str(root.driveType) === 'personal' && str(root.id) === personalSpaceId
    : raw.every((r) => str(r.storageId) === personalSpaceId)
  // an item of another space listed in the own one (never expected) is other too
  if (!own || raw.some((r) => str(r.storageId) !== '' && str(r.storageId) !== personalSpaceId)) {
    return { kind: 'other' }
  }
  const items: FileItem[] = []
  for (const r of raw) {
    const it = itemOf(r)
    if (!it) return { kind: 'none' } // the drive root, or an item without a path or id
    items.push(it)
  }
  if (items.some((i) => isReserved(i.path))) return { kind: 'reserved' }
  if (items.length > MAX_CONTEXT_ITEMS) return { kind: 'too_many' }
  return { kind: 'personal', items }
}

// selectionKey identifies a personal selection independent of its order
// ('' for any other).
export const selectionKey = (s: Selection): string =>
  s.kind === 'personal' ? s.items.map((i) => i.fileId).sort().join('\n') : ''
