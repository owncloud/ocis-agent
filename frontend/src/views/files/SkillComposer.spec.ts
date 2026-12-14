import { afterEach, describe, expect, it } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import SkillComposer from './SkillComposer.vue'
import type { Skill } from '../../api/types'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

const skill = (name: string, title: string): Skill => ({
  name,
  title,
  description: 'About ' + name,
  accepts: 'any',
  min_items: 1,
  max_items: 1
})
const TIDY = skill('tidy', 'Tidy this folder')
const SUM = skill('summarize', 'Summarize')

const setup = (props: Record<string, unknown> = {}) => {
  wrapper = mount(SkillComposer, {
    props: {
      modelValue: '',
      skills: [TIDY, SUM],
      known: ['tidy', 'summarize', 'compare'],
      active: null,
      skipSkill: false,
      ...props
    } as never,
    attachTo: document.body
  })
  return wrapper
}
const key = (w: VueWrapper, k: string) => {
  const e = new KeyboardEvent('keydown', { key: k, cancelable: true })
  w.find('textarea').element.dispatchEvent(e)
  return e
}
const sent = (w: VueWrapper) => (w.emitted('send') ?? []).map((a) => a[0])

describe('SkillComposer', () => {
  it('shows a chip per applicable skill that sends /name', async () => {
    const w = setup()
    const group = w.find('[role="group"]')
    expect(group.attributes('aria-label')).toBe('Skills')
    const chips = group.findAll('button')
    expect(chips.map((b) => b.text())).toEqual(['Tidy this folder', 'Summarize'])
    await chips[0].trigger('click')
    expect(sent(w)).toEqual(['/tidy'])
  })

  it('puts the typed text after the chip’s /name', async () => {
    const w = setup({ modelValue: 'keep the PDFs together' })
    await w.find('[role="group"] button').trigger('click')
    expect(sent(w)).toEqual(['/tidy keep the PDFs together'])
  })

  it('replaces a leading /name or lone / of the draft', async () => {
    const w = setup({ modelValue: '/summarize keep them' })
    await w.find('[role="group"] button').trigger('click')
    await w.setProps({ modelValue: '/ plain' })
    await w.find('[role="group"] button').trigger('click')
    await w.setProps({ modelValue: '/summarize' })
    await w.find('[role="group"] button').trigger('click')
    await w.setProps({ modelValue: '/summarize, briefly' })
    await w.find('[role="group"] button').trigger('click')
    await w.setProps({ modelValue: '/, not a command' })
    await w.find('[role="group"] button').trigger('click')
    expect(sent(w)).toEqual(['/tidy keep them', '/tidy plain', '/tidy', '/tidy, briefly', '/tidy /, not a command'])
  })

  it('refuses a chip send over the limit with a clear text', async () => {
    const w = setup({ modelValue: 'x'.repeat(8190) })
    await w.find('[role="group"] button').trigger('click')
    expect(w.emitted('send')).toBeUndefined()
    expect(w.find('[role="alert"]').text()).toBe('With the skill the message is longer than 8192 bytes. Shorten it by 4 bytes.')
    await w.setProps({ modelValue: 'x'.repeat(8186) })
    await w.find('[role="group"] button').trigger('click')
    expect(sent(w)).toEqual(['/tidy ' + 'x'.repeat(8186)])
  })

  it('shows no chips and no autocomplete without skills', async () => {
    const w = setup({ skills: [], modelValue: '/' })
    expect(w.find('[role="group"]').exists()).toBe(false)
    expect(w.find('[role="listbox"]').exists()).toBe(false)
    expect(w.find('textarea').attributes('aria-expanded')).toBeUndefined()
  })

  it('offers the applicable skills after a leading slash', async () => {
    const w = setup({ modelValue: '/' })
    await w.vm.$nextTick()
    const ta = w.find('textarea')
    expect(ta.attributes('role')).toBeUndefined() // a textarea keeps its own role
    expect(ta.attributes('aria-autocomplete')).toBe('list')
    expect(ta.attributes('aria-expanded')).toBeUndefined()
    const list = w.find('[role="listbox"]')
    expect(ta.attributes('aria-controls')).toBe(list.attributes('id'))
    expect(list.findAll('[role="option"]').map((o) => o.text())).toEqual([
      expect.stringContaining('/tidy'),
      expect.stringContaining('/summarize')
    ])
    await w.setProps({ modelValue: '/su' })
    expect(w.findAll('[role="option"]')).toHaveLength(1)
    await w.setProps({ modelValue: '/x' })
    expect(w.find('[role="listbox"]').exists()).toBe(false)
  })

  it('does not open for a slash later in the text or after a space', async () => {
    const w = setup({ modelValue: 'a /t' })
    expect(w.find('[role="listbox"]').exists()).toBe(false)
    await w.setProps({ modelValue: '/tidy ' })
    expect(w.find('[role="listbox"]').exists()).toBe(false)
  })

  it('moves with the arrows and completes with Enter without sending', async () => {
    const w = setup({ modelValue: '/' })
    await w.vm.$nextTick()
    expect(key(w, 'ArrowDown').defaultPrevented).toBe(true)
    await w.vm.$nextTick()
    const options = w.findAll('[role="option"]')
    expect(options[1].attributes('aria-selected')).toBe('true')
    expect(w.find('textarea').attributes('aria-activedescendant')).toBe(options[1].attributes('id'))
    expect(key(w, 'Enter').defaultPrevented).toBe(true)
    expect(w.emitted('update:modelValue')?.at(-1)).toEqual(['/summarize '])
    expect(w.emitted('send')).toBeUndefined()
  })

  it('sends with Enter when the text is exactly a skill’s /name, listed first', async () => {
    const w = setup({ skills: [skill('tidy-up', 'Tidy up'), TIDY], known: ['tidy-up', 'tidy'], modelValue: '/tidy' })
    await w.vm.$nextTick()
    expect(w.findAll('[role="option"]').map((o) => o.find('.agent-mono').text())).toEqual(['/tidy', '/tidy-up'])
    key(w, 'Enter')
    expect(sent(w)).toEqual(['/tidy'])
    expect(w.emitted('update:modelValue')).toBeUndefined() // not completed first
    // Tab still completes it, and a moved highlight still picks with Enter
    expect(key(w, 'Tab').defaultPrevented).toBe(true)
    expect(w.emitted('update:modelValue')?.at(-1)).toEqual(['/tidy '])
  })

  it('leaves Enter to an input method that is composing', async () => {
    const w = setup({ modelValue: '/t' })
    await w.vm.$nextTick()
    const e = new KeyboardEvent('keydown', { key: 'Enter', cancelable: true })
    Object.defineProperty(e, 'keyCode', { value: 229 })
    w.find('textarea').element.dispatchEvent(e)
    expect(e.defaultPrevented).toBe(false)
    expect(w.emitted('update:modelValue')).toBeUndefined()
    expect(w.emitted('send')).toBeUndefined() // the composer leaves it alone too
  })

  it('closes on Escape, and Enter then sends', async () => {
    const w = setup({ modelValue: '/' })
    await w.vm.$nextTick()
    key(w, 'Escape')
    await w.vm.$nextTick()
    expect(w.find('[role="listbox"]').exists()).toBe(false)
    key(w, 'Enter')
    expect(sent(w)).toEqual(['/'])
  })

  it('completes with a click on an option', async () => {
    const w = setup({ modelValue: '/t' })
    await w.find('[role="option"]').trigger('mousedown')
    expect(w.emitted('update:modelValue')?.at(-1)).toEqual(['/tidy '])
  })

  it('shows the inherited skill as a removable chip', async () => {
    const w = setup({ active: TIDY, modelValue: 'more please' })
    // the status is there (empty) before anything is announced
    expect(w.find('[role="status"]').text()).toBe('')
    const chip = w.find('.agent-skill-active')
    expect(chip.text()).toContain('Tidy this folder')
    const remove = chip.find('button')
    expect(remove.attributes('aria-label')).toBe('Stop using Tidy this folder')
    await remove.trigger('click')
    expect(w.emitted('clear-skill')).toHaveLength(1)
  })

  it('says when the conversation is bound to running without a skill', async () => {
    const w = setup({ bound: true })
    expect(w.find('[role="status"]').text()).toBe('This conversation runs without a skill. Type / to choose one.')
    await w.setProps({ active: TIDY })
    expect(w.find('[role="status"]').text()).toBe('')
    await w.setProps({ active: null, bound: false })
    expect(w.find('[role="status"]').text()).toBe('')
  })

  it('sends with a leading slash once the skill was removed', async () => {
    const w = setup({ active: TIDY, skipSkill: true, modelValue: 'more please' })
    expect(w.find('[role="status"]').text()).toBe('The next message runs without a skill.')
    expect(w.findAll('[role="status"]')).toHaveLength(1)
    key(w, 'Enter')
    expect(sent(w)).toEqual(['/ more please'])
    // a text that names a skill itself (any that exists) is sent as typed
    await w.setProps({ modelValue: '/compare now' })
    key(w, 'Enter')
    expect(sent(w).at(-1)).toBe('/compare now')
    // an unknown /name is plain text on the server: it still gets the prefix
    await w.setProps({ modelValue: '/nope now' })
    key(w, 'Enter')
    expect(sent(w).at(-1)).toBe('/ /nope now')
  })

  it('offers an undo until the next send', async () => {
    const w = setup({ active: TIDY, skipSkill: true })
    const undo = w.findAll('.agent-skill-active button').find((b) => b.text() === 'Undo')!
    expect(undo.attributes('aria-label')).toBe('Keep using Tidy this folder')
    await undo.trigger('click')
    await w.vm.$nextTick()
    expect(w.emitted('restore-skill')).toHaveLength(1)
    expect(document.activeElement).toBe(w.find('textarea').element)
  })

  it('refuses a text that the prefix would push over the limit, with a clear text', async () => {
    const w = setup({ active: TIDY, skipSkill: true, modelValue: 'x'.repeat(8191) })
    key(w, 'Enter')
    await w.vm.$nextTick()
    expect(w.emitted('send')).toBeUndefined()
    expect(w.find('[role="alert"]').text()).toBe('Without the skill the message is longer than 8192 bytes. Shorten it by 1 byte.')
    await w.setProps({ modelValue: 'x'.repeat(8190) })
    key(w, 'Enter')
    await w.vm.$nextTick()
    expect(sent(w)).toEqual(['/ ' + 'x'.repeat(8190)])
    expect(w.find('[role="alert"]').exists()).toBe(false)
  })

  it('sends plain text as typed while a skill is inherited', async () => {
    const w = setup({ active: TIDY, modelValue: 'more please' })
    key(w, 'Enter')
    expect(sent(w)).toEqual(['more please'])
  })

  it('renders skill titles as visible text', async () => {
    const w = setup({ skills: [skill('x', 'Bad‮title')] })
    expect(w.find('[role="group"]').html()).not.toContain('‮')
  })
})
