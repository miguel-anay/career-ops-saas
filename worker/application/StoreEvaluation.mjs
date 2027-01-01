// StoreEvaluation — application use case that stores an evaluation written
// by the user's own model and handed over through the MCP tool
// save_evaluation (openspec/changes/mcp-server, design D6).
//
// It is EvaluateJob without the evaluator: the text arrives already written.
// It goes through the same parser and the same repository, so a client
// evaluation is stored exactly like a server one, with three differences:
//   - the overall score is the one the client declared, not the one read
//     from the text, and it is kept even when the text cannot be split into
//     blocks;
//   - the report records origin 'client' and the model name, if reported;
//   - the user's monthly evaluations are not incremented: the server's model
//     did no work.

import { EvaluationParser } from '../domain/EvaluationParser.mjs'
import { Score } from '../domain/Score.mjs'

const MAX_MODEL_NAME_LENGTH = 100

export class StoreEvaluation {
  #repository

  /**
   * @param {object} deps
   * @param {import('../adapters/_ports.js').EvaluationRepository} deps.repository
   */
  constructor({ repository }) {
    this.#repository = repository
  }

  /**
   * @param {object} params
   * @param {string} params.userId
   * @param {string} params.jobId
   * @param {string} params.contentMd - the evaluation text
   * @param {number} params.score - overall score declared by the client, 0 to 5
   * @param {string} [params.model] - model name reported by the client
   * @returns {Promise<void>}
   * @throws {TypeError | RangeError} when the score or the text is not
   *   storable. The API validates both before enqueueing; this is the
   *   worker not trusting its queue.
   */
  async run({ userId, jobId, contentMd, score, model }) {
    if (typeof contentMd !== 'string' || !contentMd.trim()) {
      throw new TypeError('store-evaluation requires a non-empty content_md')
    }
    if (score === null) {
      throw new TypeError('store-evaluation requires a score')
    }
    const declared = Score.of(score).value

    const evaluation = EvaluationParser.parse(contentMd).withScore(declared)
    const modelName =
      typeof model === 'string' && model.trim() ? model.trim().slice(0, MAX_MODEL_NAME_LENGTH) : null

    await this.#repository.save(userId, jobId, evaluation, {
      origin: 'client',
      model: modelName,
      countUsage: false,
    })
  }
}
