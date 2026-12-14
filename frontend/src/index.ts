import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import {
  AppMenuItemExtension,
  defineWebApplication,
  eventBus,
  Extension,
  isLocationTrashActive,
  SideBarEventTopics,
  useAuthStore,
  useIsFilesAppActive,
  useMessages,
  useModals,
  useRouter,
  useSpacesStore,
  useUserStore
} from '@ownclouders/web-pkg'
import { urlJoin } from '@ownclouders/web-client'
import { APPID } from './appid'
import { buildNavItems, buildRoutes } from './routes'
import { createLayout } from './layout'
import { createPlatform } from './platform'
import { buildFileExtensions } from './files/extensions'
import { createFilesPanel } from './files/panel'

export default defineWebApplication({
  setup({ applicationConfig }) {
    const { $gettext } = useGettext()
    const userStore = useUserStore()
    const authStore = useAuthStore()
    const messages = useMessages()
    const modals = useModals()
    const spacesStore = useSpacesStore()
    const router = useRouter()
    const isFilesAppActive = useIsFilesAppActive()

    // The only place that touches the oCIS Web runtime: everything else
    // gets it through the platform the layout provides.
    const platform = createPlatform({
      accessToken: () => authStore.accessToken,
      backendUrl: applicationConfig?.backendUrl,
      fetch: window.fetch.bind(window),
      showMessage: (m) => messages.showMessage(m),
      showErrorMessage: (m) => messages.showErrorMessage(m),
      dispatchModal: (m) => modals.dispatchModal(m),
      isModalOpen: (id) => modals.modals.some((m) => m.id === id),
      onModalsChange: (cb) => modals.$subscribe(cb, { detached: true, flush: 'sync' })
    })

    const appInfo = {
      name: $gettext('Agent'),
      id: APPID,
      icon: 'robot',
      color: '#2f6fed'
    }

    const menuItemExtension: AppMenuItemExtension = {
      id: `app.${appInfo.id}.menuItem`,
      type: 'appMenuItem',
      label: () => appInfo.name,
      color: appInfo.color,
      icon: appInfo.icon,
      priority: 40,
      path: urlJoin(appInfo.id)
    }

    // The Files app's sidebar panel and "Ask the agent" action: the host's
    // pieces they need are passed in here, the rest is in files/.
    const fileExtensions = buildFileExtensions({
      gettext: $gettext,
      panel: createFilesPanel(platform),
      personalSpaceId: () => spacesStore.personalSpace?.id,
      isAvailable: () => isFilesAppActive.value && !isLocationTrashActive(router, 'files-trash-generic'),
      openPanel: (name) => eventBus.publish(SideBarEventTopics.openWithPanel, name)
    })

    const extensions = computed(() => {
      const result: Extension[] = []
      if (userStore.user) {
        result.push(menuItemExtension, ...fileExtensions)
      }
      return result
    })

    return {
      appInfo,
      routes: buildRoutes($gettext, createLayout(platform)),
      navItems: buildNavItems($gettext, () => !!userStore.user),
      extensions
    }
  }
})
