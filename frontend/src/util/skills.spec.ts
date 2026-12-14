import { describe, expect, it } from 'vitest'
import { activeSkill, applicableSkills, commandLength, contextLabel, skillCommand, skillApplies } from './skills'
import type { Skill } from '../api/types'
import type { FileItem } from '../files/selection'
import { conversationOf } from '../test/chat'

const skill = (name: string, accepts: string, min = 1, max = 1): Skill => ({
  name,
  title: name.toUpperCase(),
  description: 'd',
  accepts,
  min_items: min,
  max_items: max
})
const item = (type: 'file' | 'folder', n = 1): FileItem => ({ path: '/x' + n, name: 'x' + n, type, fileId: 'f' + n })

const SKILLS = [
  skill('tidy', 'folder'),
  skill('summarize', 'any', 1, 1),
  skill('compare', 'files', 2, 2),
  skill('chat', 'none', 0, 0),
  skill('future', 'galaxy', 1, 1)
]

describe('skillApplies', () => {
  it('matches the server rules', () => {
    const names = (items: FileItem[]) => applicableSkills(SKILLS, items).map((s) => s.name)
    expect(names([item('folder')])).toEqual(['tidy', 'summarize'])
    expect(names([item('file')])).toEqual(['summarize'])
    expect(names([item('file', 1), item('file', 2)])).toEqual(['compare'])
    expect(names([item('file', 1), item('folder', 2)])).toEqual([])
    expect(names([])).toEqual(['chat'])
    expect(skillApplies(skill('f', 'file'), [item('file')])).toBe(true)
    expect(skillApplies(skill('f', 'file'), [item('folder')])).toBe(false)
    // only one kind needs at least one item (store.Selection.Only), whatever the bounds say
    expect(skillApplies(skill('f', 'folder', 0, 1), [])).toBe(false)
    expect(skillApplies(skill('f', 'files', 0, 2), [])).toBe(false)
    expect(skillApplies(skill('f', 'any', 0, 2), [])).toBe(true)
  })
})

describe('skillCommand', () => {
  it('names a skill at the start of the text', () => {
    expect(skillCommand('/tidy')).toBe('tidy')
    expect(skillCommand('/tidy keep pdfs')).toBe('tidy')
    expect(skillCommand('/tidy\nx')).toBe('tidy')
    expect(skillCommand('/')).toBe('')
    expect(skillCommand('/ hello')).toBe('')
    expect(skillCommand('/Tidy')).toBeNull()
    expect(skillCommand(' /tidy')).toBeNull()
    expect(skillCommand('/etc/passwd')).toBeNull()
    // punctuation ends a name, but never makes a lone slash
    for (const p of [',', '.', ':', ';', '!', '?']) expect(skillCommand('/tidy' + p + ' x'), p).toBe('tidy')
    expect(skillCommand('/tidy-up2')).toBe('tidy-up2')
    expect(skillCommand('/tidy_x')).toBeNull()
    expect(skillCommand('/tidy/x')).toBeNull()
    expect(skillCommand('/,')).toBeNull()
    expect(skillCommand('/.')).toBeNull()
    expect(skillCommand('hello')).toBeNull()
  })

  it('takes the whitespace Go’s unicode.IsSpace takes', () => {
    for (const ws of ['\t', '\v', '\f', '\r', '\u0085', '\u00a0', '\u1680', '\u2003', '\u2028', '\u202f', '\u3000']) {
      expect(skillCommand('/tidy' + ws + 'x'), JSON.stringify(ws)).toBe('tidy')
      expect(commandLength('/tidy' + ws + 'x')).toBe(5)
    }
    for (const no of ['\ufeff', '\u200b', '\u180e']) {
      expect(skillCommand('/tidy' + no + 'x'), JSON.stringify(no)).toBeNull()
    }
    expect(commandLength('/ x')).toBe(1)
    expect(commandLength('/tidy, x')).toBe(5)
    expect(commandLength('/, x')).toBe(0)
    expect(commandLength('plain')).toBe(0)
  })
})

describe('activeSkill', () => {
  const known = new Set(['tidy', 'summarize'])
  it('is the server’s skill_choice when it is a skill that exists', () => {
    expect(activeSkill(conversationOf('c', { skill_choice: 'tidy' }), known)).toBe('tidy')
    expect(activeSkill(conversationOf('c', { skill_choice: null }), known)).toBe('')
    expect(activeSkill(conversationOf('c', { skill_choice: 'gone' }), known)).toBe('')
    // an older server without the field: unknown, nothing shown
    expect(activeSkill(conversationOf('c'), known)).toBe('')
    expect(activeSkill(null, known)).toBe('')
  })
})

describe('contextLabel', () => {
  const ctx = (n: number) =>
    Array.from({ length: n }, (_, i) => ({
      path: '/p' + i,
      file_id: 'f' + i,
      type: 'file',
      name: 'n' + i,
      size: null,
      modified: null
    }))
  it('names the first item and counts the others', () => {
    expect(contextLabel(conversationOf('c'), (s) => s)).toBe('')
    expect(contextLabel(conversationOf('c', { context: [] }), (s) => s)).toBe('')
    expect(contextLabel(conversationOf('c', { context: ctx(1) }), (s) => s)).toBe('n0')
    expect(
      contextLabel(conversationOf('c', { context: ctx(3) }), (s, p, n) => (n === 1 ? s : p).replace('%{count}', String(n)))
    ).toBe('n0 +2')
    // a name with replacement patterns stays as it is
    const odd = ctx(2)
    odd[0].name = "$&$'$`"
    expect(
      contextLabel(conversationOf('c', { context: odd }), (s, p, n) => (n === 1 ? s : p))
    ).toBe("$&$'$` +1")
  })
})
