// A vite/rollup plugin that writes dist/THIRD_PARTY_LICENSES.txt: the licence and
// notice files of every npm package with code or assets in the bundle. oCIS Web provides
// vue, pinia, vue3-gettext, luxon and the ownCloud Web packages at run time (the
// extension SDK externalises them), so today only vite's small preload helper is
// bundled; any package that lands in the bundle later is picked up here, and the
// build fails if one has no licence file or a module cannot be attributed.
import { existsSync, readFileSync, readdirSync, realpathSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'

export const FILE_NAME = 'THIRD_PARTY_LICENSES.txt'

// helpers that plugins inject as virtual modules, by the package that ships them
// (vite bundles the commonjs plugin, whose helpers are commonjsHelpers.js)
const VIRTUAL = [
  ['vite/', 'vite'],
  ['commonjsHelpers', 'vite'],
  ['plugin-vue:', '@vitejs/plugin-vue']
]

// LICENSE, LICENSE.txt, LICENSE-SQLITE, LICENSE-3RD-PARTY.md, ... but not license.go;
// besides the licences, NOTICE, PATENTS and the AUTHORS or CONTRIBUTORS files that
// BSD-style licences name as the copyright holders ("The X Authors") are copied.
// Only the top level of a package is read: a licence kept only in a subdirectory
// (such as a REUSE-style LICENSES/) is not found and fails the build (fail closed).
const SUFFIX = '(-[a-z0-9_-]+)?(\\.(txt|md|rst))?$'
const LICENSE = new RegExp(`^(licen[cs]e|copying)${SUFFIX}`, 'i')
const NOTICE = new RegExp(`^(licen[cs]e|copying|notice|patents|authors|contributors)${SUFFIX}`, 'i')

const fail = (msg) => {
  throw new Error(`third-party-notices: ${msg}`)
}

// module ids with forward slashes, so no check depends on path.sep
const slashes = (p) => p.replace(/\\/g, '/')
const isAbsoluteId = (id) => id.startsWith('/') || /^[A-Za-z]:\//.test(id)
const MARKER = '/node_modules/'

// the directory of the package that holds a node_modules path
const packageDirOf = (file) => {
  const at = file.lastIndexOf(MARKER)
  const head = file.slice(0, at + MARKER.length)
  const parts = file.slice(at + MARKER.length).split('/')
  const name = parts[0].startsWith('@') ? parts.slice(0, 2).join('/') : parts[0]
  return head + name
}

// node resolution of a package name, starting from each directory in turn
const findPackageDir = (name, fromDirs) => {
  for (const from of fromDirs) {
    // walk up from the real directory: pnpm links a package's dependencies
    // next to the package itself, not next to the link
    if (!existsSync(from)) continue
    for (let dir = realpathSync(from); ; dir = resolve(dir, '..')) {
      const candidate = join(dir, 'node_modules', name)
      if (existsSync(join(candidate, 'package.json'))) return realpathSync(candidate)
      if (dir === resolve(dir, '..')) break
    }
  }
  return fail(`package ${name} not found`)
}

const readPackage = (dir) => {
  const json = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'))
  const files = readdirSync(dir)
    .filter((f) => NOTICE.test(f) && statSync(join(dir, f)).isFile())
    .sort()
  if (!files.some((f) => LICENSE.test(f))) fail(`${json.name}@${json.version} has no licence file in ${dir}`)
  return {
    name: json.name,
    version: json.version,
    license: typeof json.license === 'string' ? json.license : 'see the licence text',
    files: files.map((f) => ({ name: f, text: readFileSync(join(dir, f), 'utf8') }))
  }
}

/**
 * The bundled packages for a list of module ids and asset source paths,
 * sorted by name. Only an absolute path counts as a file: in node_modules it
 * belongs to its package, inside root it is the project's own. Any other id must
 * be a known virtual module (\0-prefixed or bare, such as virtual:x). Throws for
 * a package without a licence file, an unknown module and a file outside the
 * project and node_modules.
 */
export const collectPackages = (ids, { root, resolveFrom = [] }) => {
  const dirs = new Set()
  const base = slashes(resolve(root)).replace(/\/?$/, '/')
  for (const raw of ids) {
    let id = slashes(raw.split('?')[0])
    // the commonjs plugin wraps real files as \0<path>?commonjs-proxy and the like
    if (id.startsWith('\0') && isAbsoluteId(id.slice(1))) id = id.slice(1)
    if (isAbsoluteId(id)) {
      if (id.includes(MARKER)) dirs.add(packageDirOf(id))
      else if (!id.startsWith(base)) fail(`module ${JSON.stringify(raw)} is outside the project`)
      continue
    }
    const name = id.startsWith('\0') ? id.slice(1) : id
    const hit = VIRTUAL.find(([prefix]) => name.startsWith(prefix))
    if (!hit) fail(`unknown ${name === id ? '' : 'virtual '}module ${JSON.stringify(raw)}: add the package that provides it`)
    dirs.add(findPackageDir(hit[1], [root, ...resolveFrom]))
  }
  return [...dirs].map(readPackage).sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
}

const RULE = '='.repeat(78)

export const renderNotices = (packages) => {
  const head = [
    'Third-party software in the web-app-agent extension (ocis-agent)',
    '',
    'The extension itself is licensed under Apache-2.0 (see LICENSE and NOTICE of',
    'https://github.com/owncloud/ocis-agent). Vue, Pinia, vue3-gettext, luxon and',
    'the ownCloud Web packages are provided by oCIS Web at run time and are not',
    'part of this bundle.',
    ''
  ]
  if (packages.length === 0) return [...head, 'The extension bundles no third-party code.', ''].join('\n')
  const body = packages.flatMap((p) => [
    RULE,
    `${p.name} ${p.version} (${p.license})`,
    RULE,
    ...p.files.flatMap((f) => [`--- ${f.name} ---`, f.text.trimEnd(), ''])
  ])
  return [...head, 'The extension bundles code of the following packages:', '', ...body].join('\n')
}

/**
 * The module ids and asset sources of a bundle. Every module of a chunk counts,
 * also one that renders no JS (the stub of a CSS file), and every asset whose
 * source file is known (fonts or images referenced from a package's CSS).
 */
const bundleIds = (bundle, root) =>
  Object.values(bundle).flatMap((item) =>
    item.type === 'chunk'
      ? Object.keys(item.modules)
      : (item.originalFileNames ?? []).map((f) => resolve(root, f))
  )

/** The plugin; resolveFrom adds directories to look up helper packages from. */
export const thirdPartyNotices = ({ root = process.cwd(), resolveFrom = [] } = {}) => ({
  name: 'third-party-notices',
  generateBundle(_options, bundle) {
    const ids = bundleIds(bundle, root)
    this.emitFile({ type: 'asset', fileName: FILE_NAME, source: renderNotices(collectPackages(ids, { root, resolveFrom })) })
  }
})
