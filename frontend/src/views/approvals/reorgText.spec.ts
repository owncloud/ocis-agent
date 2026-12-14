import { describe, expect, it } from 'vitest'
import { countsLine } from './reorgText'

const ngettext = (one: string, many: string, n: number) => (n === 1 ? one : many)
const interpolate = (msgid: string, ctx: Record<string, unknown>) =>
  msgid.replace(/%\{(\w+)\}/g, (_, k: string) => String(ctx[k]))

const none = { mkdir: 0, move: 0, trash: 0, restore: 0, restore_version: 0 }

describe('countsLine', () => {
  it('names the three ops of a reorganization, also when one is zero', () => {
    expect(countsLine({ mkdir: 2, move: 1, trash: 0 }, ngettext, interpolate)).toBe('2 new folders, 1 move, 0 to the trash')
    // a reorganization never names the restore ops
    expect(countsLine({ ...none, mkdir: 1 }, ngettext, interpolate)).toBe('1 new folder, 0 moves, 0 to the trash')
  })

  it('names the four ops of an undo, never new folders', () => {
    expect(countsLine({ ...none, trash: 1, move: 2, restore: 1, restore_version: 3 }, ngettext, interpolate, true)).toBe(
      '1 to the trash, 2 moves back, 1 restored from the trash, 3 earlier versions restored'
    )
    expect(countsLine({ ...none, restore_version: 1 }, ngettext, interpolate, true)).toBe(
      '0 to the trash, 0 moves back, 0 restored from the trash, 1 earlier version restored'
    )
  })
})
