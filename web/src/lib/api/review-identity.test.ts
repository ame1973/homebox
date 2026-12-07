import { beforeEach, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const item = { id: 'legacy/item\0', revision: 3, name: 'Actual', brand: null, model: null, category_id: null, description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review', revision: 7, item_id: item.id, field_key: 'keyword', raw_value: 'Private candidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const context = (id: string, requestSignal = signal()) => ({ review: { ...review, id }, item, csrfToken: 'A'.repeat(43), idempotencyKey: 'exact-review-original', signal: requestSignal })
const accepted = (id: string) => ({ ...review, id, revision: 8, state: 'accepted', effective_value: review.raw_value, reviewed_at: '2026-12-07T00:00:00Z' })
const reply = (value: unknown, etag = '"8"', status = 200) => Response.json(value, { status, headers: { ETag: etag } })

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

it.each(['legacy/review\0😀', '\0', '.', '..', 'back\\slash', 'literal%2F', 'name+plus', 'semi;colon', "quote'group", 'star*value', 'paren(value)',
  'space here', 'question?hash#', 'unité', '界'.repeat(128)])('sends one original decision by exact query identity %j', async (id) => {
  const api = await import('./reviews'), original = context(id)
  fetchMock.mockResolvedValueOnce(reply(accepted(id)))
  expect(await api.submitReviewDecision({ action: 'accept' }, original)).toEqual(accepted(id))
  const request = fetchMock.mock.calls[0]![0] as Request, url = new URL(request.url)
  expect(url.pathname).toBe('/api/v1/ai/reviews-by-identity'); expect([...url.searchParams.entries()]).toEqual([['id', id]])
  expect(request.method).toBe('PATCH'); expect(request.cache).toBe('no-store'); expect(request.credentials).toBe('same-origin')
  expect(request.headers.get('If-Match')).toBe('"7"'); expect(request.headers.get('Idempotency-Key')).toBe(original.idempotencyKey)
  expect(request.headers.get('X-CSRF-Token')).toBe(original.csrfToken); expect(request.headers.get('Origin')).toBe('http://localhost')
  expect(await request.json()).toEqual({ action: 'accept', item_revision: item.revision })
  expect(fetchMock).toHaveBeenCalledTimes(1)
})

it.each(['review-1', 'new', 'tree', 'id._~-'])('preserves the existing path route for unreserved identity %j', async (id) => {
  const api = await import('./reviews')
  fetchMock.mockResolvedValueOnce(reply(accepted(id)))
  await api.submitReviewDecision({ action: 'accept' }, context(id))
  const request = fetchMock.mock.calls[0]![0] as Request, url = new URL(request.url)
  expect(url.pathname).toBe(`/api/v1/ai/reviews/${id}`); expect(url.search).toBe('')
})

it.each(['', '\ud800', '😀'.repeat(129)])('rejects invalid identity %j before any request', async (id) => {
  const api = await import('./reviews')
  await expect(api.submitReviewDecision({ action: 'accept' }, context(id))).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
  expect(fetchMock).not.toHaveBeenCalled()
})

it('retains a Category target and exact original key in the query form', async () => {
  const api = await import('./reviews'), id = 'review/\0😀', original = { ...context(id), review: { ...review, id, field_key: 'category' } }
  const path = [{ id: 'leaf/\0', name: 'Selected\r\né', revision: 8 }, { id: 'root', name: 'Root', revision: 2 }] as const
  const response = { ...accepted(id), field_key: 'category', state: 'corrected', corrected_value: path[0].name, effective_value: path[0].name }
  fetchMock.mockResolvedValueOnce(reply(response))
  await api.submitReviewDecision({ action: 'correct', corrected_value: path[0].name, category_path: path }, original)
  const request = fetchMock.mock.calls[0]![0] as Request, url = new URL(request.url)
  expect(url.pathname).toBe('/api/v1/ai/reviews-by-identity'); expect(url.searchParams.get('id')).toBe(id)
  expect(await request.json()).toEqual({ action: 'correct', corrected_value: path[0].name, category_path: path, item_revision: 3 })
  expect(request.headers.get('Idempotency-Key')).toBe(original.idempotencyKey); expect(request.headers.get('If-Match')).toBe('"7"')
})

it('rejects a substituted exact identity response and never silently retries', async () => {
  const api = await import('./reviews'), id = 'bad/path'
  fetchMock.mockResolvedValueOnce(reply(accepted('other')))
  await expect(api.submitReviewDecision({ action: 'accept' }, context(id))).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  window.dispatchEvent(new Event('online'))
  expect(fetchMock).toHaveBeenCalledTimes(1)
})

it('preserves original key and body on explicit reconciliation without reconnect replay', async () => {
  const api = await import('./reviews'), id = 'bad/path', original = context(id)
  fetchMock.mockRejectedValueOnce(new TypeError('private transport detail')).mockResolvedValueOnce(reply(accepted(id)))
  await expect(api.submitReviewDecision({ action: 'accept' }, original)).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
  window.dispatchEvent(new Event('online')); expect(fetchMock).toHaveBeenCalledTimes(1)
  await api.submitReviewDecision({ action: 'accept' }, original)
  const first = fetchMock.mock.calls[0]![0] as Request, second = fetchMock.mock.calls[1]![0] as Request
  expect(first.url).toBe(second.url); expect(await first.text()).toBe(await second.text())
  expect(first.headers.get('If-Match')).toBe(second.headers.get('If-Match'))
  expect(first.headers.get('Idempotency-Key')).toBe(second.headers.get('Idempotency-Key'))
})

it('does not send after pre-cancellation and discards a late reply', async () => {
  const api = await import('./reviews'), already = new AbortController(); already.abort()
  await expect(api.submitReviewDecision({ action: 'accept' }, context('unsafe/id', already.signal))).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(fetchMock).not.toHaveBeenCalled()
  let release!: (response: Response) => void
  fetchMock.mockImplementationOnce(() => new Promise((resolve) => { release = resolve }))
  const active = new AbortController(), pending = api.submitReviewDecision({ action: 'accept' }, context('unsafe/id', active.signal))
  active.abort(); release(reply(accepted('unsafe/id')))
  await expect(pending).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
})
