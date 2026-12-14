import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createFilesPanel } from './panel'
import { makePlatform } from '../test/platform'
import { fakeServer } from '../test/server'
import { useAgentStore } from '../stores/agent'

let wrapper: VueWrapper | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
})

describe('createFilesPanel', () => {
  it('provides the platform to the panel, which holds the session for personal items only', async () => {
    const server = fakeServer()
    const platform = makePlatform({ fetch: server.fetch as unknown as typeof fetch })
    const Panel = createFilesPanel(platform)
    const store = useAgentStore()
    const origHold = store.hold
    // no real event stream in a test
    store.hold = (o) => origHold({ ...o, createEvents: () => ({ start() {}, stop() {} }) })
    const personal = { kind: 'personal', items: [{ path: '/D', name: 'D', type: 'folder', fileId: 'f' }] }
    wrapper = mount(Panel, { props: { selection: personal } })
    await flushPromises()
    expect(store.session()?.platform).toBe(platform)
    expect(wrapper.find('.agent-files-about').text()).toContain('D')
    // another space needs no session (after a short grace)
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      await wrapper.setProps({ selection: { kind: 'other' } })
      expect(wrapper.text()).toContain('personal files for now')
      expect(store.session()).not.toBeNull()
      vi.advanceTimersByTime(5_000)
      expect(store.session()).toBeNull()
    } finally {
      vi.useRealTimers()
    }
    await wrapper.setProps({ selection: personal })
    expect(store.session()).not.toBeNull()
    // unmounted (the sidebar closed, or a navigation): the same grace
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      wrapper.unmount()
      wrapper = undefined
      expect(store.session()).not.toBeNull()
      vi.advanceTimersByTime(5_000)
      expect(store.session()).toBeNull()
    } finally {
      vi.useRealTimers()
    }
    store.hold = origHold
  })
})
