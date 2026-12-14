<template>
  <section ref="root" class="agent-files" :aria-label="$gettext('Agent')">
    <p v-if="selection.kind === 'other'" class="agent-files-note" v-text="$gettext('The agent works in your personal files for now.')" />
    <p
      v-else-if="selection.kind === 'reserved'"
      class="agent-files-note"
      v-text="$gettext('The agent’s own folder and what is in it cannot be chosen here. Select other files or folders.')"
    />
    <p
      v-else-if="selection.kind === 'too_many'"
      class="agent-files-note"
      v-text="$gettext('The agent can be asked about at most 20 items at a time. Select fewer.')"
    />
    <template v-else-if="selection.kind === 'personal'">
      <div v-if="!agent.status" class="agent-files-state">
        <ErrorState
          v-if="agent.errors.status"
          compact
          :title="agent.errors.status"
          :icon="agent.serviceDown ? 'wifi-off' : 'error-warning'"
          :busy="agent.loading.status || agent.reconnecting"
          @retry="agent.retryNow()"
        />
        <LoadingState v-else variant="spinner" :label="$gettext('Loading the agent')" />
      </div>
      <div v-else-if="notEnrolled" class="agent-files-note">
        <p v-text="$gettext('Set up the agent to ask it about your files.')" />
        <router-link :to="{ name: `${APPID}-home` }" v-text="$gettext('Set up the agent')" />
      </div>
      <template v-else>
        <div class="agent-files-about">
          <span class="agent-label" v-text="$gettext('About')" />
          <ul class="agent-files-items">
            <li v-for="it in shownItems" :key="it.fileId" class="agent-files-item">
              <oc-icon :name="it.type === 'folder' ? 'folder' : 'file'" size="small" />
              <TextBlock :text="it.name" wrap="nowrap" />
            </li>
            <li
              v-if="hiddenItems > 0"
              class="agent-files-item agent-meta"
              v-text="interpolate($ngettext('and %{n} more', 'and %{n} more', hiddenItems), { n: hiddenItems })"
            />
          </ul>
        </div>

        <template v-if="!openId">
          <div v-if="files.earlier.length > 0" class="agent-files-earlier">
            <h3 class="agent-label" v-text="$gettext('Earlier conversations')" />
            <ul>
              <li v-for="c in files.earlier" :key="c.id">
                <span class="agent-files-earlier-title">
                  <TextBlock v-if="c.title" :text="c.title" wrap="nowrap" />
                  <span v-else v-text="$gettext('New conversation')" />
                </span>
                <time v-if="c.updated_at" class="agent-meta" :datetime="c.updated_at" v-text="formatTime(c.updated_at)" />
                <oc-button
                  appearance="outline"
                  size="small"
                  :aria-label="continueLabel(c)"
                  @click="continueWith(c.id)"
                  v-text="$gettext('Continue')"
                />
              </li>
            </ul>
          </div>
          <p v-if="files.earlierError && files.earlier.length === 0" class="agent-meta" role="status" v-text="files.earlierError" />
          <p
            class="agent-files-intro agent-meta"
            v-text="
              applicable.length > 0
                ? $gettext('Ask the agent about this, or pick a skill below.')
                : $gettext('Ask the agent about this.')
            "
          />
          <div class="agent-files-spacer" />
        </template>

        <template v-else>
          <div class="agent-files-head">
            <h3 class="agent-files-title">
              <TextBlock v-if="title" :text="title" wrap="nowrap" />
              <span v-else v-text="$gettext('New conversation')" />
            </h3>
            <oc-button appearance="raw" size="small" @click="fresh" v-text="$gettext('New conversation')" />
            <router-link
              class="agent-files-open"
              :to="{ name: `${APPID}-chat-conversation`, params: { id: openId } }"
              v-text="$gettext('Open in Chat')"
            />
          </div>
          <ErrorState
            v-if="chat.messagesError && (!chat.messagesLoaded || !agent.serviceDown)"
            compact
            :title="chat.messagesError"
            :icon="agent.serviceDown ? 'wifi-off' : 'error-warning'"
            :busy="chat.messagesLoading"
            @retry="chat.refreshOpen()"
          />
          <EmptyState
            v-if="chat.missing"
            role="alert"
            icon="chat-delete"
            :title="$gettext('This conversation no longer exists.')"
          />
          <LoadingState
            v-else-if="!chat.messagesLoaded && !chat.messagesError"
            variant="bubbles"
            :count="2"
            :label="$gettext('Loading the messages')"
          />
          <Thread
            v-if="chat.messagesLoaded && !chat.missing"
            :key="openId"
            ref="threadView"
            :messages="chat.thread"
            :notices="chat.notices"
            :partials="chat.partials"
            :job-approvals="chat.jobApprovals"
            :older-cursor="chat.olderCursor"
            :older-loading="chat.olderLoading"
            :older-error="chat.olderError"
            :loaded="chat.messagesLoaded"
            @load-older="chat.loadOlder()"
            @approvals-settled="chat.reloadJobApprovals()"
          />
        </template>

        <SkillComposer
          ref="composer"
          v-model="draft"
          :skills="applicable"
          :known="knownNames"
          :active="activeSkill"
          :skip-skill="skipSkill"
          :bound="!!openId && chat.currentConversation?.skill_bound === true"
          :sending="openId ? chat.sending : chat.starting"
          :disabled="chat.missing && !!openId"
          :error="openId ? chat.sendError : freshError"
          @send="send"
          @clear-skill="clearSkill"
          @restore-skill="skipSkill = false"
        />
      </template>
    </template>
  </section>
