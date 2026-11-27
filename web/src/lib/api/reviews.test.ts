import { beforeEach, describe, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const pending = { id: 'review-1', revision: 7, item_id: 'item-1', field_key: 'keyword', raw_value: 'PrivatePendingOCR',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const reviewedAt = '2026-11-27T00:00:00.123456789Z'
const accepted = { ...pending, state: 'accepted', effective_value: pending.raw_value, reviewed_at: reviewedAt } as const
const corrected = { ...pending, state: 'corrected', corrected_value: 'Reviewed correction', effective_value: 'Reviewed correction', reviewed_at: reviewedAt } as const
const rejected = { ...pending, state: 'rejected', reviewed_at: reviewedAt } as const
const page = { data: [pending], next_cursor: null }
const reply = (data: unknown, status = 200, headers: Record<string, string> = {}) => Response.json(data, { status, headers })
const request = () => fetchMock.mock.lastCall?.[0] as Request

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

describe('private review source reads', () => {
  it('performs exactly one authenticated no-store read without write headers', async () => {
    fetchMock.mockResolvedValue(reply(page))
    const api = await import('./reviews')
    expect(await api.fetchReviewPage({}, signal())).toEqual(page)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const sent = request()
    expect(sent.url).toBe('http://localhost/api/v1/ai/reviews')
    expect(sent.method).toBe('GET'); expect(sent.cache).toBe('no-store')
    expect(sent.credentials).toBe('same-origin'); expect(sent.redirect).toBe('error')
    for (const header of ['Cookie', 'Authorization', 'Origin', 'X-CSRF-Token', 'Idempotency-Key', 'If-Match', 'Content-Type']) expect(sent.headers.has(header)).toBe(false)
    expect(await sent.text()).toBe('')
  })

  it('encodes exact retained Item identity, state, size and cursor without rebasing', async () => {
    const api = await import('./reviews'), itemID = 'legacy/家\0 +?#', cursor = '😀'.repeat(512)
    fetchMock.mockResolvedValue(reply({ data: [], next_cursor: null }))
    await api.fetchReviewPage({ item_id: itemID, state: 'corrected', limit: 1, cursor }, signal())
    const url = new URL(request().url)
    expect(url.pathname).toBe('/api/v1/ai/reviews')
    expect(url.searchParams.getAll('item_id')).toEqual([itemID]); expect(url.searchParams.getAll('state')).toEqual(['corrected'])
    expect(url.searchParams.getAll('limit')).toEqual(['1']); expect(url.searchParams.getAll('cursor')).toEqual([cursor])
    expect(url.search.length - 1).toBeLessThanOrEqual(16_384)
  })

  it('preserves actual pending, accepted, corrected and rejected source without approving it', async () => {
    const api = await import('./reviews')
    for (const candidate of [pending, accepted, corrected, rejected]) {
      const result = { data: [candidate], next_cursor: null }
      fetchMock.mockResolvedValueOnce(reply(result))
      expect(await api.fetchReviewPage({ item_id: candidate.item_id, state: candidate.state }, signal())).toEqual(result)
    }
  })

  it('rejects invalid queries and malformed Unicode before dispatch', async () => {
    const api = await import('./reviews')
    for (const query of [
      { item_id: '' }, { item_id: '😀'.repeat(129) }, { item_id: '\ud800' }, { state: 'unknown' },
      { cursor: '' }, { cursor: '😀'.repeat(513) }, { cursor: '\ud800' }, { limit: 0 }, { limit: 101 },
      { limit: 1.5 }, { extra: 'unexpected' },
    ]) await expect(api.fetchReviewPage(query as never, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('withholds malformed or contradictory private sources and non-live page replies', async () => {
    const api = await import('./reviews')
    const prototypeField = JSON.parse(JSON.stringify(pending).replace(/}$/, ',"__proto__":{"private":"discarded"}}')) as unknown
    const invalid = [
      prototypeField,
      { ...pending, id: '' }, { ...pending, revision: 0 }, { ...pending, revision: Number.MAX_SAFE_INTEGER + 1 },
      { ...pending, raw_value: '\ud800' }, { ...pending, raw_value: '😀'.repeat(10001) }, { ...pending, field_key: '' },
      { ...pending, effective_value: pending.raw_value }, { ...pending, state: 'rejected' },
      { ...accepted, effective_value: 'other' }, { ...accepted, reviewed_at: null }, { ...accepted, reviewed_at: '2026' },
      { ...corrected, corrected_value: null }, { ...corrected, effective_value: 'other' }, { ...rejected, effective_value: 'private' },
      { ...pending, confidence: 1.01 }, { ...pending, model_id: '' }, { ...pending, extra: 'private' },
    ]
    for (const candidate of invalid) {
      fetchMock.mockResolvedValueOnce(reply({ data: [candidate], next_cursor: null }))
      await expect(api.fetchReviewPage({}, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    for (const response of [
      reply(JSON.parse(JSON.stringify({ data: [pending], next_cursor: null }).replace(/}$/, ',"__proto__":{"private":"discarded"}}'))),
      reply({ data: [pending] }), reply({ data: [pending, pending], next_cursor: null }),
      reply({ data: [pending], next_cursor: 'next' }), reply({ data: [pending], next_cursor: null }, 200, { ETag: '"7"' }),
      reply({ data: [{ ...pending, item_id: 'other' }], next_cursor: null }),
      reply({ data: [{ ...pending, state: 'rejected', reviewed_at: reviewedAt }], next_cursor: null }),
    ]) {
      fetchMock.mockResolvedValueOnce(response)
      await expect(api.fetchReviewPage({ item_id: pending.item_id, state: 'needs_review', limit: 2 }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    fetchMock.mockResolvedValueOnce(reply({ data: [pending], next_cursor: 'same-cursor' }))
    await expect(api.fetchReviewPage({ cursor: 'same-cursor', limit: 1 }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('does not retry failures, leak server text, or replay after reconnect', async () => {
    const api = await import('./reviews')
    fetchMock.mockRejectedValueOnce(new TypeError('private transport data'))
    await expect(api.fetchReviewPage({}, signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
    window.dispatchEvent(new Event('online'))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    fetchMock.mockResolvedValueOnce(reply({ error: { code: 'INVALID_REVIEW_URL', message: 'private OCR', details: { secret: 'token' }, request_id: 'safe-id' } }, 400))
    const error = await api.fetchReviewPage({}, signal()).catch((value: unknown) => value)
    expect(error).toMatchObject({ code: 'INVALID_REVIEW_URL', status: 400, requestId: 'safe-id' })
    expect(JSON.stringify(error)).not.toContain('private OCR'); expect(JSON.stringify(error)).not.toContain('token')
  })

  it('honors cancellation and deadlines without retaining local data', async () => {
    const api = await import('./reviews'), early = new AbortController()
    early.abort()
    await expect(api.fetchReviewPage({}, early.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
    expect(fetchMock).not.toHaveBeenCalled()
    const spies = [vi.spyOn(localStorage, 'setItem'), vi.spyOn(sessionStorage, 'setItem'), vi.spyOn(document, 'cookie', 'set')]
    const database = vi.fn(), cache = vi.fn()
    vi.stubGlobal('indexedDB', { open: database }); vi.stubGlobal('caches', { open: cache })
    fetchMock.mockResolvedValueOnce(reply(page))
    await api.fetchReviewPage({}, signal())
    for (const spy of [...spies, database, cache]) expect(spy).not.toHaveBeenCalled()
    fetchMock.mockImplementationOnce((input) => new Promise((_resolve, reject) => {
      (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
    }))
    const later = new AbortController()
    const canceled = expect(api.fetchReviewPage({}, later.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
    later.abort(); await canceled
    vi.useFakeTimers()
    try {
      fetchMock.mockImplementationOnce((input) => new Promise((_resolve, reject) => {
        (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      }))
      const result = expect(api.fetchReviewPage({}, signal())).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
      await vi.advanceTimersByTimeAsync(7999); expect(request().signal.aborted).toBe(false)
      await vi.advanceTimersByTimeAsync(1); await result
      expect(vi.getTimerCount()).toBe(0)
    } finally { vi.useRealTimers() }
  })
})
