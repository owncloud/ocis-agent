import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { apiErr, json } from '../test/fixtures'
import { fakeServer, startStore, type Handler } from '../test/server'
import { chatHandler, chatState, contextItemOf, conversationOf, type ChatState } from '../test/chat'
import { EARLIER_MAX, useFilesStore } from './files'
import type { Selection } from '../files/selection'
import type { Skill } from '../api/types'

let detach: (() => void) | undefined
afterEach(() => {
  detach?.()
  detach = undefined
})

const SKILLS: Skill[] = [
  { name: 'tidy', title: 'Tidy this folder', description: 'd', accepts: 'folder', min_items: 1, max_items: 1 }
]

const setup = async (st: ChatState, extra?: Handler) => {
  const server = fakeServer((c) => {
    const r = extra?.(c)
    if (r) return r
    if (c.path === '/skills') return json({ skills: SKILLS })
    return chatHandler(st)(c)
  })
  const agent = await startStore(server)
  const files = useFilesStore()
  detach = files.attach()
  return { server, files, ...agent }
}

const sel = (...paths: string[]): Selection => ({
  kind: 'personal',
  items: paths.map((p) => ({ path: p, name: p.slice(1), type: p.includes('.') ? 'file' : 'folder', fileId: 'f' + p }))
})

const about = (id: string, ...paths: string[]) => conversationOf(id, { context: paths.map((p) => contextItemOf(p)) })

describe('useFilesStore', () => {
  it('lists up to three earlier conversations about exactly the selection', async () => {
    const st = chatState({
      conversations: [
        about('c5', '/Downloads'),
        about('c4', '/Downloads', '/a.pdf'),
        about('c3', '/Downloads'),
        conversationOf('c2'),
        about('c1', '/Downloads'),
        about('c0', '/Downloads')
      ]
    })
    const { files, server } = await setup(st)
    files.setSelection(sel('/Downloads'))
    await flushPromises()
    expect(files.earlier.map((c) => c.id)).toEqual(['c5', 'c3', 'c1'])
    expect(EARLIER_MAX).toBe(3)
    const q = server.calls.find((c) => c.path === '/conversations')!.query
    expect(q.get('file_id')).toBe('f/Downloads')
    files.setSelection(sel('/a.pdf', '/Downloads'))
    await flushPromises()
    expect(files.earlier.map((c) => c.id)).toEqual(['c4'])
  })

  it('reads nothing for a selection that is not personal', async () => {
    const { files, server } = await setup(chatState())
    files.setSelection({ kind: 'other' })
    await flushPromises()
    expect(server.calls.some((c) => c.path === '/conversations')).toBe(false)
    expect(files.earlier).toEqual([])
    expect(files.earlierLoaded).toBe(false)
  })

  it('rereads on a messages change and keeps the list on a failure', async () => {
    const st = chatState({ conversations: [about('c1', '/D')] })
    let fail = false
    const { files, events } = await setup(st, (c) => (fail && c.path === '/conversations' ? apiErr(500, 'internal') : undefined))
    files.setSelection(sel('/D'))
    await flushPromises()
    st.conversations.unshift(about('c2', '/D'))
    await events().onChanged(['messages'])
    await flushPromises()
    expect(files.earlier.map((c) => c.id)).toEqual(['c2', 'c1'])
    fail = true
    await events().onChanged(['messages'])
    await flushPromises()
    expect(files.earlier.map((c) => c.id)).toEqual(['c2', 'c1'])
    expect(files.earlierError).toBeTruthy()
  })

  it('rereads only while the list is shown, and once when it is shown again', async () => {
    const st = chatState({ conversations: [about('c1', '/D')] })
    const { files, events, server } = await setup(st)
    files.setSelection(sel('/D'))
    await flushPromises()
    const reads = () => server.calls.filter((c) => c.path === '/conversations').length
    const n = reads()
    files.setEarlierShown(false) // a conversation is open in the panel
    await events().onChanged(['messages'])
    await events().onChanged(['messages'])
    await events().onPoll()
    await flushPromises()
    expect(reads()).toBe(n)
    st.conversations.unshift(about('c2', '/D'))
    files.setEarlierShown(true)
    await flushPromises()
    expect(reads()).toBe(n + 1)
    expect(files.earlier.map((c) => c.id)).toEqual(['c2', 'c1'])
    files.setEarlierShown(false)
    files.setEarlierShown(true) // nothing changed meanwhile: no read
    await flushPromises()
    expect(reads()).toBe(n + 1)
  })

  it('reads a new selection even while the list is hidden', async () => {
    const st = chatState({ conversations: [about('c1', '/D')] })
    const { files } = await setup(st)
    files.setEarlierShown(false)
    files.setSelection(sel('/D'))
    await flushPromises()
    expect(files.earlier.map((c) => c.id)).toEqual(['c1'])
  })

  it('reads the skills once per session', async () => {
    const { files, server, events } = await setup(chatState())
    await files.loadSkills()
    await files.loadSkills()
    await events().onReady()
    await flushPromises()
    expect(files.skills.map((s) => s.name)).toEqual(['tidy'])
    expect(server.calls.filter((c) => c.path === '/skills')).toHaveLength(1)
  })

  it('works with no skills and with a failing skills route', async () => {
    const { files } = await setup(chatState(), (c) => (c.path === '/skills' ? apiErr(500, 'internal') : undefined))
    await files.loadSkills()
    expect(files.skills).toEqual([])
    expect(files.skillsLoaded).toBe(false)
  })
})
