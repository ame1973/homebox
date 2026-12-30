import { QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { readMediaMembership, readMediaOwner, readOwnerMedia } from '@/features/media/model'
import { fetchCSRF } from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { uploadMedia } from '@/lib/api/media-upload'
import { attachMedia } from '@/lib/api/media-writes'
import { messages } from '@/lib/messages'
import { createQueryClient } from '@/lib/query'
import { CaptureSave } from './capture-save'

vi.mock('@/features/media/model', async original => ({ ...await original<typeof import('@/features/media/model')>(), readMediaOwner: vi.fn(), readOwnerMedia: vi.fn(), readMediaMembership: vi.fn() }))
vi.mock('@/lib/api/media-writes', async original => ({ ...await original<typeof import('@/lib/api/media-writes')>(), attachMedia: vi.fn() }))
vi.mock('@/lib/api/auth', () => ({ fetchCSRF: vi.fn() }))
vi.mock('@/lib/api/media-upload', () => ({ uploadMedia: vi.fn() }))

const text = messages.capture, media = messages.media
const owner = { kind: 'location', value: { id: 'room', revision: 6, parent_id: null, name: 'Room', code: 'ROOM', kind: 'room', status: 'active', sort_order: 0, description: '' } } as const
const receipt = { id: 'photo', revision: 1, sha256: 'a'.repeat(64), mime_type: 'image/png', verification: 'verified', width: 10, height: 20, bytes: 30, thumb_url: null, thumb_sha256: null } as const
const output = { blob: new Blob(['preview'], { type: 'image/png' }), width: 10, height: 20, format: 'PNG', bytes: 7 }
const target = { scope: { kind: owner.kind, id: owner.value.id }, onDenied: vi.fn() }
const linked = vi.fn(), revoke = vi.fn()
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))

beforeEach(() => {
  vi.resetAllMocks()
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(true)
  vi.stubGlobal('URL', class extends URL { static createObjectURL = () => 'blob:preview'; static revokeObjectURL = revoke })
  vi.mocked(readMediaOwner).mockResolvedValue(owner)
  vi.mocked(fetchCSRF).mockResolvedValue('csrf')
  vi.mocked(uploadMedia).mockResolvedValue(receipt)
  vi.mocked(readOwnerMedia).mockResolvedValue({ owner, links: [] })
  vi.mocked(readMediaMembership).mockResolvedValue({ media: { ...receipt, revision: 3 }, links: [] })
})
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

function mount() {
  const view = render(<QueryClientProvider client={createQueryClient()}><CaptureSave target={target} output={output} description=" reviewed " cover order={2} active onBack={vi.fn()} onLinked={linked} /></QueryClientProvider>)
  fireEvent.load(screen.getByRole('img'))
  return view
}

it('returns focus to the heading after a lost reply, not the retry action', async () => {
  vi.mocked(uploadMedia).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  mount()
  const confirm = await screen.findByRole('button', { name: text.confirmUpload })
  confirm.focus(); fireEvent.click(confirm)
  await screen.findByRole('button', { name: text.retryOriginal })
  expect(screen.getByRole('heading', { name: text.uploadTitle })).toHaveFocus()
  expect(uploadMedia).toHaveBeenCalledOnce()
})

it('leaves focus on the return action if the user moved there during the membership check', async () => {
  let resolve!: (value: { owner: typeof owner; links: [] }) => void
  vi.mocked(readOwnerMedia).mockReturnValueOnce(new Promise(done => { resolve = done }))
  mount(); await click(text.confirmUpload)
  const review = await screen.findByRole('button', { name: text.reviewLink })
  review.focus(); fireEvent.click(review)
  const back = screen.getByRole('button', { name: text.skipLink })
  back.focus()
  await act(async () => resolve({ owner, links: [] }))
  expect(screen.getByRole('heading', { name: media.attachReviewTitle })).toBeVisible()
  expect(back).toHaveFocus()
  expect(attachMedia).not.toHaveBeenCalled()
})

it('shows the location code from each reviewed snapshot even when the name stays the same', async () => {
  vi.mocked(readOwnerMedia).mockResolvedValue({ owner: { ...owner, value: { ...owner.value, revision: 7, code: 'NEW' } }, links: [] })
  mount()
  expect(await screen.findByText('"Room" ("ROOM")', { exact: false })).toBeVisible()
  await click(text.confirmUpload)
  await click(text.reviewLink)
  expect(await screen.findByText('"Room" ("NEW")', { exact: false })).toHaveTextContent(`${media.version}：7`)
  expect(screen.queryByText('"Room" ("ROOM")', { exact: false })).toBeNull()
  expect(attachMedia).not.toHaveBeenCalled()
})

