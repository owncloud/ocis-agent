import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { h } from 'vue'
import LazyDetails from './LazyDetails.vue'

describe('LazyDetails', () => {
  it('renders its body only while open', async () => {
    const w = mount(LazyDetails, { props: { summary: 'More' }, slots: { default: () => h('p', { class: 'body' }, 'x') } })
    expect(w.find('summary').text()).toBe('More')
    expect(w.find('.body').exists()).toBe(false)
    ;(w.element as HTMLDetailsElement).open = true
    await w.trigger('toggle')
    expect(w.find('.body').exists()).toBe(true)
    ;(w.element as HTMLDetailsElement).open = false
    await w.trigger('toggle')
    expect(w.find('.body').exists()).toBe(false)
  })
})
