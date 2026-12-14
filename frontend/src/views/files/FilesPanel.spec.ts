import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import FilesPanel from './FilesPanel.vue'
import { PLATFORM_KEY } from '../../platform'
import { approvalOf, json, statusOf } from '../../test/fixtures'
import { fakeServer, startStore, type Handler } from '../../test/server'
import {
  answer,
  chatHandler,
  chatState,
  contextItemOf,
  conversationOf,
  jobOfMessage,
  userMessage,
  type ChatState
} from '../../test/chat'
import { useAgentStore } from '../../stores/agent'
import { useChatStore } from '../../stores/chat'
import type { Selection } from '../../files/selection'
import type { Skill } from '../../api/types'
import { reorgApprovalOf, reorgArgs } from '../../test/reorg'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

const SKILLS: Skill[] = [
  { name: 'compare', title: 'Compare', description: 'd', accepts: 'files', min_items: 2, max_items: 2 },
  { name: 'summarize', title: 'Summarize', description: 'd', accepts: 'any', min_items: 1, max_items: 1 },
  { name: 'tidy', title: 'Tidy this folder', description: 'd', accepts: 'folder', min_items: 1, max_items: 1 }
]

const sel = (...paths: string[]): Selection => ({
  kind: 'personal',
  items: paths.map((p) => {
    const c = contextItemOf(p)
    return { path: p, name: c.name, type: c.type as 'file' | 'folder', fileId: c.file_id }
  })
})
const about = (id: string, title: string, ...paths: string[]) =>
  conversationOf(id, { title, context: paths.map((p) => contextItemOf(p)) })

interface Opts {
  skills?: Skill[]
  extra?: Handler
}

const setup = async (st: ChatState, selection: Selection, o: Opts = {}) => {
  st.skills = (o.skills ?? SKILLS).map((s) => s.name)
  const server = fakeServer((c) => {
    const r = o.extra?.(c)
    if (r) return r
    if (c.path === '/skills') return json({ skills: o.skills ?? SKILLS })
    return chatHandler(st)(c)
  })
  const agent = await startStore(server)
  const push = vi.fn()
  wrapper = mount(FilesPanel, {
    props: { selection },
    global: { provide: { [PLATFORM_KEY as symbol]: agent.platform }, mocks: { $router: { push } } },
    attachTo: document.body
  })
  await flushPromises()
  return { w: wrapper, server, push, ...agent }
}

// setupWith mounts the panel as the only holder of the session (no app
// layout), with a quiet event client.
const setupWith = async (st: ChatState, selection: Selection = sel('/Downloads')) => {
  const server = fakeServer((c) => (c.path === '/skills' ? json({ skills: [] }) : chatHandler(st)(c)))
  const agent = await startStore(server)
  agent.store.stop()
  const origHold = agent.store.hold
  agent.store.hold = (o) => origHold({ ...o, createEvents: () => ({ start() {}, stop() {} }) })
  wrapper = mount(FilesPanel, {
    props: { selection },
    global: { provide: { [PLATFORM_KEY as symbol]: agent.platform } },
    attachTo: document.body
  })
  await flushPromises()
  return { w: wrapper, ...agent, chat: useChatStore() }
}

const button = (w: VueWrapper, label: string) => w.findAll('button').find((b) => b.text() === label)
const chips = (w: VueWrapper) => w.findAll('[role="group"] button').map((b) => b.text())
const type = async (w: VueWrapper, text: string) => {
  const ta = w.find('textarea')
  await ta.setValue(text)
  ta.element.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', cancelable: true }))
  await flushPromises()
}

