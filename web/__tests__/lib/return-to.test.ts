import { describe, it, expect, beforeEach } from 'vitest'
import { consumeReturnTo, isSafeReturnPath, rememberReturnTo } from '../../lib/return-to'

beforeEach(() => {
  sessionStorage.clear()
})

describe('return-to', () => {
  it('remembers a path once', () => {
    rememberReturnTo('/oauth/consent?request=abc')
    expect(consumeReturnTo()).toBe('/oauth/consent?request=abc')
    expect(consumeReturnTo()).toBeNull()
  })

  it('returns null when nothing was remembered', () => {
    expect(consumeReturnTo()).toBeNull()
  })

  it.each([
    'https://evil.test/',
    '//evil.test/path',
    '/\\evil.test',
    'javascript:alert(1)',
    'jobs/123',
    '',
    '/jobs\n/x',
  ])('refuses a path that could leave the site: %j', (path) => {
    expect(isSafeReturnPath(path)).toBe(false)
    rememberReturnTo(path)
    expect(consumeReturnTo()).toBeNull()
  })

  it('refuses a value planted directly in storage', () => {
    sessionStorage.setItem('return_to', '//evil.test')
    expect(consumeReturnTo()).toBeNull()
    expect(sessionStorage.getItem('return_to')).toBeNull()
  })

  it.each(['/login', '/login?x=1', '/auth/callback?access_token=t'])(
    'never returns to a sign-in page: %s',
    (path) => {
      rememberReturnTo(path)
      expect(consumeReturnTo()).toBeNull()
    }
  )

  it('accepts ordinary app paths', () => {
    for (const path of ['/', '/jobs/123', '/perfil', '/jobs?page=2']) {
      expect(isSafeReturnPath(path)).toBe(true)
    }
  })
})
