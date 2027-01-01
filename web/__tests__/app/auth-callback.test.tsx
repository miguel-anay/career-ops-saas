import { describe, it, expect, beforeEach, vi } from 'vitest'
import { render, waitFor, cleanup } from '@testing-library/react'
import React from 'react'
import AuthCallbackPage from '../../app/auth/callback/page'

const { mockRouter, mockStoreTokens, query } = vi.hoisted(() => ({
  mockRouter: { push: vi.fn(), replace: vi.fn() },
  mockStoreTokens: vi.fn(),
  query: { access_token: 'a' as string | null, refresh_token: 'r' as string | null },
}))

vi.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
  useSearchParams: () => ({ get: (key: 'access_token' | 'refresh_token') => query[key] ?? null }),
}))
vi.mock('../../lib/auth', () => ({ storeTokens: mockStoreTokens }))

beforeEach(() => {
  cleanup()
  vi.clearAllMocks()
  sessionStorage.clear()
  query.access_token = 'a'
  query.refresh_token = 'r'
})

describe('auth callback', () => {
  it('goes home when no page was remembered', async () => {
    render(<AuthCallbackPage />)
    await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/'))
    expect(mockStoreTokens).toHaveBeenCalledWith('a', 'r')
  })

  it('returns to the page the visitor was heading to', async () => {
    sessionStorage.setItem('return_to', '/oauth/consent?request=req-1')
    render(<AuthCallbackPage />)
    await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/oauth/consent?request=req-1'))
    expect(sessionStorage.getItem('return_to')).toBeNull()
  })

  it('ignores a remembered value that would leave the site', async () => {
    sessionStorage.setItem('return_to', '//evil.test/steal')
    render(<AuthCallbackPage />)
    await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/'))
  })

  it('goes to sign-in when the tokens are missing', async () => {
    query.access_token = null
    render(<AuthCallbackPage />)
    await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/login'))
    expect(mockStoreTokens).not.toHaveBeenCalled()
  })
})
