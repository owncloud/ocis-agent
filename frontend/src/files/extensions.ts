import { markRaw, type Component } from 'vue'
import type { ActionExtension, SidebarPanelExtension } from '@ownclouders/web-pkg'
import type { Item } from '@ownclouders/web-client'
import { APPID } from '../appid'
import { selectionOf, type HostContext, type Selection } from './selection'

// The Files app's extension points (web-app-files/src/extensionPoints.ts).
export const FILES_SIDEBAR_POINT = 'global.files.sidebar'
export const FILES_CONTEXT_ACTIONS_POINT = 'global.files.context-actions'
export const FILES_BATCH_ACTIONS_POINT = 'global.files.batch-actions'

export const PANEL_ID = `app.${APPID}.files.sidebar-panel`
export const ASK_ACTION_ID = `app.${APPID}.files.ask-agent`
// The panel's name: what the host's openWithPanel event selects.
export const PANEL_NAME = 'agent-chat'

// FileExtensionDeps are the pieces of the host the extensions use; index.ts
// passes them in, so this file (and the tests) need none of its runtime.
export interface FileExtensionDeps {
  gettext: (s: string) => string
  panel: Component // rendered with the prop selection
  personalSpaceId: () => string | undefined
  isAvailable: () => boolean // the Files app is shown, outside its trash
  openPanel: (name: string) => void // opens the sidebar on that panel
}

type PanelExtension = SidebarPanelExtension<Item, Item, Item>

type Ctx = { root?: unknown; parent?: unknown; items?: unknown[] }

// buildFileExtensions returns the sidebar panel (shown for one or more
// items of any space: other spaces only get a short explanation) and the
// "Ask the agent" file action (items of the own personal space only).
export const buildFileExtensions = (
  d: FileExtensionDeps
): [PanelExtension, ActionExtension] => {
  const selection = (ctx: Ctx): Selection => selectionOf(ctx as HostContext, d.personalSpaceId())
  const panel: PanelExtension = {
    id: PANEL_ID,
    type: 'sidebarPanel',
    extensionPointIds: [FILES_SIDEBAR_POINT],
    panel: {
      name: PANEL_NAME,
      icon: 'robot',
      title: () => d.gettext('Agent'),
      component: markRaw(d.panel) as PanelExtension['panel']['component'],
      componentAttrs: (ctx) => ({ selection: selection(ctx) }),
      isRoot: () => false,
      isVisible: (ctx) => d.isAvailable() && selection(ctx).kind !== 'none'
    }
  }
  const action: ActionExtension = {
    id: ASK_ACTION_ID,
    type: 'action',
    extensionPointIds: [FILES_CONTEXT_ACTIONS_POINT, FILES_BATCH_ACTIONS_POINT],
    action: {
      name: 'ask-agent',
      icon: 'robot',
      label: () => d.gettext('Ask the agent'),
      isVisible: (o) =>
        d.isAvailable() &&
        selection({ root: (o as { space?: unknown })?.space, items: (o as { resources?: unknown[] })?.resources })
          .kind === 'personal',
      handler: () => d.openPanel(PANEL_NAME),
      class: 'agent-files-ask'
    }
  }
  return [panel, action]
}
