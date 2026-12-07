import type { ReactNode } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { fetchCSRF } from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { createQueryClient } from '@/lib/query'
import { notifyPageSuspended } from '@/lib/session-lifecycle'
import { useReviewedMutation } from '@/lib/use-reviewed-mutation'
import { freezeReviewCommand, reviewCommandReadRoots, sendReviewCommand } from './commands'

vi.mock('@/lib/api/auth', () => ({ fetchCSRF: vi.fn() }))
vi.mock('./commands', async (original) => ({ ...await original<typeof import('./commands')>(), sendReviewCommand: vi.fn() }))

const item = { id: 'item', revision: 3, name: 'Original', brand: null, model: null, category_id: null, description: '', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const review = { id: 'review', revision: 7, item_id: item.id, field_key: 'category', raw_value: 'Private candidate',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null } as const
const source = { item, review }
const proposal = { source, decision: { action: 'accept', category_path: [{ id: 'leaf', name: 'Selected', revision: 8 }] } } as const
const reply = { ...review, revision: 8, state: 'accepted', effective_value: review.raw_value, reviewed_at: '2026-11-27T00:00:00Z' } as const
const categoryKey = ['taxonomy', 'categories'] as const
const tagKey = ['taxonomy', 'tags'] as const

beforeEach(() => {
  vi.mocked(fetchCSRF).mockReset().mockResolvedValue('csrf')
  vi.mocked(sendReviewCommand).mockReset().mockResolvedValue(reply)
})
function fixture(purgeOnSessionClear = false) {
  const client = createQueryClient(), onConfirmed = vi.fn(), onSessionLost = vi.fn()
  const hook = renderHook(() => useReviewedMutation(freezeReviewCommand, sendReviewCommand, reviewCommandReadRoots, onConfirmed, onSessionLost, purgeOnSessionClear), {
    wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
  for (const key of [categoryKey, tagKey, ['catalog', 'items'], ['reviews', 'page'], ['auth', 'me']]) client.setQueryData(key, { current: true })
  return { ...hook, client, onConfirmed, dispose: () => { hook.unmount(); client.clear() } }
}

it('invalidates changed Category reads only after an explicit confirmed decision', async () => {
  const work = fixture()
  act(() => { work.result.current.review(proposal) })
  expect(sendReviewCommand).not.toHaveBeenCalled()
  const original = work.result.current.command
  await act(async () => { await work.result.current.confirm() })
  expect(sendReviewCommand).toHaveBeenCalledExactlyOnceWith(original, 'csrf', expect.any(AbortSignal))
  expect(work.onConfirmed).toHaveBeenCalledWith(original, reply)
  expect(work.client.getQueryState(categoryKey)?.isInvalidated).toBe(true)
  expect(work.client.getQueryState(['catalog', 'items'])?.isInvalidated).toBe(true)
  expect(work.client.getQueryState(['reviews', 'page'])?.isInvalidated).toBe(true)
  expect(work.client.getQueryState(tagKey)?.isInvalidated).toBe(false)
  expect(work.client.getQueryState(['auth', 'me'])?.isInvalidated).toBe(false)
  expect(work.client.getQueryData(categoryKey)).toEqual({ current: true })
  work.dispose()
})

it('retains the original Category proof after an uncertain sent result and reconciles only explicitly', async () => {
  const work = fixture()
  vi.mocked(sendReviewCommand).mockRejectedValueOnce(new ApiError('NETWORK_ERROR')).mockResolvedValueOnce(reply)
  act(() => { work.result.current.review(proposal) })
  const original = work.result.current.command
  await act(async () => { await work.result.current.confirm() })
  expect(work.result.current.phase).toBe('uncertain')
  expect(work.result.current.command).toBe(original)
  expect(work.client.getQueryState(categoryKey)?.isInvalidated).toBe(true)
  act(() => { window.dispatchEvent(new Event('online')) })
  expect(sendReviewCommand).toHaveBeenCalledTimes(1)
  await act(async () => { await work.result.current.confirm() })
  expect(sendReviewCommand).toHaveBeenNthCalledWith(2, original, 'csrf', expect.any(AbortSignal))
  expect(work.onConfirmed).toHaveBeenCalledWith(original, reply)
  work.dispose()
})

it('retains frozen classification impact when current sources disappear after an uncertain dispatch', async () => {
  const work = fixture()
  const classification = { kind: 'category' as const, source, currentPath: [], targetPath: [{ id: 'leaf', name: 'Selected', revision: 8 }] }
  vi.mocked(sendReviewCommand).mockRejectedValueOnce(new ApiError('NETWORK_ERROR')).mockResolvedValueOnce(reply)
  act(() => { work.result.current.review({ ...proposal, classification }) })
  const original = work.result.current.command
  classification.targetPath[0]!.name = 'Changed after review'
  await act(async () => { await work.result.current.confirm() })
  expect(work.result.current.phase).toBe('uncertain')
  expect(work.result.current.command).toBe(original)
  expect(original?.classification?.kind === 'category' && original.classification.targetPath).toEqual([{ id: 'leaf', name: 'Selected', revision: 8 }])
  act(() => { work.client.removeQueries({ queryKey: categoryKey }); work.client.removeQueries({ queryKey: ['reviews'] }); window.dispatchEvent(new Event('online')) })
  expect(sendReviewCommand).toHaveBeenCalledTimes(1)
  await act(async () => { await work.result.current.confirm() })
  expect(sendReviewCommand).toHaveBeenNthCalledWith(2, original, 'csrf', expect.any(AbortSignal))
  expect(work.onConfirmed).toHaveBeenCalledWith(original, reply)
  work.dispose()
})

it('purges the frozen impact on a delivered page-clear signal and discards a late reply', async () => {
  const work = fixture(true)
  const classification = { kind: 'category' as const, source, currentPath: [], targetPath: [{ id: 'leaf', name: 'Selected', revision: 8 }] }
  let release!: (value: typeof reply) => void
  vi.mocked(sendReviewCommand).mockImplementationOnce(() => new Promise((resolve) => { release = resolve }))
  act(() => { work.result.current.review({ ...proposal, classification }) })
  let pending!: Promise<void>
  act(() => { pending = work.result.current.confirm() })
  await waitFor(() => expect(sendReviewCommand).toHaveBeenCalledTimes(1))
  const sentSignal = vi.mocked(sendReviewCommand).mock.calls[0]![2]
  act(() => { notifyPageSuspended() })
  expect(sentSignal.aborted).toBe(true)
  expect(work.result.current.command).toBeUndefined(); expect(work.result.current.phase).toBe('idle')
  await act(async () => { release(reply); await pending })
  expect(work.result.current.command).toBeUndefined(); expect(work.onConfirmed).not.toHaveBeenCalled()
  expect(sendReviewCommand).toHaveBeenCalledTimes(1)
  work.dispose()
})

it.each(['confirmed', 'uncertain'] as const)('invalidates Tag reads after a %s Tag application without invalidating Category reads', async (outcome) => {
  const work = fixture()
  const candidate = { ...review, field_key: 'tag' }
  const tagProposal = { source: { item, review: candidate }, decision: { action: 'accept', tag_target: { id: 'tag', name: 'Selected', revision: 8 } } } as const
  const tagReply = { ...reply, field_key: 'tag' }
  vi.mocked(sendReviewCommand).mockReset()
  if (outcome === 'uncertain') vi.mocked(sendReviewCommand).mockRejectedValueOnce(new ApiError('NETWORK_ERROR')).mockResolvedValueOnce(tagReply)
  else vi.mocked(sendReviewCommand).mockResolvedValueOnce(tagReply)
  act(() => { work.result.current.review(tagProposal) })
  const original = work.result.current.command
  await act(async () => { await work.result.current.confirm() })
  expect(work.client.getQueryState(tagKey)?.isInvalidated).toBe(true)
  expect(work.client.getQueryState(categoryKey)?.isInvalidated).toBe(false)
  expect(work.client.getQueryData(tagKey)).toEqual({ current: true })
  if (outcome === 'uncertain') {
    expect(work.result.current.phase).toBe('uncertain')
    expect(work.result.current.command).toBe(original)
    act(() => { window.dispatchEvent(new Event('online')) })
    expect(sendReviewCommand).toHaveBeenCalledTimes(1)
    await act(async () => { await work.result.current.confirm() })
    expect(sendReviewCommand).toHaveBeenNthCalledWith(2, original, 'csrf', expect.any(AbortSignal))
  }
  expect(work.onConfirmed).toHaveBeenCalledWith(original, tagReply)
  work.dispose()
})

it('does not invalidate Category reads for a rejected candidate or a pre-send failure', async () => {
  const rejected = fixture()
  act(() => { rejected.result.current.review({ source, decision: { action: 'reject' } }) })
  await act(async () => { await rejected.result.current.confirm() })
  expect(rejected.client.getQueryState(categoryKey)?.isInvalidated).toBe(false)
  rejected.dispose()

  const unsent = fixture()
  vi.mocked(fetchCSRF).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  act(() => { unsent.result.current.review(proposal) })
  await act(async () => { await unsent.result.current.confirm() })
  expect(unsent.client.getQueryState(categoryKey)?.isInvalidated).toBe(false)
  expect(sendReviewCommand).toHaveBeenCalledTimes(1)
  unsent.dispose()
})
