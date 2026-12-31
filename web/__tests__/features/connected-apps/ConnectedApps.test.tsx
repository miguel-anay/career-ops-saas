import { describe, it, expect, beforeEach, vi } from 'vitest'
import { render, screen, waitFor, fireEvent, cleanup } from '@testing-library/react'
import React from 'react'
import { ConnectedApps } from '../../../features/connected-apps/ConnectedApps'

const { mockApiGet, mockApiDelete, mockToastSuccess, mockToastError } = vi.hoisted(() => ({
  mockApiGet: vi.fn(),
  mockApiDelete: vi.fn(),
  mockToastSuccess: vi.fn(),
  mockToastError: vi.fn(),
}))

vi.mock('../../../lib/api', () => ({ apiGet: mockApiGet, apiDelete: mockApiDelete }))
vi.mock('sonner', () => ({ toast: { success: mockToastSuccess, error: mockToastError } }))

const apps = [
  {
    id: 'g-1',
    client_name: 'Claude',
    client_id: 'https://claude.ai/oauth/client-metadata',
    scopes: ['career:read'],
    created_at: '2026-12-30T10:00:00Z',
    last_used_at: '2026-12-31T09:00:00Z',
  },
  {
    id: 'g-2',
    client_name: 'Other App',
    client_id: 'https://other.test/meta',
    scopes: ['career:read', 'career:write'],
    created_at: '2026-12-29T10:00:00Z',
    last_used_at: null,
  },
]

beforeEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('ConnectedApps', () => {
  it('lists each app with its host and what it can do', async () => {
    mockApiGet.mockResolvedValueOnce(apps)
    render(<ConnectedApps />)

    expect(await screen.findByText('Claude')).toBeInTheDocument()
    expect(mockApiGet).toHaveBeenCalledWith('/api/me/connected-apps')
    expect(screen.getByText('(claude.ai)')).toBeInTheDocument()
    expect(screen.getByText('Other App')).toBeInTheDocument()
    expect(screen.getByText(/Add and change jobs, applications and your profile/)).toBeInTheDocument()
    expect(screen.getByText(/Last used never/)).toBeInTheDocument()
  })

  it('says so when there are none', async () => {
    mockApiGet.mockResolvedValueOnce([])
    render(<ConnectedApps />)
    expect(await screen.findByText('No connected apps.')).toBeInTheDocument()
  })

  it('revoking removes only that app from the list', async () => {
    mockApiGet.mockResolvedValueOnce(apps)
    mockApiDelete.mockResolvedValueOnce(undefined)
    render(<ConnectedApps />)

    fireEvent.click(await screen.findByRole('button', { name: 'Revoke Claude' }))

    await waitFor(() => {
      expect(mockApiDelete).toHaveBeenCalledWith('/api/me/connected-apps/g-1')
    })
    await waitFor(() => {
      expect(screen.queryByText('Claude')).not.toBeInTheDocument()
    })
    expect(screen.getByText('Other App')).toBeInTheDocument()
    expect(mockToastSuccess).toHaveBeenCalled()
  })

  it('keeps the app listed when revoking fails', async () => {
    mockApiGet.mockResolvedValueOnce(apps)
    mockApiDelete.mockRejectedValueOnce(new Error('boom'))
    render(<ConnectedApps />)

    fireEvent.click(await screen.findByRole('button', { name: 'Revoke Claude' }))

    await waitFor(() => {
      expect(mockToastError).toHaveBeenCalled()
    })
    expect(screen.getByText('Claude')).toBeInTheDocument()
  })

  it('reports a failed load instead of showing an empty list', async () => {
    mockApiGet.mockRejectedValueOnce(new Error('boom'))
    render(<ConnectedApps />)
    expect(await screen.findByText('Could not load connected apps.')).toBeInTheDocument()
    expect(screen.queryByText('No connected apps.')).not.toBeInTheDocument()
  })
})