</template>

<script setup lang="ts">
import '../../styles/agent.css'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useGettext } from 'vue3-gettext'
import TextBlock from '../../components/TextBlock.vue'
import EmptyState from '../../components/state/EmptyState.vue'
import ErrorState from '../../components/state/ErrorState.vue'
import LoadingState from '../../components/state/LoadingState.vue'
import Thread from '../chat/Thread.vue'
import SkillComposer from './SkillComposer.vue'
import { APPID } from '../../appid'
import { usePlatform } from '../../platform'
import { useAgentStore } from '../../stores/agent'
import { useChatStore, type SendError } from '../../stores/chat'
import { useFilesStore } from '../../stores/files'
import { provideDecisions } from '../approvals/decisions'
import { selectionKey, type Selection } from '../../files/selection'
import { contextKey } from '../../stores/files'
import { activeSkill as activeSkillOf, applicableSkills } from '../../util/skills'
import { formatTime } from '../../util/format'
import { visibleText } from '../../util/visibleText'
import type { Conversation } from '../../api/types'

// FilesPanel is the agent in the Files app's sidebar: a chat about the
// selected items of the user's personal space. It joins the agent's
// session (one event stream with the app, see hold) and uses the chat
// store for the open conversation: the earlier conversations about exactly
// these items can be continued, a new one is created with the selection on
// the first send. Other spaces and too many items get a short text, a user
// who has not set up the agent a link to do so. Names are file data and
// shown as plain text.
const props = defineProps<{ selection: Selection }>()
const agent = useAgentStore()
const chat = useChatStore()
const files = useFilesStore()
const platform = usePlatform()
const { $gettext, $ngettext, interpolate } = useGettext()
provideDecisions()

// the most item names the panel lists
const MAX_SHOWN = 3
// how long the session is kept after the panel is hidden or shows no
// personal items
const LEAVE_GRACE_MS = 5_000

const items = computed(() => (props.selection.kind === 'personal' ? props.selection.items : []))
const key = computed(() => selectionKey(props.selection))
const shownItems = computed(() => items.value.slice(0, MAX_SHOWN))
const hiddenItems = computed(() => Math.max(0, items.value.length - MAX_SHOWN))
const notEnrolled = computed(() => agent.status?.enrolled === false || chat.needsEnrol)

const applicable = computed(() => applicableSkills(files.skills, items.value))
const knownNames = computed(() => files.skills.map((s) => s.name))
const known = computed(() => new Set(knownNames.value))

