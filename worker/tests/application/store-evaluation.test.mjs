import { describe, it, expect, vi } from 'vitest'
import { StoreEvaluation } from '../../application/StoreEvaluation.mjs'

const VALID_TEXT = `## Block A — Role & Company Fit
Score: 4.2/5
Strong alignment.

**Overall Score: 3.0/5**`

const CLIENT_OPTIONS = { origin: 'client', model: null, countUsage: false }

function setup() {
  const repository = { save: vi.fn().mockResolvedValue(undefined) }
  return { repository, useCase: new StoreEvaluation({ repository }) }
}

describe('StoreEvaluation.run', () => {
  it('stores the parsed text as a client evaluation that does not count as usage', async () => {
    const { repository, useCase } = setup()

    await useCase.run({ userId: 'user-1', jobId: 'job-1', contentMd: VALID_TEXT, score: 4.5, model: '  some-model-1 ' })

    expect(repository.save).toHaveBeenCalledTimes(1)
    const [userId, jobId, evaluation, options] = repository.save.mock.calls[0]
    expect(userId).toBe('user-1')
    expect(jobId).toBe('job-1')
    expect(evaluation.isParseError).toBe(false)
    expect(evaluation.contentMd).toBe(VALID_TEXT)
    expect(evaluation.blocks).toEqual([{ label: 'Role & Company Fit', content: 'Score: 4.2/5\nStrong alignment.' }])
    expect(options).toEqual({ origin: 'client', model: 'some-model-1', countUsage: false })
  })

  it('keeps the score the client declared, not the one written in the text', async () => {
    const { repository, useCase } = setup()

    await useCase.run({ userId: 'user-1', jobId: 'job-1', contentMd: VALID_TEXT, score: 4.5 })

    const [, , evaluation, options] = repository.save.mock.calls[0]
    expect(evaluation.score).toBe(4.5)
    expect(options).toEqual(CLIENT_OPTIONS)
  })

  it('stores a text it cannot split into blocks with the parse-error marker and the declared score', async () => {
    const { repository, useCase } = setup()
    const text = 'A good match, I would apply.'

    await useCase.run({ userId: 'user-1', jobId: 'job-1', contentMd: text, score: 0 })

    const [, , evaluation] = repository.save.mock.calls[0]
    expect(evaluation.isParseError).toBe(true)
    expect(evaluation.blocks).toEqual({ parse_error: true, raw: text })
    expect(evaluation.contentMd).toBe(text)
    expect(evaluation.statusNote).toBe('Evaluation completed (parse error in blocks)')
    expect(evaluation.score).toBe(0)
  })

  it.each([
    ['a blank model name', '   ', null],
    ['a model name that is not a string', 42, null],
    ['an overlong model name', 'm'.repeat(150), 'm'.repeat(100)],
  ])('normalizes %s', async (_name, model, expected) => {
    const { repository, useCase } = setup()

    await useCase.run({ userId: 'user-1', jobId: 'job-1', contentMd: VALID_TEXT, score: 3, model })

    expect(repository.save.mock.calls[0][3].model).toBe(expected)
  })

  it.each([
    ['a score above 5', { contentMd: VALID_TEXT, score: 5.1 }, RangeError],
    ['a negative score', { contentMd: VALID_TEXT, score: -1 }, RangeError],
    ['a score that is not a number', { contentMd: VALID_TEXT, score: '4' }, TypeError],
    ['a missing score', { contentMd: VALID_TEXT, score: null }, TypeError],
    ['an undefined score', { contentMd: VALID_TEXT }, TypeError],
    ['blank content', { contentMd: '  \n', score: 3 }, TypeError],
    ['content that is not a string', { contentMd: { a: 1 }, score: 3 }, TypeError],
  ])('refuses %s and stores nothing', async (_name, params, errorType) => {
    const { repository, useCase } = setup()

    await expect(useCase.run({ userId: 'user-1', jobId: 'job-1', ...params })).rejects.toThrow(errorType)

    expect(repository.save).not.toHaveBeenCalled()
  })
})
