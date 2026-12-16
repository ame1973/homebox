import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import * as auth from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { notifyPageSuspended } from '@/lib/session-lifecycle'
import * as model from './model'
import { useReviewInspection } from './use-review-inspection'

vi.mock('@/lib/api/auth', async (original) => ({ ...await original<typeof import('@/lib/api/auth')>(), fetchAdmin: vi.fn() }))
vi.mock('./model', async (original) => ({ ...await original<typeof import('./model')>(), readReviewContext: vi.fn() }))

const owner: auth.Admin = { id: 'owner', username: 'owner', revision: 2, must_change_password: false }
const item = { id: 'item/家\0', revision: 3, name: 'Actual Item', brand: null, model: null, category_id: null, description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review\0家', revision: 7, item_id: item.id, field_key: 'keyword', raw_value: 'Private candidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const source = { item, review }

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}

beforeEach(() => {
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
  vi.mocked(auth.fetchAdmin).mockReset().mockResolvedValue(owner)
  vi.mocked(model.readReviewContext).mockReset().mockResolvedValue(source)
})

it('rechecks the session and reads the selected exact scope before exposing a source', async () => {
  const authWait = deferred<auth.Admin>(), onLost = vi.fn()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(authWait.promise)
  const work = renderHook(() => useReviewInspection(onLost))
  let request!: Promise<void>
  act(() => { request = work.result.current.inspect(review) })
  expect(work.result.current.inspection?.phase).toBe('loading')
  expect(model.readReviewContext).not.toHaveBeenCalled()
  await act(async () => { authWait.resolve(owner); await request })
  expect(model.readReviewContext).toHaveBeenCalledExactlyOnceWith({ itemID: item.id, reviewID: review.id }, expect.any(AbortSignal))
  expect(work.result.current.inspection).toEqual({ phase: 'ready', original: review, source, changed: false })
  expect(onLost).not.toHaveBeenCalled()
  work.unmount()
})

it('copies the selected list row and identifies an independently changed candidate', async () => {
  const original = { ...review, raw_value: String(review.raw_value) }, changed = { ...review, revision: 8, raw_value: 'New candidate' }
  const authWait = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(authWait.promise)
  vi.mocked(model.readReviewContext).mockResolvedValueOnce({ item, review: changed })
  const work = renderHook(() => useReviewInspection(vi.fn()))
  let request!: Promise<void>
  act(() => { request = work.result.current.inspect(original) })
  original.raw_value = 'Mutated after selection'
  await act(async () => { authWait.resolve(owner); await request })
  expect(work.result.current.inspection).toEqual({ phase: 'ready', original: review, source: { item, review: changed }, changed: true })
  work.unmount()
})

it.each([
  { admin: { ...owner, must_change_password: true }, error: undefined, mandatory: true },
  { admin: undefined, error: new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }), mandatory: false },
  { admin: undefined, error: new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }), mandatory: true },
])('clears selected data on incomplete session before source reads', async ({ admin, error, mandatory }) => {
  if (admin) vi.mocked(auth.fetchAdmin).mockResolvedValueOnce(admin)
  else vi.mocked(auth.fetchAdmin).mockRejectedValueOnce(error)
  const onLost = vi.fn(), work = renderHook(() => useReviewInspection(onLost))
  await act(async () => { await work.result.current.inspect(review) })
  expect(work.result.current.inspection).toBeUndefined()
  expect(onLost).toHaveBeenCalledExactlyOnceWith(mandatory)
  expect(model.readReviewContext).not.toHaveBeenCalled()
  work.unmount()
})

it.each([
  { failure: new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }), mandatory: false },
  { failure: new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }), mandatory: true },
])('clears selected data if a source read loses authorization', async ({ failure, mandatory }) => {
  vi.mocked(model.readReviewContext).mockRejectedValueOnce(failure)
  const onLost = vi.fn(), work = renderHook(() => useReviewInspection(onLost))
  await act(async () => { await work.result.current.inspect(review) })
  expect(work.result.current.inspection).toBeUndefined()
  expect(onLost).toHaveBeenCalledExactlyOnceWith(mandatory)
  work.unmount()
})

it('withholds failed source, retains no raw failure and permits only explicit retry', async () => {
  vi.mocked(model.readReviewContext).mockRejectedValueOnce(new Error('private server detail')).mockResolvedValueOnce(source)
  const work = renderHook(() => useReviewInspection(vi.fn()))
  await act(async () => { await work.result.current.inspect(review) })
  expect(work.result.current.inspection).toEqual({ phase: 'error', original: review })
  expect(JSON.stringify(work.result.current.inspection)).not.toContain('private server detail')
  act(() => { window.dispatchEvent(new Event('online')) })
  expect(model.readReviewContext).toHaveBeenCalledTimes(1)
  await act(async () => { await work.result.current.inspect(review) })
  expect(work.result.current.inspection?.phase).toBe('ready')
  work.unmount()
})