it('keeps the original Blob and key through response loss and a second failed preflight', async () => {
  vi.mocked(uploadMedia).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  mount()
  await click(text.confirmUpload)
  await screen.findByText(text.uncertain)
  vi.mocked(fetchCSRF).mockRejectedValueOnce(new ApiError('RATE_LIMITED', { status: 429, retryAfterSeconds: 4 }))
  await click(text.retryOriginal)
  await screen.findByText(text.saveRate, { exact: false })
  expect(screen.queryByText(text.returnEdit)).toBeNull()
  await click(text.retryOriginal)
  await screen.findByText(text.uploaded)
  const calls = vi.mocked(uploadMedia).mock.calls
  expect(calls).toHaveLength(2)
  expect(calls[0]![0]).toBe(output.blob); expect(calls[1]![0]).toBe(output.blob)
  expect(calls[1]![1].idempotencyKey).toBe(calls[0]![1].idempotencyKey)
  expect(readOwnerMedia).not.toHaveBeenCalled(); expect(attachMedia).not.toHaveBeenCalled()
})

it('distinguishes a throttled link preflight from an uncertain attachment retry', async () => {
  const rate = new ApiError('RATE_LIMITED', { status: 429, retryAfterSeconds: 5 })
  mount(); await click(text.confirmUpload); await click(text.reviewLink)
  const key = (await screen.findByText(media.requestKey, { exact: false })).textContent
  vi.mocked(fetchCSRF).mockRejectedValueOnce(rate)
  await click(media.confirmAttach)
  expect(await screen.findByRole('alert')).toHaveTextContent(`${text.linkRate} ${messages.auth.seconds}5`)
  expect(attachMedia).not.toHaveBeenCalled()
  vi.mocked(attachMedia).mockRejectedValueOnce(new ApiError('REQUEST_TIMEOUT'))
  await click(media.confirmAttach)
  await screen.findByText(text.uncertain)
  expect(key).toBe(`${media.requestKey}：${vi.mocked(attachMedia).mock.calls[0]![2].idempotencyKey}`)
  vi.mocked(fetchCSRF).mockRejectedValueOnce(rate)
  await click(text.retryOriginal)
  await screen.findByText(text.saveRate, { exact: false })
  expect(screen.queryByText(text.linkRate, { exact: false })).toBeNull()
  expect(screen.getByText(text.uncertain)).toBeVisible()
  expect(attachMedia).toHaveBeenCalledOnce(); expect(uploadMedia).toHaveBeenCalledOnce()
})

it('reviews fresh revisions and freezes separate attachment metadata and proofs for retry', async () => {
  vi.mocked(readOwnerMedia).mockResolvedValue({ owner: { ...owner, value: { ...owner.value, revision: 9 } }, links: [] })
  vi.mocked(attachMedia).mockRejectedValueOnce(new ApiError('REQUEST_TIMEOUT')).mockResolvedValue({ id: 'link', media_id: 'photo', revision: 1, owner_type: 'location', owner_id: 'room', is_cover: true, description: ' reviewed ', sort_order: 2 })
  mount()
  await click(text.confirmUpload); await click(text.reviewLink)
  await click(media.confirmAttach); await click(text.retryOriginal)
  await waitFor(() => expect(linked).toHaveBeenCalledOnce())
  const [first, second] = vi.mocked(attachMedia).mock.calls
  expect(first![1]).toEqual({ description: ' reviewed ', is_cover: true, sort_order: 2 })
  expect(first![2]).toMatchObject({ media: { revision: 3 }, owner: { value: { revision: 9 } } })
  expect(first![2].idempotencyKey).not.toBe(vi.mocked(uploadMedia).mock.calls[0]![1].idempotencyKey)
  expect(second![2].idempotencyKey).toBe(first![2].idempotencyKey)
  expect(readOwnerMedia).toHaveBeenCalledOnce(); expect(uploadMedia).toHaveBeenCalledOnce()
})

it('does not offer to link a changed digest', async () => {
  vi.mocked(readMediaMembership).mockResolvedValue({ media: { ...receipt, sha256: 'b'.repeat(64) }, links: [] })
  mount(); await click(text.confirmUpload); await click(text.reviewLink)
  await screen.findByText(text.saveError)
  expect(screen.queryByText(media.confirmAttach)).toBeNull()
  expect(attachMedia).not.toHaveBeenCalled()
})

it('clears on authentication loss before attempting the write', async () => {
  vi.mocked(fetchCSRF).mockRejectedValue(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  mount(); await click(text.confirmUpload)
  await waitFor(() => expect(target.onDenied).toHaveBeenCalledWith(false))
  expect(uploadMedia).not.toHaveBeenCalled()
})

it('revokes the preview and ignores a late CSRF response after departure', async () => {
  let resolve!: (value: string) => void
  vi.mocked(fetchCSRF).mockReturnValue(new Promise(done => { resolve = done }))
  const view = mount(); await click(text.confirmUpload)
  view.unmount()
  expect(vi.mocked(fetchCSRF).mock.calls[0]![0].aborted).toBe(true)
  expect(revoke).toHaveBeenCalledWith('blob:preview')
  await act(async () => resolve('late'))
  expect(uploadMedia).not.toHaveBeenCalled()
})
