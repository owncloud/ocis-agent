import { describe, expect, it } from 'vitest'
import { credLabel, diffLines, kindIcon, kindLabel, kindTone, KNOWN_KINDS, memoryEdit } from './kinds'

const t = (s: string) => s

describe('activity kinds', () => {
  it('labels every kind the sidecar writes', () => {
    const written = [
      'approval_requested',
      'approval_decided',
      'approval_expired',
      'approval_acknowledged',
      'tool_call',
      'action_executed',
      'policy_denied',
      'tampered',
      'memory_changed',
      'memory_edited',
      'job_finished',
      'job_cancelled',
      'job_undo_requested',
      'chat_message',
      'conversation_deleted',
      'agent_paused',
      'agent_resumed',
      'agent_dormant',
      'policy_changed',
      'proactive_started',
      'proactive_skipped',
      'skill_used',
      'token_created',
      'token_renewed',
      'token_deleted',
      'token_label_closed',
      'token_revoked_all',
      'token_invalid',
      'token_expired',
      'token_anomaly',
      'unenrolled'
    ]
    expect([...KNOWN_KINDS].sort()).toEqual([...written].sort())
    for (const k of written) expect(kindLabel(k, t)).toMatch(/^[A-Z]/)
  })

  it('names the review events', () => {
    expect(kindLabel('proactive_started', t)).toBe('Review started')
    expect(kindLabel('skill_used', t)).toBe('Skill used')
    expect(kindLabel('proactive_skipped', t)).toBe('Review skipped')
    expect(kindLabel('job_undo_requested', t)).toBe('Undo requested')
  })

  it('has no label for an unknown kind, also not for inherited names', () => {
    expect(kindLabel('brand_new', t)).toBeNull()
    expect(kindLabel('constructor', t)).toBeNull()
    expect(kindLabel('__proto__', t)).toBeNull()
  })

  it('names who acted', () => {
    expect(credLabel('oidc', t)).toBe('You')
    expect(credLabel('app', t)).toBe('The agent')
    expect(credLabel('', t)).toBeNull()
    expect(credLabel('other', t)).toBeNull()
  })

  it('classes diff lines by their first character only', () => {
    expect(diffLines('+a\n-b\n~ trailing newline changed\n c\n+\n')).toEqual([
      { kind: 'add', text: '+a' },
      { kind: 'del', text: '-b' },
      { kind: 'note', text: '~ trailing newline changed' },
      { kind: 'context', text: ' c' },
      { kind: 'add', text: '+' }
    ])
    expect(diffLines('x-+')).toEqual([{ kind: 'context', text: 'x-+' }])
  })

  it('splits a memory edit detail into name and diff', () => {
    expect(memoryEdit('name=notes/a.md; diff=+x\n-y\n')).toEqual({ name: 'notes/a.md', diff: '+x\n-y\n' })
    expect(memoryEdit('name=profile.md; diff=+a; diff=b')).toEqual({ name: 'profile.md', diff: '+a; diff=b' })
    expect(memoryEdit('something else')).toBeNull()
  })

  it('gives every kind an icon from the fixed set, unknown kinds a question mark', () => {
    const icons = new Set([
      'hourglass', 'checkbox-circle', 'time', 'tools', 'play-circle', 'forbid', 'brain', 'file-edit', 'task',
      'close-circle', 'chat-3', 'chat-delete', 'pause-circle', 'settings-3', 'search-eye', 'key-2', 'lock',
      'alarm-warning', 'stop-circle', 'magic', 'arrow-go-back'
    ])
    for (const k of KNOWN_KINDS) expect(icons.has(kindIcon(k))).toBe(true)
    expect(kindIcon('brand_new')).toBe('question')
    expect(kindIcon('constructor')).toBe('question')
  })

  it('marks refusals and token trouble as danger', () => {
    const danger = ['policy_denied', 'tampered', 'token_revoked_all', 'token_invalid', 'token_anomaly']
    for (const k of KNOWN_KINDS) expect(kindTone(k)).toBe(danger.includes(k) ? 'danger' : 'neutral')
    expect(kindTone('brand_new')).toBe('neutral')
  })
})