it.each(['offline', 'session', 'hidden'] as const)('aborts and purges a pending source on %s', async (event) => {
  const later = deferred<model.ReviewContext>()
  vi.mocked(model.readReviewContext).mockReturnValueOnce(later.promise)
  const work = renderHook(() => useReviewInspection(vi.fn()))
  let request!: Promise<void>
  act(() => { request = work.result.current.inspect(review) })
  await waitFor(() => expect(model.readReviewContext).toHaveBeenCalledTimes(1))
  const signal = vi.mocked(model.readReviewContext).mock.calls[0]![1]
  act(() => {
    if (event === 'offline') { Object.defineProperty(navigator, 'onLine', { configurable: true, value: false }); window.dispatchEvent(new Event('offline')) }
    else if (event === 'hidden') { Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' }); document.dispatchEvent(new Event('visibilitychange')) }
    else notifyPageSuspended()
  })
  expect(signal.aborted).toBe(true)
  expect(work.result.current.inspection).toBeUndefined()
  await act(async () => { later.resolve(source); await request })
  expect(work.result.current.inspection).toBeUndefined()
  work.unmount()
})

it('cancels an older selection and ignores its late response', async () => {
  const later = deferred<model.ReviewContext>()
  vi.mocked(model.readReviewContext).mockReturnValueOnce(later.promise).mockResolvedValueOnce({ item, review: { ...review, id: 'other' } })
  const work = renderHook(() => useReviewInspection(vi.fn()))
  let first!: Promise<void>
  act(() => { first = work.result.current.inspect(review) })
  await waitFor(() => expect(model.readReviewContext).toHaveBeenCalledTimes(1))
  const signal = vi.mocked(model.readReviewContext).mock.calls[0]![1]
  await act(async () => { await work.result.current.inspect({ ...review, id: 'other' }) })
  expect(signal.aborted).toBe(true)
  expect(work.result.current.inspection).toMatchObject({ phase: 'ready', source: { review: { id: 'other' } } })
  await act(async () => { later.resolve(source); await first })
  expect(work.result.current.inspection).toMatchObject({ phase: 'ready', source: { review: { id: 'other' } } })
  work.unmount()
})

it('rejects malformed selection and cancels pending work on unmount', async () => {
  const later = deferred<model.ReviewContext>()
  vi.mocked(model.readReviewContext).mockReturnValueOnce(later.promise)
  const work = renderHook(() => useReviewInspection(vi.fn()))
  await act(async () => { await work.result.current.inspect({ ...review, id: '' }) })
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  let request!: Promise<void>
  act(() => { request = work.result.current.inspect(review) })
  await waitFor(() => expect(model.readReviewContext).toHaveBeenCalledTimes(1))
  const signal = vi.mocked(model.readReviewContext).mock.calls[0]![1]
  work.unmount()
  expect(signal.aborted).toBe(true)
  await act(async () => { later.resolve(source); await request })
})


it('does not start or retain an inspection if offline state changes without an event', async () => {
  const authWait = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(authWait.promise)
  const work = renderHook(() => useReviewInspection(vi.fn()))
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  await act(async () => { await work.result.current.inspect(review) })
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  expect(work.result.current.inspection).toBeUndefined()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  let request!: Promise<void>
  act(() => { request = work.result.current.inspect(review) })
  expect(work.result.current.inspection?.phase).toBe('loading')
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  await act(async () => { authWait.resolve(owner); await request })
  expect(model.readReviewContext).not.toHaveBeenCalled()
  expect(work.result.current.inspection).toBeUndefined()
  work.unmount()
})


it('does not start or retain an inspection if the document becomes hidden without an event', async () => {
  const authWait = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(authWait.promise)
  const work = renderHook(() => useReviewInspection(vi.fn()))
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
  await act(async () => { await work.result.current.inspect(review) })
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  expect(work.result.current.inspection).toBeUndefined()
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
  let request!: Promise<void>
  act(() => { request = work.result.current.inspect(review) })
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
  await act(async () => { authWait.resolve(owner); await request })
  expect(model.readReviewContext).not.toHaveBeenCalled()
  expect(work.result.current.inspection).toBeUndefined()
  work.unmount()
})
