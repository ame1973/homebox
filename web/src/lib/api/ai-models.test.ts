import { beforeEach, describe, expect, it, vi } from 'vitest'

const fetchMock = vi.fn<typeof fetch>()
const signal = () => new AbortController().signal
const first = { model_key: 'a', model_id: 'model-1', model_revision: 'rev-1', preprocess_version: 'prep-1',
  dimension: 1, sha256: 'a'.repeat(64), active: true } as const
const second = { model_key: 'model/家\0😀', model_id: 'model\0家', model_revision: 'rev/😀', preprocess_version: 'prep\0家',
  dimension: 512, sha256: 'b'.repeat(64), active: true } as const
const third = { model_key: '😀'.repeat(256), model_id: 'model-3', model_revision: 'rev-3', preprocess_version: 'prep-3',
  dimension: 4096, sha256: 'c'.repeat(64), active: false } as const
const registry = { data: [first, second, third] }
const reply = (data: unknown, status = 200, headers: Record<string, string> = {}) => Response.json(data, { status, headers })
const request = () => fetchMock.mock.lastCall?.[0] as Request

beforeEach(() => { vi.resetModules(); fetchMock.mockReset(); vi.stubGlobal('fetch', fetchMock) })

describe('private model registry source reads', () => {
  it('performs exactly one authenticated bodyless no-store read without write headers', async () => {
    fetchMock.mockResolvedValue(reply(registry))
    const api = await import('./ai-models')
    expect(await api.fetchAIModelRegistry(signal())).toEqual(registry)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const sent = request()
    expect(sent.url).toBe('http://localhost/api/v1/ai/models')
    expect(sent.method).toBe('GET'); expect(sent.cache).toBe('no-store')
    expect(sent.credentials).toBe('same-origin'); expect(sent.redirect).toBe('error')
    for (const header of ['Cookie', 'Authorization', 'Origin', 'X-CSRF-Token', 'Idempotency-Key', 'If-Match', 'Content-Type']) expect(sent.headers.has(header)).toBe(false)
    expect(await sent.text()).toBe('')
  })

  it('preserves empty, active and inactive registry claims without claiming a manifest', async () => {
    const api = await import('./ai-models')
    for (const value of [{ data: [] }, registry, { data: [{ ...first, active: false }] }]) {
      fetchMock.mockResolvedValueOnce(reply(value))
      expect(await api.fetchAIModelRegistry(signal())).toEqual(value)
    }
  })

  it('accepts exactly 500 distinct source claims, not a silently truncated prefix', async () => {
    const api = await import('./ai-models')
    const data = Array.from({ length: 500 }, (_, index) => ({ ...first, model_key: `model-${String(index).padStart(3, '0')}` }))
    fetchMock.mockResolvedValueOnce(reply({ data }))
    expect((await api.fetchAIModelRegistry(signal())).data).toEqual(data)
    fetchMock.mockResolvedValueOnce(reply({ data: [...data, { ...first, model_key: 'model-500' }] }))
    await expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('withholds invalid or invented source fields and original prototype-like keys', async () => {
    const api = await import('./ai-models')
    const prototypeRow = JSON.parse(JSON.stringify(first).replace(/}$/, ',"__proto__":{"private":true}}')) as unknown
    const { model_id: _removed, ...missing } = first
    const invalid = [
      prototypeRow, missing, { ...first, model_key: '' }, { ...first, model_key: '😀'.repeat(257) }, { ...first, model_key: '\ud800' },
      { ...first, model_id: '' }, { ...first, model_id: '家'.repeat(129) }, { ...first, model_revision: '' },
      { ...first, preprocess_version: '\ud800' }, { ...first, dimension: 0 }, { ...first, dimension: 4097 },
      { ...first, dimension: 1.5 }, { ...first, sha256: 'A'.repeat(64) }, { ...first, sha256: 'a'.repeat(63) },
      { ...first, active: null }, { ...first, revision: 1 }, { ...first, manifest_version: 1 },
      { ...first, assets: [] }, { ...first, normalization: 'l2' }, { ...first, verified: true }, { ...first, path: '/private' },
    ]
    for (const value of invalid) {
      fetchMock.mockResolvedValueOnce(reply({ data: [value] }))
      await expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    const prototypeRegistry = JSON.parse(JSON.stringify({ data: [first] }).replace(/}$/, ',"__proto__":{"private":true}}')) as unknown
    for (const value of [prototypeRegistry, null, {}, { data: null }, { data: [first], next_cursor: null }, { data: [first], manifest_version: 1 }]) {
      fetchMock.mockResolvedValueOnce(reply(value))
      await expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
    fetchMock.mockResolvedValueOnce(reply(registry, 200, { ETag: '"1"' }))
    await expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
  })

  it('requires unique exact UTF-8 byte order, including prefixes and astral keys', async () => {
    const api = await import('./ai-models')
    const keys = ['\0'.repeat(256), 'a', 'a\0', 'a\0家', '', '😀'.repeat(256), '\u{10ffff}']
    const data = keys.map((model_key) => ({ ...first, model_key }))
    fetchMock.mockResolvedValueOnce(reply({ data }))
    expect((await api.fetchAIModelRegistry(signal())).data.map((value) => value.model_key)).toEqual(keys)
    for (const invalid of [[data[5], data[4]], [data[2], data[1]], [first, { ...first, model_id: 'other' }]]) {
      fetchMock.mockResolvedValueOnce(reply({ data: invalid }))
      await expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'INVALID_RESPONSE' })
    }
  })

  it('does not retry failures, leak server messages or replay on reconnect', async () => {
    const api = await import('./ai-models')
    fetchMock.mockRejectedValueOnce(new TypeError('private transport data'))
    await expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'NETWORK_ERROR' })
    window.dispatchEvent(new Event('online'))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    fetchMock.mockResolvedValueOnce(reply({ error: { code: 'SERVICE_UNAVAILABLE', message: 'private model path', details: { secret: 'token' }, request_id: 'safe-id' } }, 503))
    const error = await api.fetchAIModelRegistry(signal()).catch((value: unknown) => value)
    expect(error).toMatchObject({ code: 'SERVICE_UNAVAILABLE', status: 503, requestId: 'safe-id' })
    expect(JSON.stringify(error)).not.toContain('private model path'); expect(JSON.stringify(error)).not.toContain('token')
  })

  it('honors cancellation and deadlines without persisting model claims', async () => {
    const api = await import('./ai-models'), early = new AbortController()
    early.abort()
    await expect(api.fetchAIModelRegistry(early.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
    expect(fetchMock).not.toHaveBeenCalled()
    const spies = [vi.spyOn(localStorage, 'setItem'), vi.spyOn(sessionStorage, 'setItem'), vi.spyOn(document, 'cookie', 'set')]
    const database = vi.fn(), cache = vi.fn()
    vi.stubGlobal('indexedDB', { open: database }); vi.stubGlobal('caches', { open: cache })
    fetchMock.mockResolvedValueOnce(reply(registry))
    await api.fetchAIModelRegistry(signal())
    for (const spy of [...spies, database, cache]) expect(spy).not.toHaveBeenCalled()
    fetchMock.mockImplementationOnce((input) => new Promise((_resolve, reject) => {
      (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
    }))
    const later = new AbortController()
    const canceled = expect(api.fetchAIModelRegistry(later.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
    later.abort(); await canceled
    vi.useFakeTimers()
    try {
      fetchMock.mockImplementationOnce((input) => new Promise((_resolve, reject) => {
        (input as Request).signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
      }))
      const result = expect(api.fetchAIModelRegistry(signal())).rejects.toMatchObject({ code: 'REQUEST_TIMEOUT' })
      await vi.advanceTimersByTimeAsync(7999); expect(request().signal.aborted).toBe(false)
      await vi.advanceTimersByTimeAsync(1); await result
      expect(vi.getTimerCount()).toBe(0)
    } finally { vi.useRealTimers() }
  })
})
