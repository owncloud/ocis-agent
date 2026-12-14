import type { Conversation, Skill, SkillAccepts } from '../api/types'
import type { FileItem } from '../files/selection'

// skillApplies mirrors the server's check of a skill against a
// conversation's selection (skills.Skill.Applies): the item bounds, and
// the kind of every item. An accepts value this client does not know never
// applies.
export const skillApplies = (s: Skill, items: readonly Pick<FileItem, 'type'>[]): boolean => {
  const n = items.length
  const within = n >= s.min_items && n <= s.max_items
  // like store.Selection.Only: at least one item, all of this kind
  const only = (t: FileItem['type']) => n > 0 && items.every((i) => i.type === t)
  switch (s.accepts) {
    case 'none' satisfies SkillAccepts:
      return n === 0
    case 'folder' satisfies SkillAccepts:
      return only('folder') && within
    case 'file' satisfies SkillAccepts:
    case 'files' satisfies SkillAccepts:
      return only('file') && within
    case 'any' satisfies SkillAccepts:
      return within
  }
  return false
}

export const applicableSkills = (skills: readonly Skill[], items: readonly Pick<FileItem, 'type'>[]): Skill[] =>
  skills.filter((s) => skillApplies(s, items))

// The server's rule (api.parseSkillCommand): '/name' ends at whitespace
// (Go's unicode.IsSpace: not JavaScript's \s, which also takes U+FEFF and
// not U+0085), one of , . : ; ! ? or the end; a lone '/' only at whitespace
// or the end ('/,' is plain text).
const SPACE = '\\t\\n\\v\\f\\r \\u0085\\u00A0\\u1680\\u2000-\\u200A\\u2028\\u2029\\u202F\\u205F\\u3000'
const NAMED = new RegExp(`^/([a-z][a-z0-9-]*)(?=[${SPACE},.:;!?]|$)`)
const CLEAR = new RegExp(`^/(?=[${SPACE}]|$)`)

// commandLength is how many characters the leading /name (or lone /)
// takes, without what ends it; 0 for plain text.
export const commandLength = (text: string): number => NAMED.exec(text)?.[0].length ?? (CLEAR.test(text) ? 1 : 0)

// skillCommand reads the start of a message: '/name' names a skill (the
// name is returned; the server runs it only if it exists, else the text is
// plain), a lone '/' runs without one (''), anything else is plain text
// (null).
export const skillCommand = (text: string): string | null => {
  const m = NAMED.exec(text)
  if (m) return m[1]
  return CLEAR.test(text) ? '' : null
}

// activeSkill is the skill the next plain message of a conversation
// inherits, as the server reports it (skill_choice: the user's newest
// explicit choice, never a skill the agent picked). null, a missing field
// (an older server: unknown) and a name GET /skills does not list show
// nothing.
export const activeSkill = (c: Pick<Conversation, 'skill_choice'> | null | undefined, known: ReadonlySet<string>): string => {
  const v = c?.skill_choice
  return typeof v === 'string' && known.has(v) ? v : ''
}

// contextLabel names what a conversation is about: the first context item's
// name, and how many more there are (untrusted text: render it as plain
// text). '' without a selection.
export const contextLabel = (
  c: Pick<Conversation, 'context'>,
  ngettext: (singular: string, plural: string, n: number) => string
): string => {
  const ctx = Array.isArray(c.context) ? c.context : []
  if (ctx.length === 0) return ''
  const name = typeof ctx[0]?.name === 'string' ? ctx[0].name : ''
  if (ctx.length === 1) return name
  const more = ctx.length - 1
  return ngettext('%{name} +%{count}', '%{name} +%{count}', more)
    .replace('%{count}', () => String(more))
    .replace('%{name}', () => name)
}