describe('FilesPanel', () => {
  it('explains that other spaces are not supported yet', async () => {
    const { w, server } = await setup(chatState(), { kind: 'other' })
    expect(w.text()).toContain('The agent works in your personal files for now.')
    expect(w.find('textarea').exists()).toBe(false)
    expect(server.calls.some((c) => c.path === '/conversations')).toBe(false)
  })

  it('asks for fewer items over the limit', async () => {
    const { w } = await setup(chatState(), { kind: 'too_many' })
    expect(w.text()).toContain('at most 20')
    expect(w.find('textarea').exists()).toBe(false)
  })

  it('explains that the agent folder cannot be asked about', async () => {
    const { w, server } = await setup(chatState(), { kind: 'reserved' })
    expect(w.text()).toContain('The agent’s own folder and what is in it cannot be chosen here. Select other files or folders.')
    expect(w.find('textarea').exists()).toBe(false)
    expect(server.calls.some((c) => c.path === '/conversations')).toBe(false)
  })

  it('links to the enrolment when the agent is not set up', async () => {
    const { w } = await setup(chatState(), sel('/Downloads'), {
      extra: (c) => (c.path === '/status' ? json(statusOf({ enrolled: false })) : undefined)
    })
    expect(w.text()).toContain('Set up the agent')
    const link = w.find('a[data-to]')
    expect(JSON.parse(link.attributes('data-to')!)).toEqual({ name: 'agent-home' })
    expect(w.find('textarea').exists()).toBe(false)
  })

  it('names the selection as plain text', async () => {
    const { w } = await setup(chatState(), sel('/Downloads', '/a‮.pdf'))
    const about = w.find('.agent-files-about')
    expect(about.text()).toContain('Downloads')
    expect(about.html()).not.toContain('‮')
  })

  it('reads the earlier conversations when the selection moves from another space to personal items', async () => {
    const st = chatState({ conversations: [about('c1', 'First', '/Downloads')] })
    const { w, store } = await setupWith(st, { kind: 'other' })
    expect(store.session()).toBeNull() // other spaces hold nothing
    await w.setProps({ selection: sel('/Downloads') })
    await flushPromises()
    expect(w.findAll('.agent-files-earlier li').map((r) => r.find('.agent-files-earlier-title').text())).toEqual(['First'])
  })

  it('reads the earlier list again only once it is shown again', async () => {
    const st = chatState({ conversations: [about('c1', 'First', '/Downloads')], messages: { c1: [answer('m2', 'Sorted.')] } })
    const { w, server, events } = await setup(st, sel('/Downloads'))
    await w.find('.agent-files-earlier button').trigger('click')
    await flushPromises()
    const reads = () => server.calls.filter((c) => c.path === '/conversations' && c.query.get('file_id')).length
    const n = reads()
    await events().onChanged(['messages'])
    await flushPromises()
    expect(reads()).toBe(n)
    await button(w, 'New conversation')!.trigger('click')
    await flushPromises()
    expect(reads()).toBe(n + 1)
  })

  it('shows up to three earlier conversations and continues one', async () => {
    const st = chatState({
      conversations: [
        about('c4', 'Fourth', '/Downloads'),
        about('c3', 'Third', '/Downloads'),
        about('c2', 'Second', '/Downloads'),
        about('c1', 'First', '/Downloads')
      ],
      messages: { c3: [answer('m2', 'Sorted.'), userMessage('m1', jobOfMessage('j1', 'succeeded'), 'Sort it')] }
    })
    const { w } = await setup(st, sel('/Downloads'))
    const rows = w.findAll('.agent-files-earlier li')
    expect(rows.map((r) => r.find('.agent-files-earlier-title').text())).toEqual(['Fourth', 'Third', 'Second'])
    const cont = rows[1].find('button')
    expect(cont.text()).toBe('Continue')
    expect(cont.attributes('aria-label')).toBe('Continue “Third”')
    await cont.trigger('click')
    await flushPromises()
    expect(w.find('.agent-files-earlier').exists()).toBe(false)
    expect(w.find('[role="log"]').text()).toContain('Sorted.')
    // back to a fresh conversation
    await button(w, 'New conversation')!.trigger('click')
    await flushPromises()
    expect(w.find('[role="log"]').exists()).toBe(false)
    expect(w.findAll('.agent-files-earlier li')).toHaveLength(3)
  })

  it('creates the conversation with the selection on the first send', async () => {
    const st = chatState()
    const { w, server } = await setup(st, sel('/Downloads'))
    expect(w.find('[role="log"]').exists()).toBe(false)
    await type(w, 'What is in here?')
    const posts = server.calls.filter((c) => c.method === 'POST')
    expect(posts.map((c) => c.path)).toEqual(['/conversations', '/conversations/c100/messages'])
    expect(posts[0].body).toEqual({ context: [{ path: '/Downloads' }] })
    expect(posts[1].body).toEqual({ content: 'What is in here?' })
    expect(w.find('[role="log"]').text()).toContain('What is in here?')
    expect(w.find('textarea').element.value).toBe('')
    expect(document.activeElement).toBe(w.find('textarea').element)
  })

  it('keeps the text when the selection is refused', async () => {
    const { w } = await setup(chatState(), sel('/Downloads'), {
      extra: (c) =>
        c.method === 'POST' && c.path === '/conversations'
          ? json({ error: { code: 'bad_context', message: 'x', index: 0 } }, 400)
          : undefined
    })
    await type(w, 'Hello')
    expect(w.find('[role="alert"]').text()).toContain('“Downloads” cannot be used')
    expect(w.find('textarea').element.value).toBe('Hello')
    expect(useChatStore().landingError).toBeNull() // never shown on the app's landing
  })

  it('neither opens nor sends when the selection changes while the conversation is created', async () => {
    let release!: () => void
    const gate = new Promise<void>((r) => (release = r))
    const st = chatState()
    const handler = chatHandler(st)
    const { w, server } = await setup(st, sel('/Downloads'), {
      extra: (c) => (c.method === 'POST' && c.path === '/conversations' ? gate.then(() => handler(c)!) : undefined)
    })
    const ta = w.find('textarea')
    await ta.setValue('Tidy please')
    ta.element.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', cancelable: true }))
    await flushPromises()
    await w.setProps({ selection: sel('/a.pdf') })
    release()
    await flushPromises()
    expect(server.calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/conversations'])
    expect(w.find('[role="log"]').exists()).toBe(false)
    expect(w.find('.agent-files-about').text()).toContain('a.pdf')
    expect(useChatStore().draftByConversation['c100']).toBe('Tidy please')
    // back on the first selection, the new conversation is offered to
    // continue, and holds the only draft of the text
    await w.setProps({ selection: sel('/Downloads') })
    await flushPromises()
    expect(w.findAll('.agent-files-earlier li')).toHaveLength(1)
    expect(w.find('textarea').element.value).toBe('')
    await w.find('.agent-files-earlier button').trigger('click')
    await flushPromises()
    expect(w.find('textarea').element.value).toBe('Tidy please')
  })

  it('deletes a conversation the server stored about other items, and sends nothing', async () => {
    const st = chatState()
    const handler = chatHandler(st)
    const { w, server } = await setup(st, sel('/Downloads'), {
      extra: (c) => {
        if (c.method !== 'POST' || c.path !== '/conversations') return undefined
        void handler(c) // stores the conversation; the answer names another item
        st.conversations[0] = { ...st.conversations[0], context: [contextItemOf('/Other')] }
        return json(st.conversations[0], 201)
      }
    })
    await type(w, 'Hello')
    expect(server.calls.some((c) => c.method === 'POST' && c.path.endsWith('/messages'))).toBe(false)
    expect(server.calls.some((c) => c.method === 'DELETE' && c.path === '/conversations/c100')).toBe(true)
    expect(w.find('[role="alert"]').text()).toBe('The selection changed. Reload the folder and try again.')
    expect(w.find('[role="log"]').exists()).toBe(false)
    expect(w.find('textarea').element.value).toBe('Hello')
  })

  it('offers the skills that fit the selection', async () => {
    const folder = await setup(chatState(), sel('/Downloads'))
    expect(chips(folder.w)).toEqual(['Summarize', 'Tidy this folder'])
    folder.w.unmount()
    wrapper = undefined
    useAgentStore().stop()
    const one = await setup(chatState(), sel('/a.pdf'))
    expect(chips(one.w)).toEqual(['Summarize'])
    one.w.unmount()
    wrapper = undefined
    useAgentStore().stop()
    const two = await setup(chatState(), sel('/a.pdf', '/b.pdf'))
    expect(chips(two.w)).toEqual(['Compare'])
  })

  it('works without any skills', async () => {
    const { w } = await setup(chatState(), sel('/Downloads'), { skills: [] })
    expect(w.find('[role="group"]').exists()).toBe(false)
    expect(w.find('textarea').exists()).toBe(true)
  })

  it('sends /name for a chip, shows the inherited skill and drops it on request', async () => {
    const st = chatState()
    const { w, server, platform } = await setup(st, sel('/Downloads'))
    let clock = Date.UTC(2026, 0, 1, 12, 0, 0)
    platform.now.mockImplementation(() => (clock += 2000)) // past the send cooldown each time
    await button(w, 'Tidy this folder')!.trigger('click')
    await flushPromises()
    const sends = () => server.calls.filter((c) => c.method === 'POST' && c.path.endsWith('/messages')).map((c) => c.body)
    expect(sends()).toEqual([{ content: '/tidy' }])
    const chip = w.find('.agent-skill-active')
    expect(chip.text()).toContain('Tidy this folder')
    await type(w, 'keep the PDFs together')
    expect(sends().at(-1)).toEqual({ content: 'keep the PDFs together' })
    await w.find('.agent-skill-active button').trigger('click')
    await type(w, 'now without')
    expect(sends().at(-1)).toEqual({ content: '/ now without' })
    await flushPromises()
    // the server now keeps the conversation without a skill (skill_choice '', skill_bound)
    expect(w.find('.agent-skill-active-chip').exists()).toBe(false)
    expect(w.find('[role="status"].agent-skill-status').text()).toBe(
      'This conversation runs without a skill. Type / to choose one.'
    )
    // punctuation ends a /name, as on the server
    await type(w, '/summarize, briefly')
    expect(sends().at(-1)).toEqual({ content: '/summarize, briefly' })
  })

  it('starts fresh when the selection changes', async () => {
    const st = chatState({
      conversations: [about('c1', 'One', '/Downloads')],
      messages: { c1: [answer('m2', 'Sorted.'), userMessage('m1', jobOfMessage('j1', 'succeeded'), 'Sort it')] }
    })
    const { w } = await setup(st, sel('/Downloads'))
    await w.find('.agent-files-earlier button').trigger('click')
    await flushPromises()
    expect(w.find('[role="log"]').exists()).toBe(true)
    await w.setProps({ selection: sel('/a.pdf') })
    await flushPromises()
    expect(w.find('[role="log"]').exists()).toBe(false)
    expect(w.find('.agent-files-about').text()).toContain('a.pdf')
  })

  // the compact card, its counts and the review link are the chat's (#35)
  const reorgThread = async (args: ReturnType<typeof reorgArgs>) => {
    const st = chatState({
      conversations: [about('c1', 'One', '/Downloads')],
      messages: { c1: [userMessage('m1', jobOfMessage('j1', 'waiting_approval'), '/tidy')] },
      approvals: { j1: [reorgApprovalOf('a1', { job_id: 'j1', args })] }
    })
    const { w } = await setup(st, sel('/Downloads'))
    await w.find('.agent-files-earlier button').trigger('click')
    await flushPromises()
    return w.find('.agent-card--compact')
  }

  it('shows a reorganize proposal as the compact card with its counts and a review link', async () => {
    const args = reorgArgs()
    args.items = args.items.filter((it) => it.op !== 'trash')
    const card = await reorgThread(args)
    expect(card.find('[role="tree"]').exists()).toBe(false)
    expect(card.find('.agent-card-reorg-counts').text()).toBe('2 new folders, 3 moves, 0 to the trash')
    expect(card.findAll('button').some((b) => b.text().startsWith('Approve'))).toBe(true)
    expect(JSON.parse(card.find('.agent-card-review').attributes('data-to')!)).toEqual({
      name: 'agent-approvals',
      query: { approval: 'a1' }
    })
  })

  it('offers only Review for a proposal that moves items to the trash', async () => {
    const card = await reorgThread(reorgArgs())
    expect(card.findAll('button').some((b) => b.text().startsWith('Approve'))).toBe(false)
    const link = card.find('.agent-card-review')
    expect(link.text()).toBe('Review…')
    expect(JSON.parse(link.attributes('data-to')!)).toEqual({ name: 'agent-approvals', query: { approval: 'a1' } })
  })

  it('holds the session only while its sidebar panel is the active one', async () => {
    const server = fakeServer((c) => (c.path === '/skills' ? json({ skills: [] }) : chatHandler(chatState())(c)))
    const agent = await startStore(server)
    agent.store.stop() // the panel alone decides
    const host = document.createElement('div')
    host.className = 'sidebar-panel'
    host.setAttribute('inert', '')
    document.body.appendChild(host)
    const hold = vi.spyOn(agent.store, 'hold').mockImplementation(() => () => {})
    wrapper = mount(FilesPanel, {
      props: { selection: sel('/Downloads') },
      global: { provide: { [PLATFORM_KEY as symbol]: agent.platform } },
      attachTo: host
    })
    await flushPromises()
    expect(hold).not.toHaveBeenCalled()
    host.removeAttribute('inert')
    await flushPromises()
    expect(hold).toHaveBeenCalledTimes(1)
    wrapper.unmount()
    wrapper = undefined
    host.remove()
  })

  it('shows the open conversation again after the panel was hidden', async () => {
    const st = chatState({
      conversations: [about('c1', 'One', '/Downloads')],
      messages: { c1: [answer('m2', 'Sorted.'), userMessage('m1', jobOfMessage('j1', 'succeeded'), 'Sort it')] }
    })
    const server = fakeServer((c) => (c.path === '/skills' ? json({ skills: [] }) : chatHandler(st)(c)))
    const agent = await startStore(server)
    agent.store.stop()
    const origHold = agent.store.hold
    agent.store.hold = (o) => origHold({ ...o, createEvents: () => ({ start() {}, stop() {} }) })
    const host = document.createElement('div')
    host.className = 'sidebar-panel'
    document.body.appendChild(host)
    wrapper = mount(FilesPanel, {
      props: { selection: sel('/Downloads') },
      global: { provide: { [PLATFORM_KEY as symbol]: agent.platform } },
      attachTo: host
    })
    await flushPromises()
    await wrapper.find('.agent-files-earlier button').trigger('click')
    await flushPromises()
    await wrapper.find('textarea').setValue('half a thought')
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      host.setAttribute('inert', '')
      await flushPromises()
      vi.advanceTimersByTime(4_000)
      expect(agent.store.session()).not.toBeNull() // a short switch keeps the session
      host.removeAttribute('inert')
      await flushPromises()
      vi.advanceTimersByTime(10_000)
      expect(agent.store.session()).not.toBeNull()
      host.setAttribute('inert', '')
      await flushPromises()
      vi.advanceTimersByTime(5_000)
      expect(agent.store.session()).toBeNull()
      host.removeAttribute('inert')
      await flushPromises()
    } finally {
      vi.useRealTimers()
    }
    await flushPromises()
    expect(wrapper.find('[role="log"]').text()).toContain('Sorted.')
    // the unsent text survived the end of the session
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('half a thought')
    wrapper.unmount()
    wrapper = undefined
    host.remove()
    agent.store.hold = origHold
  })

  it('keeps the session (so a send in flight) and the draft when Open in Chat replaces the panel', async () => {
    const st = chatState({
      conversations: [about('c1', 'One', '/Downloads')],
      messages: { c1: [answer('m2', 'Sorted.'), userMessage('m1', jobOfMessage('j1', 'succeeded'), 'Sort it')] }
    })
    const { w, store, platform, chat } = await setupWith(st)
    await w.find('.agent-files-earlier button').trigger('click')
    await flushPromises()
    await w.find('textarea').setValue('half a thought')
    const before = store.session()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    let release: (() => void) | undefined
    try {
      // the route changes: the panel goes first, the app's layout holds next
      w.unmount()
      wrapper = undefined
      release = store.hold({ platform, gettext: (s) => s })
      vi.advanceTimersByTime(10_000)
    } finally {
      vi.useRealTimers()
    }
    expect(store.session()).toBe(before)
    expect(before!.signal.aborted).toBe(false)
    expect(chat.draftByConversation.c1).toBe('half a thought')
    release?.()
  })

  it('shares the session with the app and ends it with the last holder', async () => {
    const { w, store, platform } = await setup(chatState(), sel('/Downloads'))
    const release = store.hold({ platform, gettext: (s) => s })
    w.unmount()
    wrapper = undefined
    expect(store.session()).not.toBeNull()
    release()
  })

  it('ends the session a little after the last holder, the panel, is gone', async () => {
    const { w, store } = await setupWith(chatState())
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      w.unmount()
      wrapper = undefined
      vi.advanceTimersByTime(4_000)
      expect(store.session()).not.toBeNull()
      vi.advanceTimersByTime(1_000)
      expect(store.session()).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })
})
