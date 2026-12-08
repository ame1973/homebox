import { beforeEach, describe, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const reply = (data: unknown, etag?: string, status = 200) => Response.json(data, { status, headers: etag === undefined ? {} : { ETag: etag } })
const request = () => fetchMock.mock.lastCall?.[0] as Request
const first = { unit_id: '\0unit', item_id: 'item/a', item_name: 'Private item', item_status: 'active', unit_status: 'stored',
  location_id: 'place\0id', asset_code_match: false, serial_number_match: true } as const
const second = { ...first, unit_id: 'unit-2', item_status: 'archived', unit_status: 'disposed', location_id: null } as const

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

describe('exact Unit identifier discovery', () => {
  it('sends one bodyless exact same-origin read and retains shared, dual and disposed matches', async () => {
    const api = await import('./unit-identifiers')
    const result = { data: [first, { ...second, asset_code_match: true }], next_cursor: null }
    fetchMock.mockResolvedValueOnce(reply(result))
    const value = '  \0Serial é +001  '
    expect(await api.fetchUnitIdentifierPage({ value }, signal())).toEqual(result)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const sent = request(), url = new URL(sent.url)
    expect(url.pathname).toBe('/api/v1/search/unit-identifiers')
    expect(url.searchParams.getAll('value')).toEqual([value])
    expect(sent.method).toBe('GET'); expect(sent.cache).toBe('no-store'); expect(sent.credentials).toBe('same-origin'); expect(sent.redirect).toBe('error')
    for (const header of ['Cookie', 'Authorization', 'Origin', 'X-CSRF-Token', 'Idempotency-Key', 'If-Match', 'Content-Type']) expect(sent.headers.has(header)).toBe(false)
    expect(await sent.text()).toBe('')
  })

  it('keeps exact Unicode, controls, long values and decoded cursor bytes within the raw query budget', async () => {
    const api = await import('./unit-identifiers')
    const value = '😀'.repeat(1362), cursor = '😀'.repeat(512)
    fetchMock.mockResolvedValueOnce(reply({ data: [first], next_cursor: 'next' }))
    expect(await api.fetchUnitIdentifierPage({ value, cursor: 'opaque', limit: 1 }, signal())).toEqual({ data: [first], next_cursor: 'next' })
    expect(new URL(request().url).searchParams.get('value')).toBe(value)
    expect(new URL(request().url).search.length - 1).toBeLessThanOrEqual(16_384)
    fetchMock.mockResolvedValueOnce(reply({ data: [], next_cursor: null }))
    await api.fetchUnitIdentifierPage({ value: 'x'.repeat(10000), cursor }, signal())
    expect(new URL(request().url).searchParams.get('value')).toBe('x'.repeat(10000))
    expect(new URL(request().url).searchParams.get('cursor')).toBe(cursor)
  })

  it('rejects malformed input and over-budget encoded queries before sending', async () => {
    const api = await import('./unit-identifiers')
    for (const query of [
      {}, { value: '' }, { value: 123 }, { value: 'x'.repeat(10001) }, { value: '\uD800' }, { value: '😀'.repeat(1365) },
      { value: 'x', limit: 0 }, { value: 'x', limit: 101 }, { value: 'x', limit: 1.5 },
      { value: 'x', cursor: '' }, { value: 'x', cursor: '😀'.repeat(512) + 'x' }, { value: 'x', cursor: '\uD800' },
      { value: 'x', unknown: 'private' }, JSON.parse('{"value":"x","__proto__":{"private":true}}'),
    ]) {
      await expect(api.fetchUnitIdentifierPage(query as never, signal())).rejects.toMatchObject({ code: 'VALIDATION_ERROR' })
    }
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('rejects malformed, duplicate, misordered, overfull, falsely ETagged or incomplete responses', async () => {
    const api = await import('./unit-identifiers')
    const invalid = [
      {}, { data: [] }, { data: null, next_cursor: null }, { data: [], next_cursor: '' },
      { data: [], next_cursor: '😀'.repeat(512) + 'x' }, { data: [first], next_cursor: 'unexpected' },
      { data: [first, first], next_cursor: null }, { data: [second, first], next_cursor: null },
      { data: [{ ...first, unit_id: '' }], next_cursor: null }, { data: [{ ...first, unit_id: '😀'.repeat(129) }], next_cursor: null },
      { data: [{ ...first, item_id: '\uD800' }], next_cursor: null }, { data: [{ ...first, item_name: '' }], next_cursor: null },
      { data: [{ ...first, location_id: '' }], next_cursor: null }, { data: [{ ...first, unit_status: 'active' }], next_cursor: null },
      { data: [{ ...first, item_status: 'deleted' }], next_cursor: null }, { data: [{ ...first, asset_code_match: false, serial_number_match: false }], next_cursor: null },
      { data: [{ ...first, serial_number: 'private' }], next_cursor: null }, { data: [first], next_cursor: null, private: 'secret' },
      { data: Array.from({ length: 101 }, (_, index) => ({ ...first, unit_id: `id-${index}` })), next_cursor: null },
      JSON.parse('{"data":[],"next_cursor":null,"__proto__":{"private":true}}'),
      { data: [JSON.parse(JSON.stringify(first).replace(/}$/, ',"__proto__":{"private":true}}'))], next_cursor: null },
    ]
    for (const data of invalid) {
      fetchMock.mockResolvedValueOnce(reply(data))
      await expect(api.fetchUnitIdentifierPage({ value: '001' }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    fetchMock.mockResolvedValueOnce(reply({ data: [first], next_cursor: null }, '"1"'))
    await expect(api.fetchUnitIdentifierPage({ value: '001' }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    fetchMock.mockResolvedValueOnce(reply({ data: [first, second], next_cursor: null }))
    await expect(api.fetchUnitIdentifierPage({ value: '001', limit: 1 }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    fetchMock.mockResolvedValueOnce(reply({ data: [first], next_cursor: 'same' }))
    await expect(api.fetchUnitIdentifierPage({ value: '001', limit: 1, cursor: 'same' }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('checks SQLite UTF-8 byte order rather than JavaScript UTF-16 order', async () => {
    const api = await import('./unit-identifiers')
    const low = { ...first, unit_id: '' }, high = { ...first, unit_id: '😀' }
    fetchMock.mockResolvedValueOnce(reply({ data: [low, high], next_cursor: null }))
    expect((await api.fetchUnitIdentifierPage({ value: 'x' }, signal())).data).toEqual([low, high])
    fetchMock.mockResolvedValueOnce(reply({ data: [high, low], next_cursor: null }))
    await expect(api.fetchUnitIdentifierPage({ value: 'x' }, signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('returns safe errors without hidden retry, paging or browser persistence', async () => {
    const spies = [vi.spyOn(localStorage, 'getItem'), vi.spyOn(localStorage, 'setItem'), vi.spyOn(sessionStorage, 'getItem'),
      vi.spyOn(sessionStorage, 'setItem'), vi.spyOn(document, 'cookie', 'get'), vi.spyOn(document, 'cookie', 'set')]
    const database = vi.fn(), cache = vi.fn()
    vi.stubGlobal('indexedDB', { open: database }); vi.stubGlobal('caches', { open: cache })
    const api = await import('./unit-identifiers')
    fetchMock.mockResolvedValueOnce(reply({ error: { code: 'INVALID_CURSOR', message: 'secret', details: { file: '/private' } } }, undefined, 400))
    const failure = await api.fetchUnitIdentifierPage({ value: '001', cursor: 'stale' }, signal()).catch((error: unknown) => error)
    expect(failure).toMatchObject({ code: 'INVALID_CURSOR', status: 400 })
    expect(JSON.stringify(failure)).not.toMatch(/secret|private|details|cause/)
    fetchMock.mockRejectedValueOnce(new TypeError('private transport detail'))
    await expect(api.fetchUnitIdentifierPage({ value: '001' }, signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
    window.dispatchEvent(new Event('online'))
    expect(fetchMock).toHaveBeenCalledTimes(2)
    for (const spy of [...spies, database, cache]) expect(spy).not.toHaveBeenCalled()
  })

  it('honors caller cancellation and the eight-second deadline', async () => {
    vi.useFakeTimers()
    try {
      const api = await import('./unit-identifiers')
      fetchMock.mockImplementation((input) => new Promise((_resolve, reject) => {
        (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      }))
      const early = new AbortController(); early.abort()
      await expect(api.fetchUnitIdentifierPage({ value: '001' }, early.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
      const later = new AbortController()
      const aborted = expect(api.fetchUnitIdentifierPage({ value: '001' }, later.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
      later.abort(); await aborted
      const timed = expect(api.fetchUnitIdentifierPage({ value: '001' }, signal())).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
      await vi.advanceTimersByTimeAsync(7999); expect(request().signal.aborted).toBe(false)
      await vi.advanceTimersByTimeAsync(1); await timed
      expect(fetchMock).toHaveBeenCalledTimes(2); expect(vi.getTimerCount()).toBe(0)
    } finally { vi.useRealTimers() }
  })
})