// the conversation shown here (null: a new one starts with the next send)
const openId = ref<string | null>(null)
const skipSkill = ref(false)
const title = computed(() => (openId.value ? (chat.currentConversation?.title ?? '') : ''))

const activeSkill = computed(() => {
  if (!openId.value) return null
  const name = activeSkillOf(chat.currentConversation, known.value)
  return files.skills.find((s) => s.name === name) ?? null
})

// the drafts of new conversations, by selection (in memory only)
const freshDrafts = reactive<Record<string, string>>({})
const draft = computed({
  get: () => (openId.value ? (chat.draftByConversation[openId.value] ?? '') : (freshDrafts[key.value] ?? '')),
  set: (v: string) => {
    const store = openId.value ? chat.draftByConversation : freshDrafts
    const k = openId.value ?? key.value
    if (v === '') delete store[k]
    else store[k] = v
    if (!openId.value) freshError.value = null
  }
})

// the refusal of a first send (startConversation's onError: the chat
// store's landing error belongs to the app's chat landing)
const freshError = shallowRef<SendError | null>(null)

const composer = ref<{ focus: () => void } | null>(null)
const threadView = ref<{ toBottom: () => void } | null>(null)

const continueLabel = (c: Conversation) =>
  interpolate(
    $gettext('Continue “%{title}”'),
    { title: visibleText(c.title || $gettext('New conversation')).text },
    true
  )

const show = async (id: string) => {
  openId.value = id
  files.setEarlierShown(false)
  skipSkill.value = false
  chat.syncSession()
  if (chat.current === id && chat.messagesLoaded) await chat.refreshOpen()
  else await chat.openConversation(id)
}

const continueWith = async (id: string) => {
  await show(id)
  await nextTick()
  composer.value?.focus()
}

const fresh = async () => {
  openId.value = null
  skipSkill.value = false
  chat.closeConversation()
  files.setEarlierShown(true, true) // the conversation just left may be new in it
  await nextTick()
  composer.value?.focus()
}

const clearSkill = async () => {
  skipSkill.value = true
  await nextTick()
  composer.value?.focus()
}

const send = async (text: string) => {
  let sent: boolean
  const id = openId.value
  if (id) {
    sent = await chat.sendTo(id, text) // the conversation shown here, whatever the store has open
  } else {
    // The conversation is opened and sent to only if the panel still shows
    // these items and the server stored exactly them. A changed selection
    // leaves it, with the text as its only draft, at the top of the earlier
    // list of its items; a context that differs deletes it again.
    const k = key.value
    freshError.value = null
    sent = await chat.startConversation(
      text,
      (cid, c) => {
        if (contextKey(c) !== k) {
          freshError.value = {
            code: 'selection_changed',
            message: $gettext('The selection changed. Reload the folder and try again.')
          }
          void chat.discardConversation(cid)
          return false
        }
        delete freshDrafts[k] // the text is the conversation's draft now
        if (key.value !== k || openId.value !== null) return false
        void show(cid)
      },
      {
        context: items.value.map((i) => ({ path: i.path, name: i.name })),
        onError: (e) => {
          if (key.value === k) freshError.value = e
        }
      }
    )
  }
  if (sent) skipSkill.value = false
  await nextTick()
  if (sent) threadView.value?.toBottom()
  composer.value?.focus()
}

// a new selection is a new conversation (the context never changes)
watch(key, (k, old) => {
  files.setSelection(props.selection)
  if (k === old) return
  freshError.value = null
  if (openId.value) {
    openId.value = null
    chat.closeConversation()
  }
  files.setEarlierShown(true)
  skipSkill.value = false
})

