<template>
  <div class="agent-skill-composer">
    <div :class="['agent-skill-active', { 'agent-skill-active--empty': !active }]">
      <template v-if="active && !skipSkill">
        <span class="agent-label" v-text="$gettext('Skill')" />
        <span class="agent-chip agent-chip--info agent-skill-active-chip">
          <TextBlock :text="active.title" wrap="normal" />
          <oc-button
            appearance="raw"
            size="small"
            :aria-label="interpolate($gettext('Stop using %{title}'), { title: visibleText(active.title).text }, true)"
            @click="emit('clear-skill')"
          >
            <oc-icon name="close" size="small" />
          </oc-button>
        </span>
      </template>
      <!-- always present, so a change of its text is announced -->
      <span class="agent-meta agent-skill-status" role="status" v-text="statusText" />
      <oc-button
        v-if="active && skipSkill"
        appearance="raw"
        size="small"
        :aria-label="interpolate($gettext('Keep using %{title}'), { title: visibleText(active.title).text }, true)"
        @click="undo"
        v-text="$gettext('Undo')"
      />
    </div>
    <div class="agent-skill-box">
      <ul
        v-if="open"
        :id="listId"
        class="agent-skill-list agent-surface"
        role="listbox"
        :aria-label="$gettext('Skills')"
      >
        <li
          v-for="(s, i) in suggestions"
          :id="`${listId}-${i}`"
          :key="s.name"
          role="option"
          :aria-selected="i === index ? 'true' : 'false'"
          :class="['agent-skill-option', { 'agent-skill-option--on': i === index }]"
          @mousedown.prevent="pick(s)"
        >
          <span class="agent-mono" v-text="'/' + s.name" />
          <TextBlock class="agent-skill-option-title" :text="s.title" wrap="normal" />
        </li>
      </ul>
      <Composer
        ref="composer"
        :model-value="modelValue"
        :sending="sending"
        :disabled="disabled"
        :hint="hint"
        :error="localError ?? error"
        :input-attrs="comboAttrs"
        @update:model-value="onInput"
        @keydown="onKeydown"
        @send="send(modelValue)"
      />
    </div>
    <div v-if="skills.length > 0" class="agent-skill-chips" role="group" :aria-label="$gettext('Skills')">
      <oc-button
        v-for="s in skills"
        :key="s.name"
        class="agent-skill-chip"
        appearance="outline"
        size="small"
        :disabled="disabled || sending"
        :title="visibleText(s.description).text"
        @click="chip(s)"
      >
        <TextBlock :text="s.title" wrap="nowrap" />
      </oc-button>
    </div>
  </div>
</template>

<script lang="ts">
// one id per instance (the listbox the textarea controls)
let lists = 0
</script>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useGettext } from 'vue3-gettext'
import Composer from '../chat/Composer.vue'
import TextBlock from '../../components/TextBlock.vue'
import { visibleText } from '../../util/visibleText'
import { commandLength, skillCommand } from '../../util/skills'
import { MAX_MESSAGE_BYTES, byteLength } from '../../util/chatText'
import type { Skill } from '../../api/types'
import type { SendError } from '../../stores/chat'

// SkillComposer is the chat's send box with the skills of a selection:
// a chip per applicable skill sends /name (with the typed text after it),
// a leading '/' offers them in a list (arrows move, Enter or Tab completes,
// Escape closes), and the skill the conversation inherits shows above the
// box (without one, a conversation the user bound to no skill says so). Removing it (clear-skill) makes the parent set skipSkill (undone
// with restore-skill until the next send), and the next message then
// starts with '/ ' so it runs without one, unless it names a skill itself. send carries
// the exact text to send; the parent sends it and clears the draft.
const props = withDefaults(
  defineProps<{
    modelValue: string
    skills: Skill[] // the skills that apply to the selection
    known: string[] // the names of all skills (a '/name' of another is plain text)
    active: Skill | null // the inherited skill
    skipSkill: boolean
    bound?: boolean // the user chose here before (skill_bound): the agent never picks one
    sending?: boolean
    disabled?: boolean
    hint?: string
    error?: SendError | null
  }>(),
  { sending: false, disabled: false, hint: '', error: null, bound: false }
)
const emit = defineEmits<{
  'update:modelValue': [string]
  send: [string]
  'clear-skill': []
  'restore-skill': []
}>()
const { $gettext, $ngettext, interpolate } = useGettext()

const listId = `agent-skill-list-${++lists}`

const PREFIX = /^\/([a-z0-9-]*)$/
const dismissed = ref(false)
const index = ref(0)

const suggestions = computed(() => {
  const m = PREFIX.exec(props.modelValue ?? '')
  if (!m) return []
  // an exact name first, so Enter can send it
  const list = props.skills.filter((s) => s.name.startsWith(m[1]))
  return [...list.filter((s) => s.name === m[1]), ...list.filter((s) => s.name !== m[1])]
})
const open = computed(() => !dismissed.value && !props.disabled && suggestions.value.length > 0)

watch(
  () => props.modelValue,
  (v, old) => {
    if (!PREFIX.test(v ?? '')) dismissed.value = false // a new '/' opens again
    if (v !== old) index.value = 0
  }
)

// the textarea keeps its own role; these states point it at the list
const comboAttrs = computed(() => ({
  'aria-autocomplete': 'list',
  'aria-controls': open.value ? listId : undefined,
  'aria-activedescendant': open.value ? `${listId}-${index.value}` : undefined
}))

