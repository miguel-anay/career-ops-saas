import { describe, it, expect, beforeEach, vi } from 'vitest'
import { render, screen, waitFor, fireEvent, cleanup } from '@testing-library/react'
import React from 'react'
import OAuthConsentPage from '../../app/oauth/consent/page'

const { mockApiGet, mockApiPost, mockIsAuthenticated, mockRouter, params, FakeApiError } = vi.hoisted(() => {
  class FakeApiError extends Error {
    status: number
    constructor(status: number) {
      super('api error')
      this.status = status
    }
  }
  return {
    mockApiGet: vi.fn(),
    mockApiPost: vi.fn(),
    mockIsAuthenticated: vi.fn(() => true),
    mockRouter: { push: vi.fn(), replace: vi.fn() },
    params: { request: 'req-1' as string | null },
    FakeApiError,
  }
})

vi.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
  useSearchParams: () => ({ get: (key: string) => (key === 'request' ? params.request : null) }),
}))
vi.mock('../../lib/api', () => ({ apiGet: mockApiGet, apiPost: mockApiPost, ApiError: FakeApiError }))
vi.mock('../../lib/auth', () => ({ isAuthenticated: mockIsAuthenticated }))

const request = {
  client_name: 'Claude',
  client_id: 'https://claude.ai/oauth/client-metadata',
  redirect_host: 'claude.ai',
  scopes: ['career:read'],
}

beforeEach(() => {
  cleanup()
  vi.clearAllMocks()
  sessionStorage.clear()
  params.request = 'req-1'
  mockIsAuthenticated.mockReturnValue(true)
  // jsdom's window.location is not directly assignable; replace it wholesale.
  const win = window as unknown as { location?: unknown }
  delete win.location
  win.location = { href: '', pathname: '/oauth/consent', search: '?request=req-1' }
})

describe('OAuth consent page', () => {
  it('shows who is asking, where the user will be sent and what is granted', async () => {
    mockApiGet.mockResolvedValueOnce(request)
    render(<OAuthConsentPage />)

    expect(await screen.findByText(/Claude wants to access your Career Ops account/)).toBeInTheDocument()
    expect(mockApiGet).toHaveBeenCalledWith('/api/oauth/requests/req-1')
    expect(screen.getAllByText('claude.ai').length).toBeGreaterThan(0)
    expect(screen.getByText(/Read your jobs, applications, evaluation reports, CV and profile/)).toBeInTheDocument()
    expect(mockApiPost).not.toHaveBeenCalled()
  })

  it('shows a scope it has no label for as-is instead of hiding it', async () => {
    mockApiGet.mockResolvedValueOnce({ ...request, scopes: ['career:read', 'career:admin'] })
    render(<OAuthConsentPage />)
    expect(await screen.findByText('career:admin')).toBeInTheDocument()
  })

  it('Allow sends approve:true and follows the redirect the API returns', async () => {
    mockApiGet.mockResolvedValueOnce(request)
    mockApiPost.mockResolvedValueOnce({ redirect_url: 'https://claude.ai/api/mcp/auth_callback?code=c&state=s' })
    render(<OAuthConsentPage />)

    fireEvent.click(await screen.findByRole('button', { name: 'Allow' }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledWith('/api/oauth/requests/req-1/decision', { approve: true })
    })
    await waitFor(() => {
      expect(window.location.href).toBe('https://claude.ai/api/mcp/auth_callback?code=c&state=s')
    })
  })

  it('Deny sends approve:false', async () => {
    mockApiGet.mockResolvedValueOnce(request)
    mockApiPost.mockResolvedValueOnce({ redirect_url: 'https://claude.ai/api/mcp/auth_callback?error=access_denied' })
    render(<OAuthConsentPage />)

    fireEvent.click(await screen.findByRole('button', { name: 'Deny' }))

    await waitFor(() => {
      expect(mockApiPost).toHaveBeenCalledWith('/api/oauth/requests/req-1/decision', { approve: false })
    })
    await waitFor(() => {
      expect(window.location.href).toContain('error=access_denied')
    })
  })

  it('a signed-out visitor is sent to sign in and comes back to the same request', async () => {
    mockIsAuthenticated.mockReturnValue(false)
    render(<OAuthConsentPage />)

    await waitFor(() => {
      expect(mockRouter.replace).toHaveBeenCalledWith('/login')
    })
    expect(sessionStorage.getItem('return_to')).toBe('/oauth/consent?request=req-1')
    expect(mockApiGet).not.toHaveBeenCalled()
  })

  it('an expired or foreign request shows that it is gone, with no buttons', async () => {
    mockApiGet.mockRejectedValueOnce(new FakeApiError(404))
    render(<OAuthConsentPage />)

    expect(await screen.findByText('This request is no longer available')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Allow' })).not.toBeInTheDocument()
  })

  it('a missing request id never calls the API', async () => {
    params.request = null
    render(<OAuthConsentPage />)
    expect(await screen.findByText('This request is no longer available')).toBeInTheDocument()
    expect(mockApiGet).not.toHaveBeenCalled()
  })

  it('a failed decision grants nothing and says so', async () => {
    mockApiGet.mockResolvedValueOnce(request)
    mockApiPost.mockRejectedValueOnce(new FakeApiError(500))
    render(<OAuthConsentPage />)

    fireEvent.click(await screen.findByRole('button', { name: 'Allow' }))

    expect(await screen.findByText('Something went wrong')).toBeInTheDocument()
    expect(window.location.href).toBe('')
  })
})
