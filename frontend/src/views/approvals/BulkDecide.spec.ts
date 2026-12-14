import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import BulkDecide from './BulkDecide.vue'
import { provideDecisions, type Decisions } from './decisions'
import { PLATFORM_KEY } from '../../platform'
import { approvalOf } from '../../test/fixtures'
import { reorgApprovalOf } from '../../test/reorg'
import { fakeServer, startStore } from '../../test/server'
import type { Approval } from '../../api/types'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

const setup = async (live: Approval[]) => {
  const server = fakeServer()
  const { platform } = await startStore(server)
  let d!: Decisions
  wrapper = mount(
    defineComponent({
      setup() {
        d = provideDecisions()
        return () => h(BulkDecide, { live })
      }
    }),
    { global: { provide: { [PLATFORM_KEY as symbol]: platform } } }
  )
  await flushPromises()
  return { w: wrapper, d, server }
}

const button = (w: VueWrapper, label: string) => w.findAll('button').find((b) => b.text() === label)!

describe('BulkDecide with a proposal of items', () => {
  it('disables Approve all while a proposal has nothing ticked, and says why', async () => {
    const r = reorgApprovalOf('bulk-r1')
    const { w, d } = await setup([r, approvalOf('bulk-a2')])
    expect(button(w, 'Approve all 2').attributes('disabled')).toBeUndefined()
    expect(w.find('.agent-group-nothing').exists()).toBe(false)
    d.select(r, new Set())
    await flushPromises()
    expect(button(w, 'Approve all 2').attributes('disabled')).toBeDefined()
    expect(button(w, 'Reject all 2').attributes('disabled')).toBeUndefined()
    expect(w.find('.agent-group-nothing').text()).toBe(
      'A proposal in this task has nothing ticked. Tick at least one of its items, or reject it.'
    )
  })
})
