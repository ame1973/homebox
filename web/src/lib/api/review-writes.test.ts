import { beforeEach, describe, expect, it, vi } from 'vitest'
import { version } from '../../../package.json'

const fetchMock = vi.fn<typeof fetch>()
const source = { id: 'review-1', revision: 7, item_id: 'item-1', field_key: 'keyword', raw_value: 'PrivateCandidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const item = { id: 'item-1', revision: 3, name: 'Manual Item', brand: null, model: null, category_id: null, description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const instant = '2026-11-27T00:00:00Z'
const accepted = { ...source, revision: 8, state: 'accepted', effective_value: source.raw_value, reviewed_at: instant } as const
const corrected = { ...source, revision: 8, state: 'corrected', corrected_value: 'Reviewed 家\0', effective_value: 'Reviewed 家\0', reviewed_at: instant } as const
const rejected = { ...source, revision: 8, state: 'rejected', reviewed_at: instant } as const
const context = () => ({ review: source, item, csrfToken: 'a'.repeat(43), idempotencyKey: 'explicit-review-key', signal: new AbortController().signal })
const reply = (data: unknown, etag = '"8"', status = 200) => Response.json(data, { status, headers: { ETag: etag } })
const sent = () => fetchMock.mock.lastCall?.[0] as Request

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

describe('explicit review decision transport', () => {
  it('exposes the same writable-field policy used by decision validation', async () => {
    const api = await import('./reviews')
    for (const field of ['keyword', 'specification', 'title', 'brand', 'model']) {
      expect(api.reviewWritableField.safeParse(field).success).toBe(true)
      expect(api.reviewRejectableField.safeParse(field).success).toBe(true)
    }
    for (const field of ['category', 'tag']) {
      expect(api.reviewWritableField.safeParse(field).success).toBe(false)
      expect(api.reviewRejectableField.safeParse(field).success).toBe(true)
    }
    for (const field of ['', '__proto__', 'toString', 'unknown']) {
      expect(api.reviewWritableField.safeParse(field).success).toBe(false)
      expect(api.reviewRejectableField.safeParse(field).success).toBe(false)
    }
  })
  it.each([
    [{ action: 'accept' } as const, accepted],
    [{ action: 'correct', corrected_value: 'Reviewed 家\0' } as const, corrected],
    [{ action: 'reject' } as const, rejected],
  ])('sends the original candidate and Item proofs for %s', async (decision, response) => {
    const api = await import('./reviews')
    fetchMock.mockResolvedValueOnce(reply(response))
    expect(await api.submitReviewDecision(decision, context())).toEqual(response)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(sent().url).toBe('http://localhost/api/v1/ai/reviews/review-1')
    expect(sent().method).toBe('PATCH'); expect(sent().cache).toBe('no-store')
    expect(sent().credentials).toBe('same-origin'); expect(sent().redirect).toBe('error')
    expect(sent().headers.get('If-Match')).toBe('"7"')
    expect(sent().headers.get('Idempotency-Key')).toBe('explicit-review-key')
    expect(sent().headers.get('X-CSRF-Token')).toBe('a'.repeat(43))
    expect(sent().headers.get('X-HomeBox-Client-Version')).toBe(version)
    expect(await sent().json()).toEqual({ ...decision, item_revision: 3 })
  })

  it.each(['title', 'brand', 'model'] as const)('sends the original proofs for an explicit %s decision', async (field) => {
    const api = await import('./reviews')
    const original = { ...context(), review: { ...source, field_key: field } }
    const response = { ...accepted, field_key: field }
    fetchMock.mockResolvedValueOnce(reply(response))
    expect(await api.submitReviewDecision({ action: 'accept' }, original)).toEqual(response)
    expect(await sent().json()).toEqual({ action: 'accept', item_revision: item.revision })
    expect(sent().headers.get('If-Match')).toBe('"7"')
  })

  it.each(['category', 'tag'] as const)('permits %s rejection but requires a target for application', async (field) => {
    const api = await import('./reviews')
    const original = { ...context(), review: { ...source, field_key: field, corrected_value: 'Private prior correction' } }
    await expect(api.submitReviewDecision({ action: 'accept' }, original)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    await expect(api.submitReviewDecision({ action: 'correct', corrected_value: 'other' }, original)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    expect(fetchMock).not.toHaveBeenCalled()
    const response = { ...original.review, revision: 8, state: 'rejected', reviewed_at: instant }
    fetchMock.mockResolvedValueOnce(reply(response))
    expect(await api.submitReviewDecision({ action: 'reject' }, original)).toEqual(response)
    expect(sent().headers.get('If-Match')).toBe('"7"')
    expect(sent().headers.get('Idempotency-Key')).toBe(original.idempotencyKey)
    expect(await sent().json()).toEqual({ action: 'reject', item_revision: item.revision })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('sends a complete explicit category path for acceptance and correction', async () => {
    const api = await import('./reviews')
    const categoryPath = [{ id: 'leaf/家', name: 'Selected', revision: 8 }, { id: 'root', name: 'Root', revision: 3 }] as const
    const original = { ...context(), review: { ...source, field_key: 'category' } }
    const applied = { ...accepted, field_key: 'category' }
    fetchMock.mockResolvedValueOnce(reply(applied))
    expect(await api.submitReviewDecision({ action: 'accept', category_path: categoryPath }, original)).toEqual(applied)
    expect(await sent().json()).toEqual({ action: 'accept', item_revision: item.revision, category_path: categoryPath })
    expect(sent().headers.get('If-Match')).toBe('"7"')
    const response = { ...original.review, revision: 8, state: 'corrected', corrected_value: 'Selected', effective_value: 'Selected', reviewed_at: instant }
    fetchMock.mockResolvedValueOnce(reply(response))
    expect(await api.submitReviewDecision({ action: 'correct', corrected_value: 'Selected', category_path: categoryPath }, original)).toEqual(response)
    expect(await sent().json()).toEqual({ action: 'correct', corrected_value: 'Selected', item_revision: item.revision, category_path: categoryPath })
  })

  it('rejects malformed or mismatched category target proofs before dispatch', async () => {
    const api = await import('./reviews')
    const original = { ...context(), review: { ...source, field_key: 'category' } }
    const category = { id: 'selected', name: 'Selected', revision: 8 }
    for (const decision of [
      { action: 'accept', category_path: [] }, { action: 'accept', category_path: [null] }, { action: 'accept', category_path: [4] },
      { action: 'accept', category_path: [category, category] },
      { action: 'accept', category_path: [{ ...category, id: '' }] }, { action: 'accept', category_path: [{ ...category, name: '\ud800' }] },
      { action: 'accept', category_path: [{ ...category, revision: 0 }] }, { action: 'accept', category_path: [{ ...category, extra: true }] },
      { action: 'accept', category_path: [JSON.parse('{"id":"selected","name":"Selected","revision":8,"__proto__":{"hidden":true}}')] },
      { action: 'correct', corrected_value: 'Different', category_path: [category] }, { action: 'reject', category_path: [category] },
      { action: 'accept', category_path: Array.from({ length: 1025 }, (_, index) => ({ ...category, id: String(index) })) },
      { action: 'accept', category_path: Array.from({ length: 200 }, (_, index) => ({ ...category, id: String(index), name: '😀'.repeat(200) })) },
    ]) await expect(api.submitReviewDecision(decision as never, original)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    await expect(api.submitReviewDecision({ action: 'accept', category_path: [category] }, context())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    await expect(api.submitReviewDecision({ action: 'accept', category_path: [category] }, { ...original, review: { ...original.review, field_key: 'tag' } })).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('preserves omitted optional target fields as absent on the wire', async () => {
    const api = await import('./reviews')
    fetchMock.mockResolvedValueOnce(reply(accepted))
    expect(await api.submitReviewDecision({ action: 'accept', category_path: undefined }, context())).toEqual(accepted)
    expect(await sent().json()).toEqual({ action: 'accept', item_revision: item.revision })
    const original = { ...context(), review: { ...source, field_key: 'category' } }
    const response = { ...accepted, field_key: 'category' }
    const path = [{ id: 'leaf', name: 'Selected', revision: 1 }] as const
    fetchMock.mockResolvedValueOnce(reply(response))
    expect(await api.submitReviewDecision({ action: 'accept', category_path: path, tag_target: undefined }, original)).toEqual(response)
    expect(await sent().json()).toEqual({ action: 'accept', item_revision: item.revision, category_path: path })
  })

  it('sends an explicit Tag target for acceptance and correction', async () => {
    const api = await import('./reviews')
    const target = { id: 'tag/家\0', name: 'Selected', revision: 8 } as const
    const original = { ...context(), review: { ...source, field_key: 'tag' } }
    const applied = { ...accepted, field_key: 'tag' }
    fetchMock.mockResolvedValueOnce(reply(applied))
    expect(await api.submitReviewDecision({ action: 'accept', tag_target: target }, original)).toEqual(applied)
    expect(await sent().json()).toEqual({ action: 'accept', item_revision: item.revision, tag_target: target })
    expect(sent().headers.get('If-Match')).toBe('"7"')
    const response = { ...original.review, revision: 8, state: 'corrected', corrected_value: 'Selected', effective_value: 'Selected', reviewed_at: instant }
    fetchMock.mockResolvedValueOnce(reply(response))
    expect(await api.submitReviewDecision({ action: 'correct', corrected_value: 'Selected', tag_target: target }, original)).toEqual(response)
    expect(await sent().json()).toEqual({ action: 'correct', corrected_value: 'Selected', item_revision: item.revision, tag_target: target })
  })

  it('rejects malformed, mismatched or cross-field Tag targets before dispatch', async () => {
    const api = await import('./reviews')
    const original = { ...context(), review: { ...source, field_key: 'tag' } }
    const target = { id: 'selected', name: 'Selected', revision: 8 }
    for (const decision of [
      { action: 'accept', tag_target: null }, { action: 'accept', tag_target: [] }, { action: 'accept', tag_target: { ...target, id: '' } },
      { action: 'accept', tag_target: { ...target, name: '\ud800' } }, { action: 'accept', tag_target: { ...target, revision: 0 } },
      { action: 'accept', tag_target: { ...target, extra: true } },
      { action: 'accept', tag_target: JSON.parse('{"id":"selected","name":"Selected","revision":8,"__proto__":{"hidden":true}}') },
      { action: 'correct', corrected_value: 'Different', tag_target: target }, { action: 'reject', tag_target: target },
      { action: 'accept', tag_target: target, category_path: [{ id: 'leaf', name: 'Category', revision: 1 }] },
    ]) await expect(api.submitReviewDecision(decision as never, original)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    await expect(api.submitReviewDecision({ action: 'accept', tag_target: target }, context())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    await expect(api.submitReviewDecision({ action: 'accept', tag_target: target }, { ...original, review: { ...original.review, field_key: 'category' } })).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('enforces Item field limits without preventing rejection of invalid suggestions', async () => {
    const api = await import('./reviews')
    for (const field of ['title', 'brand', 'model'] as const) {
      const original = { ...context(), review: { ...source, field_key: field, raw_value: '😀'.repeat(301) } }
      await expect(api.submitReviewDecision({ action: 'accept' }, original)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
      await expect(api.submitReviewDecision({ action: 'correct', corrected_value: '😀'.repeat(301) }, original)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
      const response = { ...original.review, revision: 8, state: 'rejected', reviewed_at: instant }
      fetchMock.mockResolvedValueOnce(reply(response))
      expect(await api.submitReviewDecision({ action: 'reject' }, original)).toEqual(response)
      const fixed = '家'.repeat(300)
      const correctedResponse = { ...original.review, revision: 8, state: 'corrected', corrected_value: fixed, effective_value: fixed, reviewed_at: instant }
      fetchMock.mockResolvedValueOnce(reply(correctedResponse))
      expect(await api.submitReviewDecision({ action: 'correct', corrected_value: fixed }, original)).toEqual(correctedResponse)
    }
    const emptyTitle = { ...context(), review: { ...source, field_key: 'title', raw_value: '' } }
    await expect(api.submitReviewDecision({ action: 'accept' }, emptyTitle)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    for (const field of ['brand', 'model'] as const) {
      const original = { ...context(), review: { ...source, field_key: field, raw_value: '' } }
      const response = { ...original.review, revision: 8, state: 'accepted', effective_value: '', reviewed_at: instant }
      fetchMock.mockResolvedValueOnce(reply(response))
      expect(await api.submitReviewDecision({ action: 'accept' }, original)).toEqual(response)
    }
  })

  it('rejects invalid action, correction, original proof or owner before sending', async () => {
    const api = await import('./reviews')
    for (const decision of [{ action: 'undo' }, { action: 'correct' }, { action: 'correct', corrected_value: '' },
      { action: 'correct', corrected_value: '\ud800' }, { action: 'accept', corrected_value: 'unexpected' },
      { action: 'accept', item_revision: 3 }, { action: 'reject', corrected_value: null },
      JSON.parse('{"action":"accept","__proto__":{"corrected_value":"hidden"}}')]) {
      await expect(api.submitReviewDecision(decision as never, context())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    }
    for (const invalid of [
      { ...context(), review: { ...source, id: 'bad/id' } }, { ...context(), review: { ...source, field_key: 'category' } },
      { ...context(), review: { ...source, raw_value: '\ud800' } }, { ...context(), item: { ...item, id: 'other' } },
      { ...context(), item: { ...item, revision: 0 } }, { ...context(), expectedRevision: 7 },
    ]) await expect(api.submitReviewDecision({ action: 'accept' }, invalid as never)).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('rejects contradictory, substituted, stale or incorrectly tagged responses', async () => {
    const api = await import('./reviews')
    for (const invalid of [
      { ...accepted, id: 'other' }, { ...accepted, item_id: 'other' }, { ...accepted, revision: 7 }, { ...accepted, revision: 9 },
      { ...accepted, raw_value: 'DifferentCandidate', effective_value: 'DifferentCandidate' }, { ...accepted, field_key: 'specification' },
      { ...accepted, media_id: 'other' }, { ...accepted, source_job_id: 'job' }, { ...accepted, model_id: 'model' },
      { ...accepted, confidence: 0.5 }, { ...accepted, corrected_value: 'not in original' }, rejected,
    ]) {
      fetchMock.mockResolvedValueOnce(reply(invalid))
      await expect(api.submitReviewDecision({ action: 'accept' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    fetchMock.mockResolvedValueOnce(reply(accepted, '"7"'))
    await expect(api.submitReviewDecision({ action: 'accept' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    fetchMock.mockResolvedValueOnce(reply({ ...corrected, corrected_value: 'other', effective_value: 'other' }))
    await expect(api.submitReviewDecision({ action: 'correct', corrected_value: 'Reviewed 家\0' }, context())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('never retries or stores a decision and only reconciles on a new explicit call', async () => {
    const api = await import('./reviews'), command = { action: 'accept' } as const, original = context()
    const local = vi.spyOn(localStorage, 'setItem'), session = vi.spyOn(sessionStorage, 'setItem')
    const database = vi.fn(), cache = vi.fn()
    vi.stubGlobal('indexedDB', { open: database }); vi.stubGlobal('caches', { open: cache })
    fetchMock.mockRejectedValueOnce(new TypeError('private transport data'))
    await expect(api.submitReviewDecision(command, original)).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
    window.dispatchEvent(new Event('online'))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    fetchMock.mockResolvedValueOnce(reply(accepted))
    expect(await api.submitReviewDecision(command, original)).toEqual(accepted)
    expect(fetchMock).toHaveBeenCalledTimes(2)
    for (const spy of [local, session, database, cache]) expect(spy).not.toHaveBeenCalled()
    const firstRequest = fetchMock.mock.calls[0]?.[0] as Request
    expect(await firstRequest.text()).toBe(await sent().text())
    expect(sent().headers.get('If-Match')).toBe('"7"')
    expect(sent().headers.get('Idempotency-Key')).toBe(original.idempotencyKey)
  })
})
