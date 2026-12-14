import { describe, expect, it } from 'vitest'
import { fileLinkOf, resolveCitations } from './citations'

const ORIGIN = 'https://ocis.example'
const link = `${ORIGIN}/f/d$s%21item-1`

describe('fileLinkOf', () => {
  it('accepts only a private link on the oCIS origin', () => {
    expect(fileLinkOf(link, ORIGIN)).toBe(link)
    expect(fileLinkOf('https://OCIS.example/f/x', ORIGIN)).toBe('https://ocis.example/f/x')
    for (const bad of [
      'https://evil.example/f/x',
      'http://ocis.example/f/x', // another scheme is another origin
      'https://ocis.example:444/f/x',
      'https://ocis.example/g/x',
      'https://ocis.example/f/',
      'https://ocis.example/f/a/b',
      'https://ocis.example/f/x?y=1',
      'https://ocis.example/f/x#y',
      'https://u:p@ocis.example/f/x',
      'javascript:alert(1)',
      '//ocis.example/f/x',
      '/f/x',
      'https://ocis.example/f/a%2Fb',
      'https://ocis.example/f/..',
      'https://ocis.example/f/%2e%2e',
      '',
      42,
      null
    ]) {
      expect(fileLinkOf(bad, ORIGIN), String(bad)).toBeNull()
    }
    expect(fileLinkOf(link, '')).toBeNull()
    expect(fileLinkOf(link, 'not a url')).toBeNull()
  })
})

describe('resolveCitations', () => {
  it('keeps valid entries once, checks each link and caps the list', () => {
    const cs = resolveCitations(
      [
        { ref: 'f0123abcd', file_id: 'd!1', name: 'a.txt', link },
        { ref: 'f0123abcd', file_id: 'd!2', name: 'dup.txt', link },
        { ref: 'f1111aaaa', file_id: 'd!3', name: 'b.txt', link: 'https://evil.example/f/x' },
        { ref: 'nope', file_id: 'd!4', name: 'c.txt', link },
        { ref: 'f2222bbbb', file_id: 'd!5', name: '', link },
        { ref: 'f3333cccc', name: 5, link },
        'garbage'
      ],
      ORIGIN
    )
    expect(cs).toEqual([
      { ref: 'f0123abcd', name: 'a.txt', href: link },
      { ref: 'f1111aaaa', name: 'b.txt', href: null }
    ])
    expect(resolveCitations(undefined, ORIGIN)).toEqual([])
    expect(resolveCitations({}, ORIGIN)).toEqual([])
    const many = Array.from({ length: 60 }, (_, i) => ({
      ref: `f${i.toString(16).padStart(8, '0')}`,
      file_id: 'x',
      name: 'n',
      link
    }))
    expect(resolveCitations(many, ORIGIN)).toHaveLength(50)
  })
})
