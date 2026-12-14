import type { Job, JobDetail, JobState, JobUndo, TriggerKind, UndoReason } from '../../api/types'

type Gettext = (msgid: string) => string

export interface StateLabel {
  known: boolean
  icon: string
  label: string
}

const STATES: Record<string, { icon: string; label: (t: Gettext) => string }> = {
  ['queued' satisfies JobState]: { icon: 'time', label: (t) => t('Waiting') },
  ['running' satisfies JobState]: { icon: 'loader-4', label: (t) => t('Working') },
  ['waiting_approval' satisfies JobState]: { icon: 'hourglass', label: (t) => t('Needs your approval') },
  ['succeeded' satisfies JobState]: { icon: 'checkbox-circle', label: (t) => t('Done') },
  ['failed' satisfies JobState]: { icon: 'error-warning', label: (t) => t('Failed') },
  ['cancelled' satisfies JobState]: { icon: 'close-circle', label: (t) => t('Cancelled') }
}

// stateLabel is the text label and icon of a job state; an unknown state
// gets a generic label (show the raw value next to it as text).
export const stateLabel = (state: string, t: Gettext): StateLabel =>
  Object.hasOwn(STATES, state)
    ? { known: true, icon: STATES[state].icon, label: STATES[state].label(t) }
    : { known: false, icon: 'question', label: t('Unknown state:') }

export type Tone = 'neutral' | 'info' | 'warning' | 'success' | 'danger'

// stateTone is the chip tone of a job state.
export const stateTone = (state: string): Tone => {
  switch (state) {
    case 'running' satisfies JobState:
      return 'info'
    case 'waiting_approval' satisfies JobState:
      return 'warning'
    case 'succeeded' satisfies JobState:
      return 'success'
    case 'failed' satisfies JobState:
      return 'danger'
  }
  return 'neutral'
}

// filterLabel is the label of a list filter (a job state, or '' for all).
export const filterLabel = (state: string, t: Gettext): string => {
  switch (state) {
    case '':
      return t('All tasks')
    case 'queued' satisfies JobState:
      return t('Waiting')
    case 'running' satisfies JobState:
      return t('Working')
    case 'waiting_approval' satisfies JobState:
      return t('Needs your approval')
    case 'succeeded' satisfies JobState:
      return t('Done')
    case 'failed' satisfies JobState:
      return t('Failed')
    case 'cancelled' satisfies JobState:
      return t('Cancelled')
  }
  return state
}

// triggerLabel names what started a job; an unknown trigger kind gets
// null (show the raw value as text).
export const triggerLabel = (kind: string, t: Gettext): string | null => {
  switch (kind) {
    case 'chat' satisfies TriggerKind:
      return t('Chat question')
    case 'schedule' satisfies TriggerKind:
      return t('Scheduled review')
    case 'file_event' satisfies TriggerKind:
      return t('File change')
    case 'manual' satisfies TriggerKind:
      return t('Review on request')
    case 'undo' satisfies TriggerKind:
      return t('Undo')
  }
  return null
}

// isProactiveTrigger reports a job the agent started for a review (on its
// schedule, on a file change or on the user's request), which only
// proposes actions.
export const isProactiveTrigger = (kind: string): boolean =>
  kind === ('schedule' satisfies TriggerKind) ||
  kind === ('file_event' satisfies TriggerKind) ||
  kind === ('manual' satisfies TriggerKind)

// conversationOf is the id of the conversation a chat job answers, or
// null for any other job.
export const conversationOf = (job: Pick<Job, 'trigger_kind' | 'trigger_ref'>): string | null =>
  job.trigger_kind === ('chat' satisfies TriggerKind) && typeof job.trigger_ref === 'string' && job.trigger_ref !== '' ? job.trigger_ref : null

// undoneJobOf is the id of the job an undo job undoes, or null for any
// other job.
export const undoneJobOf = (job: Pick<Job, 'trigger_kind' | 'trigger_ref'>): string | null =>
  job.trigger_kind === ('undo' satisfies TriggerKind) && typeof job.trigger_ref === 'string' && job.trigger_ref !== '' ? job.trigger_ref : null

// undoOf is the well-formed undo state of a job's detail, or null (an older
// server sends none: no undo is offered).
export const undoOf = (d: Pick<JobDetail, 'undo'> | null | undefined): JobUndo | null => {
  const u = d?.undo as unknown
  if (typeof u !== 'object' || u === null) return null
  const x = u as Record<string, unknown>
  if (typeof x.can_undo !== 'boolean') return null
  const j = x.job as Record<string, unknown> | null | undefined
  return {
    effects: tokenCount(x.effects),
    can_undo: x.can_undo,
    reason: typeof x.reason === 'string' ? x.reason : '',
    job:
      typeof j === 'object' && j !== null && typeof j.id === 'string' && j.id !== ''
        ? { id: j.id, state: typeof j.state === 'string' ? j.state : '' }
        : null
  }
}

// undoHint says why a job's changes cannot be undone now, or null when
// there is nothing to say (no changes, an undo job, or they can be undone).
// An unknown reason counts as nothing left to undo.
export const undoHint = (u: JobUndo, t: Gettext): string | null => {
  if (u.can_undo || u.effects === 0) return null
  switch (u.reason) {
    case 'undo_job' satisfies UndoReason:
    case 'no_changes' satisfies UndoReason:
      return null
    case 'not_ended' satisfies UndoReason:
      return t('The changes can be undone once the task has ended.')
    case 'undo_in_progress' satisfies UndoReason:
      return t('An undo of these changes is in progress.')
    case 'made_before_undo' satisfies UndoReason:
      return t("These changes can't be undone (made before undo existed).")
  }
  return t('Nothing left to undo.')
}

// tokenCount is a token count from the API, or 0 when it is not one.
export const tokenCount = (n: unknown): number => (typeof n === 'number' && Number.isSafeInteger(n) && n > 0 ? n : 0)

// errorText is shared with the chat screen (a failed question, a notice).
export { errorText } from '../../util/reasons'

// stepKindLabel names a timeline entry's kind; null for an unknown one.
export const stepKindLabel = (kind: string, t: Gettext): string | null => {
  switch (kind) {
    case 'llm':
      return t('Model turn')
    case 'tool':
      return t('Tool call')
  }
  return null
}
