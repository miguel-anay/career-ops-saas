// PgEvaluationRepository — adapter implementing EvaluationRepository:
//   1. UPSERT applications (score, status 'Evaluated', notes) — ON CONFLICT
//      (job_id) so re-evaluating an already-evaluated job updates in place
//      instead of violating applications_job_id_key
//   2. DELETE stale reports for the application, then INSERT the new one —
//      GetReportByApplicationID reads LIMIT 1 with no ORDER BY, so exactly
//      one report per application may exist
//   3. UPSERT usage (evaluations_count +1 for current month) — skipped for
//      an evaluation the server's model did not write (`countUsage: false`)
//   4. UPDATE jobs.status to 'evaluated'
//
// All writes go through the RLS-scoped `tenantQuery` (worker/lib/db.mjs).

export class PgEvaluationRepository {
  #tenantQuery

  /**
   * @param {object} deps
   * @param {Function} deps.tenantQuery - RLS-scoped query function (worker/lib/db.mjs)
   */
  constructor({ tenantQuery }) {
    this.#tenantQuery = tenantQuery
  }

  /**
   * @param {string} userId
   * @param {string} jobId
   * @param {import('../domain/Evaluation.mjs').Evaluation} evaluation
   * @param {object} [options]
   * @param {'server' | 'client'} [options.origin] - who wrote the evaluation
   * @param {string | null} [options.model] - model name a client reported
   * @param {boolean} [options.countUsage] - whether it counts against the
   *   user's monthly evaluations (it does when the server's model ran)
   * @returns {Promise<void>}
   */
  async save(userId, jobId, evaluation, { origin = 'server', model = null, countUsage = true } = {}) {
    const currentMonth = new Date().toISOString().slice(0, 7) // YYYY-MM

    // 1. UPSERT into applications — re-evaluation updates the existing row.
    // The row is selected FROM jobs, not built from the parameters: row-level
    // security on applications only checks its own user_id, so a payload
    // naming another user's job would otherwise create an application of
    // this user on that job, and block its owner's own evaluation through
    // applications_job_id_key. Read through RLS, a job that is not this
    // user's yields no row and nothing is written.
    const appResult = await this.#tenantQuery(
      userId,
      `INSERT INTO applications (user_id, job_id, score, status, notes)
       SELECT j.user_id, j.id, $3, 'Evaluated', $4
         FROM jobs j
        WHERE j.id = $2::uuid AND j.user_id = $1::uuid
       ON CONFLICT (job_id) DO UPDATE
         SET score = EXCLUDED.score, status = 'Evaluated', notes = EXCLUDED.notes
       RETURNING id`,
      [userId, jobId, evaluation.score, evaluation.statusNote]
    )

    const applicationId = appResult.rows[0]?.id
    if (!applicationId) {
      throw new Error(`evaluation not stored: job ${jobId} does not exist for this user`)
    }

    // 2. Replace the report: delete any stale one, then INSERT (always —
    // T-58 ensures blocks_json is set even on parse error)
    await this.#tenantQuery(
      userId,
      `DELETE FROM reports WHERE application_id = $1::uuid AND user_id = $2::uuid`,
      [applicationId, userId]
    )

    await this.#tenantQuery(
      userId,
      `INSERT INTO reports (user_id, application_id, content_md, blocks_json, origin, model)
       VALUES ($1::uuid, $2::uuid, $3, $4::jsonb, $5, $6)
       RETURNING id`,
      [userId, applicationId, evaluation.contentMd, JSON.stringify(evaluation.blocks), origin, model]
    )

    // 3. UPSERT usage — increment evaluations_count for current month
    if (countUsage) {
      await this.#tenantQuery(
        userId,
        `INSERT INTO usage (user_id, month, evaluations_count, pdfs_count)
         VALUES ($1::uuid, $2, 1, 0)
         ON CONFLICT (user_id, month)
         DO UPDATE SET evaluations_count = usage.evaluations_count + 1`,
        [userId, currentMonth]
      )
    }

    // 4. UPDATE jobs.status to 'evaluated'
    await this.#tenantQuery(
      userId,
      `UPDATE jobs SET status = 'evaluated' WHERE id = $1::uuid AND user_id = $2::uuid`,
      [jobId, userId]
    )
  }
}
