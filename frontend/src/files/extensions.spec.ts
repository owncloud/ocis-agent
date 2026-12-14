import { describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { ASK_ACTION_ID, PANEL_ID, PANEL_NAME, buildFileExtensions } from './extensions'
import type { HostContext } from './selection'

const PERSONAL = 'store$u1'
const own = (path: string, type = 'file') => ({ fileId: 'f' + path, storageId: PERSONAL, path, name: path.slice(1), type })

const setup = (available = true) => {
  const openPanel = vi.fn()
  const deps = {
    gettext: (s: string) => s,
    panel: defineComponent({ render: () => null }),
    personalSpaceId: () => PERSONAL,
    isAvailable: vi.fn(() => available),
    openPanel
  }
  const [panel, action] = buildFileExtensions(deps)
  return { panel, action, openPanel, deps }
}

const ctx = (items: unknown[], root: unknown = { id: PERSONAL, driveType: 'personal' }) =>
  ({ root, items }) as HostContext as never

describe('buildFileExtensions', () => {
  it('registers a sidebar panel and a file action at the Files app points', () => {
    const { panel, action } = setup()
    expect(panel).toMatchObject({ id: PANEL_ID, type: 'sidebarPanel', extensionPointIds: ['global.files.sidebar'] })
    expect(panel.panel.name).toBe(PANEL_NAME)
    expect(panel.panel.isRoot?.({})).toBe(false)
    expect(action).toMatchObject({
      id: ASK_ACTION_ID,
      type: 'action',
      extensionPointIds: ['global.files.context-actions', 'global.files.batch-actions']
    })
    expect(action.action.label()).toBe('Ask the agent')
  })

  it('shows the panel for one or more items, of any space, but not for nothing or the drive root', () => {
    const { panel } = setup()
    expect(panel.panel.isVisible(ctx([own('/a')]))).toBe(true)
    expect(panel.panel.isVisible(ctx([own('/a'), own('/b', 'folder')]))).toBe(true)
    expect(panel.panel.isVisible(ctx([own('/a')], { id: 'store$p', driveType: 'project' }))).toBe(true)
    expect(panel.panel.isVisible(ctx([]))).toBe(false)
    expect(panel.panel.isVisible(ctx([own('/', 'folder')]))).toBe(false)
  })

  it('passes the selection to the panel component', () => {
    const { panel } = setup()
    expect(panel.panel.componentAttrs?.(ctx([own('/a')]))).toEqual({
      selection: { kind: 'personal', items: [{ path: '/a', name: 'a', type: 'file', fileId: 'f/a' }] }
    })
    expect(panel.panel.componentAttrs?.(ctx([own('/a')], { id: 'x', driveType: 'project' }))).toEqual({
      selection: { kind: 'other' }
    })
  })

  it('hides both outside the Files app (or in the trash)', () => {
    const { panel, action } = setup(false)
    expect(panel.panel.isVisible(ctx([own('/a')]))).toBe(false)
    expect(action.action.isVisible({ space: { id: PERSONAL, driveType: 'personal' }, resources: [own('/a')] } as never)).toBe(
      false
    )
  })

  it('offers the action for personal items only and opens the panel', async () => {
    const { action, openPanel } = setup()
    const space = { id: PERSONAL, driveType: 'personal' }
    expect(action.action.isVisible({ space, resources: [own('/a')] } as never)).toBe(true)
    expect(action.action.isVisible({ space: { id: 'p', driveType: 'project' }, resources: [own('/a')] } as never)).toBe(false)
    expect(action.action.isVisible({ space, resources: [] } as never)).toBe(false)
    await action.action.handler?.({ space, resources: [own('/a')] } as never)
    expect(openPanel).toHaveBeenCalledWith(PANEL_NAME)
  })
})
