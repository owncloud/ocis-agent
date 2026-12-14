import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { collectPackages, renderNotices, thirdPartyNotices } from './third-party-notices.mjs'

let root: string

const pkg = (dir: string, json: Record<string, unknown>, files: Record<string, string> = {}) => {
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'package.json'), JSON.stringify(json))
  for (const [name, text] of Object.entries(files)) writeFileSync(join(dir, name), text)
}

beforeEach(() => {
  root = mkdtempSync(join(tmpdir(), 'notices-'))
  pkg(root, { name: 'web-app-agent', version: '0.0.0' })
  mkdirSync(join(root, 'src'))
})

afterEach(() => rmSync(root, { recursive: true, force: true }))

describe('collectPackages', () => {
  it('ignores the project’s own modules', () => {
    expect(collectPackages([join(root, 'src/index.ts'), join(root, 'src/App.vue') + '?vue&type=style&index=0'], { root })).toEqual([])
  })

  it('collects a bundled package with its licence and notice files', () => {
    const dir = join(root, 'node_modules/.pnpm/foo@1.2.3/node_modules/foo')
    pkg(dir, { name: 'foo', version: '1.2.3', license: 'MIT' }, { 'LICENSE.md': 'foo licence', NOTICE: 'foo notice', 'README.md': 'no' })
    mkdirSync(join(dir, 'dist'))
    const got = collectPackages([join(dir, 'dist/a.js'), join(dir, 'dist/b.js?commonjs-proxy')], { root })
    expect(got).toEqual([
      {
        name: 'foo',
        version: '1.2.3',
        license: 'MIT',
        files: [
          { name: 'LICENSE.md', text: 'foo licence' },
          { name: 'NOTICE', text: 'foo notice' }
        ]
      }
    ])
  })

  it('names a scoped package by scope and name, and sorts the packages', () => {
    pkg(join(root, 'node_modules/@s/bar'), { name: '@s/bar', version: '2.0.0', license: 'ISC' }, { LICENSE: 'bar' })
    pkg(join(root, 'node_modules/zed'), { name: 'zed', version: '1.0.0', license: 'MIT' }, { COPYING: 'zed' })
    const got = collectPackages([join(root, 'node_modules/zed/i.js'), join(root, 'node_modules/@s/bar/x/y.js')], { root })
    expect(got.map((p) => p.name)).toEqual(['@s/bar', 'zed'])
  })

  it('fails for a bundled package without a licence file', () => {
    pkg(join(root, 'node_modules/nolicense'), { name: 'nolicense', version: '1.0.0', license: 'MIT' }, { NOTICE: 'only a notice' })
    expect(() => collectPackages([join(root, 'node_modules/nolicense/i.js')], { root })).toThrow(/nolicense@1\.0\.0 has no licen/)
  })

  it('attributes the bundler helpers to the package that injects them', () => {
    pkg(join(root, 'node_modules/vite'), { name: 'vite', version: '7.0.0', license: 'MIT' }, { 'LICENSE.md': 'vite licence' })
    const got = collectPackages(['\0vite/preload-helper.js'], { root })
    expect(got.map((p) => `${p.name}@${p.version}`)).toEqual(['vite@7.0.0'])
  })

  it('finds a helper package through the resolveFrom directories', () => {
    const sdk = join(root, 'node_modules/.pnpm/sdk@1/node_modules/sdk')
    pkg(sdk, { name: 'sdk', version: '1.0.0' })
    pkg(join(root, 'node_modules/.pnpm/sdk@1/node_modules/@vitejs/plugin-vue'), { name: '@vitejs/plugin-vue', version: '6.0.0', license: 'MIT' }, { LICENSE: 'pv' })
    const got = collectPackages(['\0plugin-vue:export-helper'], { root, resolveFrom: [sdk] })
    expect(got.map((p) => p.name)).toEqual(['@vitejs/plugin-vue'])
  })

  it('finds a helper package next to a symlinked (pnpm) resolveFrom directory', () => {
    const real = join(root, 'node_modules/.pnpm/sdk@1/node_modules/sdk')
    pkg(real, { name: 'sdk', version: '1.0.0' })
    pkg(join(root, 'node_modules/.pnpm/sdk@1/node_modules/@vitejs/plugin-vue'), { name: '@vitejs/plugin-vue', version: '6.0.0', license: 'MIT' }, { LICENSE: 'pv' })
    symlinkSync(real, join(root, 'node_modules/sdk'), 'dir')
    const got = collectPackages(['\0plugin-vue:export-helper'], { root, resolveFrom: [join(root, 'node_modules/sdk')] })
    expect(got.map((p) => p.name)).toEqual(['@vitejs/plugin-vue'])
  })

  it('counts only licence and notice files with no, a .txt, .md or .rst extension', () => {
    pkg(join(root, 'node_modules/files'), { name: 'files', version: '1.0.0', license: 'MIT' }, {
      'LICENSE.txt': 'a',
      'LICENSE-SQLITE': 'b',
      'LICENSE-3RD-PARTY.md': 'c',
      'NOTICE.rst': 'd',
      'license.go': 'package x',
      'notice_test.go': 'package x',
      'LICENSE.js': 'x',
      'AUTHORS.md': 'e',
      CONTRIBUTORS: 'f',
      PATENTS: 'g',
      'authors.go': 'package x'
    })
    const got = collectPackages([join(root, 'node_modules/files/i.js')], { root })
    expect(got[0].files.map((f) => f.name)).toEqual([
      'AUTHORS.md',
      'CONTRIBUTORS',
      'LICENSE-3RD-PARTY.md',
      'LICENSE-SQLITE',
      'LICENSE.txt',
      'NOTICE.rst',
      'PATENTS'
    ])
  })

  it('fails for a package whose only licence-like files are source files', () => {
    pkg(join(root, 'node_modules/code'), { name: 'code', version: '1.0.0', license: 'MIT' }, { 'license.go': 'package x', 'notice_test.go': 'package x', AUTHORS: 'not a licence' })
    expect(() => collectPackages([join(root, 'node_modules/code/i.js')], { root })).toThrow(/code@1\.0\.0 has no licen/)
  })

  it('attributes \\0-prefixed commonjs ids to their package, and the commonjs helpers to vite', () => {
    pkg(join(root, 'node_modules/cjs'), { name: 'cjs', version: '1.0.0', license: 'MIT' }, { LICENSE: 'cjs' })
    pkg(join(root, 'node_modules/vite'), { name: 'vite', version: '7.0.0', license: 'MIT' }, { 'LICENSE.md': 'vite' })
    const got = collectPackages(
      [
        '\0' + join(root, 'node_modules/cjs/index.js') + '?commonjs-proxy',
        '\0' + join(root, 'node_modules/cjs/index.js') + '?commonjs-module',
        '\0' + join(root, 'src/legacy.js') + '?commonjs-exports',
        '\0commonjsHelpers.js'
      ],
      { root }
    )
    expect(got.map((p) => p.name)).toEqual(['cjs', 'vite'])
  })

  it('fails for an unknown virtual module', () => {
    expect(() => collectPackages(['\0some-plugin:helper'], { root })).toThrow(/unknown virtual module/)
  })

  it.each(['virtual:foo', '~icons/x', 'src/index.ts', 'node_modules/foo/i.js'])('fails for the unattributable id %s', (id) => {
    // with the project as the working directory, as in a real build
    expect(() => collectPackages([id], { root: process.cwd() })).toThrow(/third-party-notices: unknown module/)
  })

  it('normalises backslashes in module ids', () => {
    pkg(join(root, 'node_modules/foo'), { name: 'foo', version: '1.0.0', license: 'MIT' }, { LICENSE: 'foo' })
    const win = (p: string) => p.replace(/\//g, '\\')
    const got = collectPackages([win(join(root, 'node_modules/foo/i.js')), win(join(root, 'src/a.ts'))], { root })
    expect(got.map((p) => p.name)).toEqual(['foo'])
  })

  it('fails for a module outside the project that is not in node_modules', () => {
    expect(() => collectPackages(['/elsewhere/lib.js'], { root })).toThrow(/outside the project/)
  })
})

describe('renderNotices', () => {
  it('says that nothing third-party is bundled', () => {
    expect(renderNotices([])).toMatch(/bundles no third-party code/)
  })

  it('reproduces every licence text with name, version and licence', () => {
    const text = renderNotices([{ name: 'foo', version: '1.2.3', license: 'MIT', files: [{ name: 'LICENSE', text: 'Copyright foo' }] }])
    expect(text).toContain('foo 1.2.3 (MIT)')
    expect(text).toContain('Copyright foo')
  })
})

describe('thirdPartyNotices', () => {
  const run = (bundle: Record<string, unknown>) => {
    let emitted = ''
    const plugin = thirdPartyNotices({ root }) as unknown as {
      generateBundle: (this: { emitFile: (f: { source: string }) => void }, o: unknown, b: unknown) => void
    }
    plugin.generateBundle.call({ emitFile: (f) => (emitted = f.source) }, {}, bundle)
    return emitted
  }

  it('lists packages whose modules render no JS (CSS) and packages of emitted assets', () => {
    pkg(join(root, 'node_modules/styles'), { name: 'styles', version: '1.0.0', license: 'MIT' }, { LICENSE: 'Copyright styles' })
    pkg(join(root, 'node_modules/fonts'), { name: 'fonts', version: '2.0.0', license: 'OFL-1.1' }, { LICENSE: 'Copyright fonts' })
    const text = run({
      'js/a.js': {
        type: 'chunk',
        modules: {
          [join(root, 'src/index.ts')]: { renderedLength: 10 },
          [join(root, 'node_modules/styles/dist/s.css')]: { renderedLength: 0 }
        }
      },
      'assets/f.woff2': { type: 'asset', originalFileNames: ['node_modules/fonts/f.woff2'] },
      'assets/own.svg': { type: 'asset', originalFileNames: ['src/own.svg'] },
      'assets/generated.css': { type: 'asset', originalFileNames: [] }
    })
    expect(text).toContain('styles 1.0.0 (MIT)')
    expect(text).toContain('fonts 2.0.0 (OFL-1.1)')
  })
})