const localError = ref<SendError | null>(null)
const onInput = (v: string) => {
  localError.value = null
  emit('update:modelValue', v)
}

const pick = (s: Skill) => {
  emit('update:modelValue', `/${s.name} `)
  dismissed.value = true
}

const onKeydown = (e: KeyboardEvent) => {
  // Safari ends a composition with isComposing false but keyCode 229 (as in Composer)
  if (!open.value || e.isComposing || e.keyCode === 229) return
  const n = suggestions.value.length
  switch (e.key) {
    case 'ArrowDown':
      index.value = (index.value + 1) % n
      break
    case 'ArrowUp':
      index.value = (index.value - 1 + n) % n
      break
    case 'Enter':
    case 'Tab': {
      if (e.shiftKey || e.ctrlKey || e.altKey || e.metaKey) return
      const s = suggestions.value[Math.min(index.value, n - 1)]
      // Enter on a complete /name sends it, like a composer without a list
      if (e.key === 'Enter' && props.modelValue === `/${s.name}`) return
      pick(s)
      break
    }
    case 'Escape':
      dismissed.value = true
      break
    default:
      return
  }
  e.preventDefault()
  e.stopPropagation() // Escape must not close the host's sidebar
}

// the text as it goes to the server: after the user removed the inherited
// skill, a plain message starts with '/ ' (a lone slash runs without one)
// (an unknown '/name' is plain text on the server and would inherit too)
const DROP = '/ '
const send = (text: string) => {
  localError.value = null
  const c = skillCommand(text)
  const chooses = c === '' || (c !== null && props.known.includes(c))
  if (!props.active || !props.skipSkill || chooses) {
    emit('send', text)
    return
  }
  const out = DROP + text
  const over = byteLength(out) - MAX_MESSAGE_BYTES
  if (over > 0) {
    localError.value = {
      code: 'too_long',
      message: interpolate(
        $ngettext(
          'Without the skill the message is longer than %{max} bytes. Shorten it by %{n} byte.',
          'Without the skill the message is longer than %{max} bytes. Shorten it by %{n} bytes.',
          over
        ),
        { max: MAX_MESSAGE_BYTES, n: over },
        true
      )
    }
    return
  }
  emit('send', out)
}

// a chip replaces a leading /name (or lone /) of the draft
const chip = (s: Skill) => {
  localError.value = null
  const draft = props.modelValue ?? ''
  // what ended a replaced command (whitespace or punctuation) stays with the rest
  const cut = commandLength(draft)
  const rest = draft.slice(cut)
  const out = rest.trim() === '' ? `/${s.name}` : cut > 0 ? `/${s.name}${rest}` : `/${s.name} ${rest}`
  const over = byteLength(out) - MAX_MESSAGE_BYTES
  if (over > 0) {
    localError.value = {
      code: 'too_long',
      message: interpolate(
        $ngettext(
          'With the skill the message is longer than %{max} bytes. Shorten it by %{n} byte.',
          'With the skill the message is longer than %{max} bytes. Shorten it by %{n} bytes.',
          over
        ),
        { max: MAX_MESSAGE_BYTES, n: over },
        true
      )
    }
    return
  }
  emit('send', out)
}

const statusText = computed(() => {
  if (props.active) return props.skipSkill ? $gettext('The next message runs without a skill.') : ''
  return props.bound ? $gettext('This conversation runs without a skill. Type / to choose one.') : ''
})

const undo = async () => {
  emit('restore-skill')
  await nextTick()
  composer.value?.focus()
}

const composer = ref<{ focus: () => void } | null>(null)
defineExpose({ focus: () => composer.value?.focus() })
</script>

<style>
.agent-skill-composer {
  display: flex;
  flex-direction: column;
  border-top: var(--agent-line);
  background: var(--oc-color-background-default);
}
.agent-skill-composer .agent-composer {
  border-top: 0;
  padding: var(--agent-space-2) var(--agent-space-3);
}
.agent-skill-active {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--agent-space-2);
  padding: var(--agent-space-2) var(--agent-space-3) 0;
}
.agent-skill-active--empty {
  padding: 0;
}
.agent-skill-active-chip {
  display: inline-flex;
  align-items: center;
  gap: var(--agent-space-1);
}
.agent-skill-box {
  position: relative;
}
.agent-skill-list {
  position: absolute;
  z-index: 2;
  left: var(--agent-space-3);
  right: var(--agent-space-3);
  bottom: 100%;
  margin: 0 0 var(--agent-space-1);
  padding: var(--agent-space-1);
  list-style: none;
  max-height: 14rem;
  overflow-y: auto;
  box-shadow: 0 4px 16px rgb(0 0 0 / 12%);
}
.agent-skill-option {
  display: flex;
  align-items: baseline;
  gap: var(--agent-space-2);
  padding: var(--agent-space-1) var(--agent-space-2);
  border-radius: var(--agent-radius-s);
  cursor: pointer;
}
.agent-skill-option--on,
.agent-skill-option:hover {
  background: var(--oc-color-background-highlight);
}
.agent-skill-option-title {
  color: var(--oc-color-text-muted);
  font-size: var(--agent-font-xs);
}
.agent-skill-chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--agent-space-1);
  padding: 0 var(--agent-space-3) var(--agent-space-3);
}
.agent-skill-chip {
  border-radius: var(--agent-radius-pill);
}
</style>
