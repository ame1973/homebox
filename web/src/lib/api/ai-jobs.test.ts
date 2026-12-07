import { beforeEach, describe, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const instant = '2026-11-27T00:00:00.123456789Z'
const pending = { id: 'a', kind: 'ocr', status: 'pending', item_id: 'item-1', media_id: null, model_id: null,
  model_revision: null, content_sha256: null, attempts: 0, priority: 0, available_at: instant, lease_expires_at: null,
  created_at: instant, updated_at: instant, has_error_message: false } as const
const leased = { ...pending, id: 'b', kind: 'embedding', status: 'leased', item_id: null, media_id: 'image-1', model_id: 'model\0家',
  model_revision: 'rev/😀', content_sha256: 'b'.repeat(64), attempts: 7, priority: 31, lease_expires_at: instant, has_error_message: true } as const
const page = { data: [pending, leased], next_cursor: null }
const reply = (data: unknown, status = 200, headers: Record<string, string> = {}) => Response.json(data, { status, headers })
const request = () => fetchMock.mock.lastCall?.[0] as Request

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

describe('private AI job status reads', () => {
  it('performs exactly one authenticated no-store read without mutation headers', async () => {
    fetchMock.mockResolvedValue(reply(page))
    const api = await import('./ai-jobs')
    expect(await api.fetchAIJobStatusPage({}, signal())).toEqual(page)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const sent = request()
    expect(sent.url).toBe('http://localhost/api/v1/ai/jobs')
    expect(sent.method).toBe('GET'); expect(sent.cache).toBe('no-store')
    expect(sent.credentials).toBe('same-origin'); expect(sent.redirect).toBe('error')
    for (const header of ['Cookie', 'Authorization', 'Origin', 'X-CSRF-Token', 'Idempotency-Key', 'If-Match', 'Content-Type']) expect(sent.headers.has(header)).toBe(false)
    expect(await sent.text()).toBe('')
  })

  it('sends exact status, limit and byte-bounded cursor without rebasing', async () => {
    const api = await import('./ai-jobs'), cursor = '😀'.repeat(512)
    fetchMock.mockResolvedValue(reply({ data: [], next_cursor: null }))
    await api.fetchAIJobStatusPage({ status: 'retry_wait', limit: 1, cursor }, signal())
    const url = new URL(request().url)
    expect(url.pathname).toBe('/api/v1/ai/jobs')
    expect(url.searchParams.getAll('status')).toEqual(['retry_wait'])
    expect(url.searchParams.getAll('limit')).toEqual(['1']); expect(url.searchParams.getAll('cursor')).toEqual([cursor])
    expect(url.search.length - 1).toBeLessThanOrEqual(16_384)
  })

  it('preserves nullable metadata, historic errors and mismatched digest claims without treating them as proof', async () => {
    const api = await import('./ai-jobs')
    for (const value of [pending, leased, { ...pending, id: 'c', status: 'completed', has_error_message: true },
      { ...pending, id: 'd', priority: -Number.MAX_SAFE_INTEGER }]) {
      const result = { data: [value], next_cursor: null }
      fetchMock.mockResolvedValueOnce(reply(result))
      expect(await api.fetchAIJobStatusPage({}, signal())).toEqual(result)
    }
  })

  it('rejects invalid queries, original prototype keys and malformed Unicode before dispatch', async () => {
    const api = await import('./ai-jobs')
    const prototypeQuery = JSON.parse('{"__proto__":{"private":true}}') as unknown
    for (const query of [
      prototypeQuery, { status: '' }, { status: 'Pending' }, { status: 'unknown' }, { cursor: '' },
      { cursor: '😀'.repeat(513) }, { cursor: '\ud800' }, { limit: 0 }, { limit: 101 }, { limit: 1.5 }, { extra: 'unexpected' },
    ]) await expect(api.fetchAIJobStatusPage(query as never, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('withholds malformed, private, contradictory or non-live response pages', async () => {
    const api = await import('./ai-jobs')
    const prototypeRow = JSON.parse(JSON.stringify(pending).replace(/}$/, ',"__proto__":{"private":true}}')) as unknown
    const invalid = [
      prototypeRow, { ...pending, id: '' }, { ...pending, id: '😀'.repeat(129) }, { ...pending, id: '\ud800' },
      { ...pending, kind: 'unknown' }, { ...pending, status: 'unknown' }, { ...pending, item_id: null },
      { ...pending, model_id: '' }, { ...pending, model_revision: '😀'.repeat(129) }, { ...pending, content_sha256: 'A'.repeat(64) },
      { ...pending, attempts: -1 }, { ...pending, attempts: Number.MAX_SAFE_INTEGER + 1 }, { ...pending, priority: -Number.MAX_SAFE_INTEGER - 1 },
      { ...pending, priority: 1.5 }, { ...pending, available_at: '2026' }, { ...pending, created_at: '0000-01-01T00:00:00Z' },
      { ...pending, updated_at: '2026-02-30T00:00:00Z' }, { ...pending, lease_expires_at: '2026' }, { ...pending, has_error_message: null },
      { ...pending, revision: 1 }, { ...pending, error_message: 'secret' }, { ...pending, lease_owner: 'secret' }, { ...pending, extra: true },
    ]
    for (const value of invalid) {
      fetchMock.mockResolvedValueOnce(reply({ data: [value], next_cursor: null }))
      await expect(api.fetchAIJobStatusPage({}, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    const prototypePage = JSON.parse(JSON.stringify({ data: [pending], next_cursor: null }).replace(/}$/, ',"__proto__":{"private":true}}')) as unknown
    for (const response of [
      reply(prototypePage), reply({ data: [pending] }), reply({ data: [pending, pending], next_cursor: null }),
      reply({ data: [leased, pending], next_cursor: null }), reply({ data: [pending], next_cursor: 'next' }),
      reply({ data: [pending], next_cursor: null }, 200, { ETag: '"7"' }), reply({ data: [leased], next_cursor: null }),
    ]) {
      fetchMock.mockResolvedValueOnce(response)
      await expect(api.fetchAIJobStatusPage({ status: 'pending', limit: 2 }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    fetchMock.mockResolvedValueOnce(reply({ data: [pending], next_cursor: 'same-cursor' }))
    await expect(api.fetchAIJobStatusPage({ cursor: 'same-cursor', limit: 1 }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('validates SQLite binary ID order instead of JavaScript UTF-16 ordering', async () => {
    const api = await import('./ai-jobs')
    const ids = ['\0'.repeat(128), 'a', 'a\0', 'a\0家', '', '😀'.repeat(128), '\u{10ffff}']
    const values = ids.map((id) => ({ ...pending, id }))
    fetchMock.mockResolvedValueOnce(reply({ data: values, next_cursor: null }))
    expect((await api.fetchAIJobStatusPage({}, signal())).data.map((value) => value.id)).toEqual(ids)
    for (const pair of [[values[5], values[4]], [values[2], values[1]]]) {
      fetchMock.mockResolvedValueOnce(reply({ data: pair, next_cursor: null }))
      await expect(api.fetchAIJobStatusPage({}, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
  })

  it('does not retry failures, retain server messages, or replay after reconnect', async () => {
    const api = await import('./ai-jobs')
    fetchMock.mockRejectedValueOnce(new TypeError('private transport data'))
    await expect(api.fetchAIJobStatusPage({}, signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
    window.dispatchEvent(new Event('online'))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    fetchMock.mockResolvedValueOnce(reply({ error: { code: 'INVALID_QUERY', message: 'private job error', details: { secret: 'token' }, request_id: 'safe-id' } }, 400))
    const error = await api.fetchAIJobStatusPage({}, signal()).catch((value: unknown) => value)
    expect(error).toMatchObject({ code: 'INVALID_QUERY', status: 400, requestId: 'safe-id' })
    expect(JSON.stringify(error)).not.toContain('private job error'); expect(JSON.stringify(error)).not.toContain('token')
  })

  it('honors cancellation and deadlines without storing private data', async () => {
    const api = await import('./ai-jobs'), early = new AbortController()
    early.abort()
    await expect(api.fetchAIJobStatusPage({}, early.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
    expect(fetchMock).not.toHaveBeenCalled()
    const spies = [vi.spyOn(localStorage, 'setItem'), vi.spyOn(sessionStorage, 'setItem'), vi.spyOn(document, 'cookie', 'set')]
    const database = vi.fn(), cache = vi.fn()
    vi.stubGlobal('indexedDB', { open: database }); vi.stubGlobal('caches', { open: cache })
    fetchMock.mockResolvedValueOnce(reply(page))
    await api.fetchAIJobStatusPage({}, signal())
    for (const spy of [...spies, database, cache]) expect(spy).not.toHaveBeenCalled()
    fetchMock.mockImplementationOnce((input) => new Promise((_resolve, reject) => {
      (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
    }))
    const later = new AbortController()
    const canceled = expect(api.fetchAIJobStatusPage({}, later.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
    later.abort(); await canceled
    vi.useFakeTimers()
    try {
      fetchMock.mockImplementationOnce((input) => new Promise((_resolve, reject) => {
        (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      }))
      const result = expect(api.fetchAIJobStatusPage({}, signal())).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
      await vi.advanceTimersByTimeAsync(7999); expect(request().signal.aborted).toBe(false)
      await vi.advanceTimersByTimeAsync(1); await result
      expect(vi.getTimerCount()).toBe(0)
    } finally { vi.useRealTimers() }
  })
})