// The session (and its event stream) is held only while the panel shows a
// selection of the personal space: other spaces need nothing from the agent.
let release: (() => void) | null = null
let detachChat: (() => void) | null = null
let detachFiles: (() => void) | null = null
const join = () => {
  if (release) return
  release = agent.hold({ platform, gettext: $gettext })
  detachChat = chat.attach()
  detachFiles = files.attach()
  files.setEarlierShown(openId.value === null) // the store outlives a panel
  files.setSelection(props.selection)
  void files.loadSkills()
  if (openId.value) void show(openId.value) // shown again: read it (a new session forgot it)
}
const leave = () => {
  detachFiles?.()
  detachChat?.()
  release?.()
  detachFiles = detachChat = release = null
}
// The host's sidebar renders every visible panel and marks all but the
// active one inert: the panel joins only while it is shown, so an open
// sidebar does not hold an event stream (they are capped per user).
const root = ref<HTMLElement | null>(null)
const shown = ref(true)
let leaveTimer: ReturnType<typeof setTimeout> | null = null
const cancelLeave = () => {
  if (leaveTimer !== null) clearTimeout(leaveTimer)
  leaveTimer = null
}
let observer: MutationObserver | null = null
onMounted(() => {
  const frame = root.value?.closest('.sidebar-panel')
  if (frame) {
    const read = () => {
      shown.value = !frame.hasAttribute('inert')
    }
    read()
    observer = new MutationObserver(read)
    observer.observe(frame, { attributes: true, attributeFilter: ['inert'] })
  }
  watch(
    () => props.selection.kind === 'personal' && shown.value,
    (need) => {
      if (need) {
        cancelLeave()
        join()
      } else leaveSoon()
    },
    { immediate: true }
  )
})
// a short grace: switching sidebar panels or items keeps the stream, and
// so does a navigation away (Open in Chat): the app's layout holds the
// session before the panel lets it go, so the session, its sends in flight
// and the chat store's state carry over
const leaveSoon = () => {
  if (!release || leaveTimer !== null) return
  leaveTimer = setTimeout(() => {
    leaveTimer = null
    leave()
  }, LEAVE_GRACE_MS)
}
onBeforeUnmount(() => {
  observer?.disconnect()
  observer = null
  leaveSoon()
})
</script>

<style>
.agent-files {
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-3);
  height: 100%;
  min-height: 24rem;
  min-width: 0;
}
.agent-files-note,
.agent-files-state {
  margin: 0;
  padding: var(--agent-space-3) 0;
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-2);
}
.agent-files-note p {
  margin: 0;
}
.agent-files-about {
  display: flex;
  flex-direction: column;
  gap: var(--agent-space-1);
}
.agent-files-items {
  display: flex;
  flex-wrap: wrap;
  gap: var(--agent-space-1) var(--agent-space-3);
  margin: 0;
  padding: 0;
  list-style: none;
}
.agent-files-item {
  display: inline-flex;
  align-items: center;
  gap: var(--agent-space-1);
  min-width: 0;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
}
.agent-files-earlier ul {
  display: flex;
  flex-direction: column;
  margin: var(--agent-space-1) 0 0;
  padding: 0;
  list-style: none;
  border: var(--agent-line);
  border-radius: var(--agent-radius-m);
}
.agent-files-earlier li {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto auto;
  align-items: center;
  gap: var(--agent-space-2);
  padding: var(--agent-space-2) var(--agent-space-3);
}
.agent-files-earlier li + li {
  border-top: var(--agent-line);
}
.agent-files-earlier h3 {
  margin: 0;
}
.agent-files-earlier-title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.agent-files-intro {
  margin: 0;
}
.agent-files-spacer {
  flex: 1 1 auto;
}
.agent-files-head {
  display: flex;
  align-items: center;
  gap: var(--agent-space-2);
  min-width: 0;
}
.agent-files-title {
  flex: 1 1 auto;
  min-width: 0;
  margin: 0;
  font-size: var(--agent-font-m);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.agent-files-open {
  flex: none;
  font-size: var(--agent-font-s);
}
.agent-files .agent-thread-scroll {
  min-height: 12rem;
  padding: var(--agent-space-2) 0;
}
/* the host's panel body scrolls the whole panel: the send box stays in view */
.agent-files .agent-skill-composer {
  position: sticky;
  bottom: 0;
  z-index: 1;
  background: var(--oc-color-background-default);
  margin: 0 calc(-1 * var(--agent-space-2));
  border: var(--agent-line);
  border-radius: var(--agent-radius-m);
}
</style>
