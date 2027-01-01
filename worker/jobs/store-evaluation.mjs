import { tenantQuery } from '../lib/db.mjs'
import { PgEvaluationRepository } from '../adapters/PgEvaluationRepository.mjs'
import { StoreEvaluation } from '../application/StoreEvaluation.mjs'

/**
 * Handle a "store-evaluation" pg-boss job: an evaluation written by the
 * user's own model, enqueued by the API's MCP tool save_evaluation.
 *
 * Payload: { user_id, job_id, content_md, score, model? }
 *
 * A thin wiring shim, like handleEvaluateJob: no model is called here. All
 * writes go through the RLS-scoped tenantQuery as `user_id`, so a payload
 * naming another user's job stores nothing.
 *
 * @param {object} job - pg-boss job object
 * @param {object} job.data - Job payload
 */
export async function handleStoreEvaluation(job) {
  const { user_id, job_id, content_md, score, model } = job.data

  const repository = new PgEvaluationRepository({ tenantQuery })
  const useCase = new StoreEvaluation({ repository })

  await useCase.run({ userId: user_id, jobId: job_id, contentMd: content_md, score, model })
}
