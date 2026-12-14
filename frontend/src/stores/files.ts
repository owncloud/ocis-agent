import { defineStore } from 'pinia'
import { ref, shallowRef } from 'vue'
import { useAgentStore, type SessionHandle, type StoreEvent } from './agent'
import { describeError, isAbortError } from '../api/errors'
import { listOf } from '../util/lists'
import { coalesce } from '../util/coalesce'
import { selectionKey, type FileItem, type Selection } from '../files/selection'
import type { Conversation, Skill } from '../api/types'

// The most earlier conversations the panel offers to continue.
export const EARLIER_MAX = 3
// How many of the newest conversations holding the first item are read
// (one page) to find them: the server filters by one file id only, so
// conversations about larger selections that include it are read and
// dropped too. An exact match older than these 20 is not offered (it is
// still in the chat list); one page keeps the panel to one request.
export const EARLIER_READ = 20

// contextKey is a conversation's context as a selectionKey ('' without one).
export const contextKey = (c: Pick<Conversation, 'context'>): string =>
  Array.isArray(c.context) ? c.context.map((i) => i.file_id).sort().join('\n') : ''

// sameItems tells whether a conversation is about exactly these items.
const sameItems = (c: Conversation, key: string): boolean => key !== '' && contextKey(c) === key

// useFilesStore holds what the Files sidebar panel needs beside the chat
// store: the skills (read once per session) and the earlier conversations
// about the selection. It refreshes on the agent store's events only while
// attached (the panel is mounted).
export const useFilesStore = defineStore('ocis-agent-files', () => {
  const agent = useAgentStore()

  const skills = shallowRef<Skill[]>([])
  const skillsLoaded = ref(false)

  const items = shallowRef<FileItem[]>([])
  const key = ref('')
  const earlier = shallowRef<Conversation[]>([])
  const earlierLoaded = ref(false)
  const earlierError = ref<string | null>(null)

  let bound: SessionHandle | null = null
  let gen = 0 // grows on reset and on every new selection

  const session = (): SessionHandle | null => {
    const s = agent.session()
    if (s !== bound) {
      if (bound !== null) reset()
      bound = s
    }
    return s
  }

  let skillsInflight: Promise<void> | null = null
  // loadSkills reads the skills once per session; a failure leaves the list
  // empty (no chips) and is tried again on the next call.
  const loadSkills = (): Promise<void> => {
    const s = session()
    if (!s || skillsLoaded.value) return Promise.resolve()
    if (skillsInflight) return skillsInflight
    const p: Promise<void> = (async () => {
      try {
        const v = await s.client.listSkills(s.signal)
        if (bound !== s) return
        const list = (v as { skills?: unknown })?.skills
        skills.value = Array.isArray(list)
          ? (list as Skill[]).filter((x) => x && typeof x.name === 'string' && typeof x.title === 'string')
          : []
        skillsLoaded.value = Array.isArray(list)
      } catch {
        // no chips: the panel works without skills
      }
    })()
    skillsInflight = p
    void p.finally(() => {
      if (skillsInflight === p) skillsInflight = null
    })
    return p
  }

  const earlierRefresh = coalesce(async () => {
    const s = session()
    const k = key.value
    const first = items.value[0]
    if (!s || !first) return
    const g = gen
    try {
      const v = await s.client.listConversations({ fileId: first.fileId, limit: EARLIER_READ }, s.signal)
      if (g !== gen) return
      earlier.value = listOf<Conversation>(v, 'conversations')
        .items.filter((c) => sameItems(c, k))
        .slice(0, EARLIER_MAX)
      earlierLoaded.value = true
      earlierError.value = null
    } catch (e) {
      if (g !== gen || isAbortError(e)) return
      earlierError.value = describeError(e, s.gettext)
      agent.reportError(e)
    }
  })

  // setSelection makes sel the panel's selection; a new one forgets the
  // earlier conversations of the one before and reads its own.
  const setSelection = (sel: Selection): void => {
    session()
    const k = selectionKey(sel)
    if (k === key.value) {
      // set before the session started (the panel showed another space):
      // read it now
      if (k !== '' && !earlierLoaded.value) void earlierRefresh()
      return
    }
    gen++
    earlierRefresh.clear()
    stale = false
    key.value = k
    items.value = sel.kind === 'personal' ? sel.items : []
    earlier.value = []
    earlierLoaded.value = false
    earlierError.value = null
    if (k !== '') void earlierRefresh()
  }

  const refreshEarlier = (): Promise<void> => (key.value ? earlierRefresh() : Promise.resolve())

  // While the panel shows a conversation the list is hidden: a change only
  // marks it stale, and showing it again reads it once (read: in any case).
  let shown = true
  let stale = false
  const setEarlierShown = (v: boolean, read = false): void => {
    shown = v
    if (v && (stale || read)) {
      stale = false
      void refreshEarlier()
    }
  }
  const earlierChanged = (): Promise<void> => {
    if (shown) return refreshEarlier()
    stale = true
    return Promise.resolve()
  }

  const onEvent = async (e: StoreEvent) => {
    if (e.type === 'reset') {
      reset()
      return
    }
    if (!session()) return
    if (e.type === 'refresh') await Promise.all([loadSkills(), earlierChanged()])
    else if (e.kinds.includes('messages')) await earlierChanged()
  }

  const attach = (): (() => void) => {
    session()
    return agent.subscribe(onEvent)
  }

  // reset forgets everything: a later session may be another user's.
  const reset = () => {
    gen++
    earlierRefresh.clear()
    stale = false
    skillsInflight = null
    skills.value = []
    skillsLoaded.value = false
    items.value = []
    key.value = ''
    earlier.value = []
    earlierLoaded.value = false
    earlierError.value = null
    bound = agent.session()
  }

  return {
    skills,
    skillsLoaded,
    key,
    earlier,
    earlierLoaded,
    earlierError,
    attach,
    loadSkills,
    setSelection,
    refreshEarlier,
    setEarlierShown,
    reset
  }
})
