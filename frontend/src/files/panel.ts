import { defineComponent, h, type Component, type PropType } from 'vue'
import { providePlatform, type Platform } from '../platform'
import FilesPanel from '../views/files/FilesPanel.vue'
import type { Selection } from './selection'

// createFilesPanel returns the component the Files sidebar renders for the
// agent's panel: like createLayout, it provides the platform to the panel
// (the sidebar is outside the agent's routes, so the layout is not there).
export const createFilesPanel = (platform: Platform): Component =>
  defineComponent({
    name: 'AgentFilesPanel',
    props: { selection: { type: Object as PropType<Selection>, required: true } },
    setup(props) {
      providePlatform(null, platform)
      return () => h(FilesPanel, { selection: props.selection })
    }
  })
