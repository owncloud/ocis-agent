import { defineConfig } from '@ownclouders/extension-sdk'
import { fileURLToPath } from 'node:url'
import { thirdPartyNotices } from './scripts/third-party-notices.mjs'

const root = fileURLToPath(new URL('.', import.meta.url))

export default defineConfig({
  name: 'web-app-agent',
  build: {
    rollupOptions: {
      output: {
        // stable file name so manifest.json's entrypoint is valid
        entryFileNames: 'js/[name].js'
      }
    }
  },
  // dist/THIRD_PARTY_LICENSES.txt for the npm code in the bundle; helper packages
  // such as @vitejs/plugin-vue are looked up from the extension SDK too
  plugins: [thirdPartyNotices({ root, resolveFrom: [`${root}node_modules/@ownclouders/extension-sdk`] })],
  test: {
    setupFiles: ['./vitest.setup.ts']
  }
})
