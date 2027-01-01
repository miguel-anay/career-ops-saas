import { describe, it, expect, beforeAll, afterAll } from 'vitest'
import { randomUUID } from 'node:crypto'
import pg from 'pg'

// store-evaluation against a REAL Postgres, through the real tenantQuery and
// repository: the SQL names columns added by migration 010 and depends on
// row-level security, neither of which a mocked pg can check.
//
// Skips unless both URLs are set (app_user for the code under test, the
// owner for seeding and reading back):
//   TEST_DATABASE_URL="postgres://app_user:app_pw@localhost:5432/careerops?sslmode=disable" \
//   TEST_ADMIN_DATABASE_URL="postgres://careerops:careerops@localhost:5432/careerops?sslmode=disable" \
//   npx vitest run tests/integration/store-evaluation-real-db.test.mjs

const { TEST_DATABASE_URL, TEST_ADMIN_DATABASE_URL } = process.env
const enabled = Boolean(TEST_DATABASE_URL && TEST_ADMIN_DATABASE_URL)
const describeIfDb = enabled ? describe : describe.skip

process.env.DATABASE_URL = TEST_DATABASE_URL || 'postgres://unused'

const { pool } = enabled ? await import('../../lib/db.mjs') : { pool: null }
const { handleStoreEvaluation } = enabled
  ? await import('../../jobs/store-evaluation.mjs')
  : { handleStoreEvaluation: null }

const TEXT = `## Block A — Role & Company Fit
Good.

**Overall Score: 2.0/5**`

describeIfDb('store-evaluation (real Postgres)', () => {
  let admin
  let owner
  let other
  let jobId

  const one = async (sql, params) => (await admin.query(sql, params)).rows[0]

  beforeAll(async () => {
    admin = new pg.Pool({ connectionString: TEST_ADMIN_DATABASE_URL })
    const tag = randomUUID()
    const seedUser = async (name) =>
      (await one(`INSERT INTO users (email, google_id) VALUES ($1, $2) RETURNING id`, [
        `${name}-${tag}@test.invalid`,
        `${name}-${tag}`,
      ])).id
    owner = await seedUser('store-owner')
    other = await seedUser('store-other')
    jobId = (await one(
      `INSERT INTO jobs (user_id, title, company, url, status, scraped_content)
       VALUES ($1, 'Staff Engineer', 'Acme', $2, 'new', 'posting text') RETURNING id`,
      [owner, `https://jobs.test/${tag}`]
    )).id
  })

  afterAll(async () => {
    await admin.query(`DELETE FROM users WHERE id = ANY($1::uuid[])`, [[owner, other]])
    await admin.end()
    await pool.end()
  })

  const state = async () => ({
    application: await one(`SELECT score::float8 AS score, status, notes FROM applications WHERE job_id = $1`, [jobId]),
    reports: (await admin.query(
      `SELECT r.content_md, r.origin, r.model, r.blocks_json FROM reports r
       JOIN applications a ON a.id = r.application_id WHERE a.job_id = $1`,
      [jobId]
    )).rows,
    jobStatus: (await one(`SELECT status FROM jobs WHERE id = $1`, [jobId])).status,
    usage: (await admin.query(`SELECT evaluations_count FROM usage WHERE user_id = $1`, [owner])).rows,
  })

  it('stores nothing when the payload names a job of another user', async () => {
    await expect(
      handleStoreEvaluation({ data: { user_id: other, job_id: jobId, content_md: TEXT, score: 4.5 } })
    ).rejects.toThrow()

    const after = await state()
    expect(after.application).toBeUndefined()
    expect(after.reports).toEqual([])
    expect(after.jobStatus).toBe('new')
  })

  it('stores the report with its origin, sets the declared score and does not count usage', async () => {
    await handleStoreEvaluation({
      data: { user_id: owner, job_id: jobId, content_md: TEXT, score: 4.5, model: 'some-model-1' },
    })

    const after = await state()
    expect(after.application).toEqual({ score: 4.5, status: 'Evaluated', notes: null })
    expect(after.reports).toEqual([
      {
        content_md: TEXT,
        origin: 'client',
        model: 'some-model-1',
        blocks_json: [{ label: 'Role & Company Fit', content: 'Good.' }],
      },
    ])
    expect(after.jobStatus).toBe('evaluated')
    expect(after.usage).toEqual([])
  })

  it('replaces the report when the job is evaluated again', async () => {
    await handleStoreEvaluation({
      data: { user_id: owner, job_id: jobId, content_md: 'second take', score: 1 },
    })

    const after = await state()
    expect(after.application.score).toBe(1)
    expect(after.reports).toHaveLength(1)
    expect(after.reports[0]).toMatchObject({ content_md: 'second take', origin: 'client', model: null })
    expect(after.reports[0].blocks_json).toEqual({ parse_error: true, raw: 'second take' })
    expect(after.usage).toEqual([])
  })
})
