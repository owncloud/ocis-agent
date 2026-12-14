import type { Plugin } from 'vite'

export interface BundledPackage {
  name: string
  version: string
  license: string
  files: { name: string; text: string }[]
}

export const FILE_NAME: string
export function collectPackages(ids: string[], options: { root: string; resolveFrom?: string[] }): BundledPackage[]
export function renderNotices(packages: BundledPackage[]): string
export function thirdPartyNotices(options?: { root?: string; resolveFrom?: string[] }): Plugin
