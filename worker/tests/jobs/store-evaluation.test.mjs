import { vi, describe, it, expect, beforeEach } from 'vitest'

// The handler wires the real PgEvaluationRepository into the StoreEvaluation
// use case; only tenantQuery is mocked. This proves the wiring end to end and
// the one thing that makes this job different from evaluate-job: no model is
// called and usage is not written.

const mockTenantQuery = vi.fn()
const mockAnthropicEvaluate = vi.fn()

vi.mock('../../lib/db.mjs', () => ({ tenantQuery: mockTenantQuery }))
vi.mock('../../lib/anthropic.mjs', () => ({ evaluate: mockAnthropicEvaluate }))

const { handleStoreEvaluation } = await import('../../jobs/store-evaluation.mjs')

const TEXT = `## Block A — Role & Company Fit
Good.

**Overall Score: 4.0/5**`

describe('handleStoreEvaluation', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockTenantQuery.mockResolvedValue({ rows: [{ id: 'app-1' }] })
  })

  it('stores the client evaluation as the payload user, without a model call or a usage write', async () => {
    await handleStoreEvaluation({
      data: { user_id: 'user-1', job_id: 'job-1', content_md: TEXT, score: 4.5, model: 'some-model-1' },
    })

    const statements = mockTenantQuery.mock.calls.map(([, sql]) => sql.trim().split(/\s+/).slice(0, 3).join(' '))
    expect(statements).toEqual([
      'INSERT INTO applications',
      'DELETE FROM reports',
      'INSERT INTO reports',
      'UPDATE jobs SET',
    ])
    for (const [userId] of mockTenantQuery.mock.calls) {
      expect(userId).toBe('user-1')
    }

    expect(mockTenantQuery.mock.calls[0][2]).toEqual(['user-1', 'job-1', 4.5, null])
    const reportParams = mockTenantQuery.mock.calls[2][2]
    expect(reportParams[2]).toBe(TEXT)
    expect(reportParams.slice(4)).toEqual(['client', 'some-model-1'])
    expect(mockTenantQuery.mock.calls[3][2]).toEqual(['job-1', 'user-1'])

    expect(mockAnthropicEvaluate).not.toHaveBeenCalled()
  })

  it('rejects a payload with an out-of-range score before any write', async () => {
    await expect(
      handleStoreEvaluation({ data: { user_id: 'user-1', job_id: 'job-1', content_md: TEXT, score: 9 } })
    ).rejects.toThrow(RangeError)

    expect(mockTenantQuery).not.toHaveBeenCalled()
  })
})
