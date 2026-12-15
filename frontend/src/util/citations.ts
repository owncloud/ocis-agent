// Citations: the files an answer cites with [[file:<ref>]] markers. The
// server resolves the markers against the job's own tool results and sends
// each file's private link; the extension turns a marker into a link only
// for such an entry, and only when the link is a private link on the oCIS
// origin the extension runs on. Model text never becomes a link.

export interface ResolvedCitation {
  ref: string
  name: string // untrusted file name: render through visibleNodes
  href: string | null // a checked private link, or null (shown without a link)
}

export const MAX_CITATIONS = 50
const REF = /^f[0-9a-f]{8}$/
const SEGMENT = /^[A-Za-z0-9._~!$&'()*+,;=:@%-]+$/

// fileLinkOf returns link when it is a private link (/f/<one segment>) on
// origin, without credentials, query or fragment; otherwise null.
export const fileLinkOf = (link: unknown, origin: string): string | null => {
  if (typeof link !== 'string' || link === '' || origin === '') return null
  let u: URL
  let o: URL
  try {
    u = new URL(link)
    o = new URL(origin)
  } catch {
    return null
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') return null
  if (u.origin !== o.origin || u.username !== '' || u.password !== '') return null
  if (u.search !== '' || u.hash !== '' || link.includes('?') || link.includes('#')) return null
  const seg = u.pathname.startsWith('/f/') ? u.pathname.slice(3) : ''
  if (seg === '' || !SEGMENT.test(seg) || /%2f|%5c|%2e/i.test(seg) || seg === '.' || seg === '..') return null
  return u.href
}

// resolveCitations validates the citations of a message view: a ref of the
// expected shape, a name, each ref once, at most MAX_CITATIONS; the href is
// kept only if fileLinkOf accepts it.
export const resolveCitations = (raw: unknown, origin: string): ResolvedCitation[] => {
  if (!Array.isArray(raw)) return []
  const out: ResolvedCitation[] = []
  const seen = new Set<string>()
  for (const c of raw) {
    if (out.length >= MAX_CITATIONS) break
    if (typeof c !== 'object' || c === null) continue
    const { ref, name, link } = c as Record<string, unknown>
    if (typeof ref !== 'string' || !REF.test(ref) || seen.has(ref)) continue
    if (typeof name !== 'string' || name === '') continue
    seen.add(ref)
    out.push({ ref, name, href: fileLinkOf(link, origin) })
  }
  return out
}
