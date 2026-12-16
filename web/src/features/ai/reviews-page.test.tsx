import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter } from 'react-router'
import { RouterProvider } from 'react-router/dom'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import App from '@/App'
import * as auth from '@/lib/api/auth'
import * as reviews from '@/lib/api/reviews'
import { ApiError } from '@/lib/api/client'
import { messages } from '@/lib/messages'
import { createQueryClient } from '@/lib/query'
import { notifyPageSuspended } from '@/lib/session-lifecycle'
import { quoteExactText } from '@/lib/text-literal'
import * as model from './model'

vi.mock('@/lib/api/client', async (original) => ({ ...await original<typeof import('@/lib/api/client')>(), fetchHealth: vi.fn().mockResolvedValue({ status: 'ok' }) }))
vi.mock('@/lib/api/auth', async (original) => ({ ...await original<typeof import('@/lib/api/auth')>(), fetchAdmin: vi.fn(), fetchCSRF: vi.fn(), login: vi.fn() }))
vi.mock('@/lib/api/reviews', async (original) => ({ ...await original<typeof import('@/lib/api/reviews')>(), fetchReviewPage: vi.fn(), submitReviewDecision: vi.fn() }))
vi.mock('./model', async (original) => ({ ...await original<typeof import('./model')>(), readReviewContext: vi.fn() }))

const text = messages.aiReviews
const owner: auth.Admin = { id: 'owner', username: 'owner', revision: 2, must_change_password: false }
const candidate: reviews.Review = { id: 'review\0家', revision: 7, item_id: 'item/家', field_key: 'keyword', raw_value: '<script>private‮OCR</script>',
  corrected_value: null, state: 'needs_review', media_id: null, source_job_id: null, effective_value: null,
  confidence: null, model_id: null, reviewed_at: null }
const item = { id: candidate.item_id, revision: 3, name: 'Actual Item', brand: null, model: null, category_id: null, description: 'Private item description', notes: '',
  tracking_mode: 'individual', unit_code: 'pcs', base_unit: 'pcs', scale_factor: 1, status: 'active' } as const
const page: reviews.ReviewPage = { data: [candidate], next_cursor: null }
const disposers: (() => void)[] = []

beforeAll(async () => { await Promise.all([import('./reviews-page'), import('@/features/auth/account-page')]) })
beforeEach(() => {
  vi.clearAllMocks()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
  vi.mocked(auth.fetchAdmin).mockReset().mockResolvedValue(owner)
  vi.mocked(auth.fetchCSRF).mockReset()
  vi.mocked(reviews.fetchReviewPage).mockReset().mockResolvedValue(page)
  vi.mocked(reviews.submitReviewDecision).mockReset()
  vi.mocked(model.readReviewContext).mockReset().mockResolvedValue({ item, review: candidate })
})
afterEach(() => { for (const dispose of disposers.splice(0)) dispose() })

function mount(path = '/ai/reviews') {
  const client = createQueryClient()
  const router = createMemoryRouter([{ path: '*', element: <App /> }], { initialEntries: [path] })
  const view = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  disposers.push(() => { view.unmount(); router.dispose(); client.clear() })
  return { client, router }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}

it('requires a fresh completed session and renders private candidate text as exact inert text', async () => {
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(pending.promise)
  mount()
  expect(await screen.findByText(text.checking)).toBeVisible()
  expect(reviews.fetchReviewPage).not.toHaveBeenCalled()
  await act(async () => { pending.resolve(owner); await pending.promise })
  expect(await screen.findByText(quoteExactText(candidate.raw_value))).toBeVisible()
  expect(screen.getByText(quoteExactText(candidate.id))).toBeVisible()
  expect(screen.getByText(quoteExactText(candidate.item_id))).toBeVisible()
  expect(screen.getByText(text.privacyHelp)).toBeVisible()
  expect(screen.getByText(new RegExp(text.effectiveHelp))).toBeVisible()
  expect(document.querySelector('script')).toBeNull()
  expect(reviews.fetchReviewPage).toHaveBeenCalledExactlyOnceWith({ limit: 20 }, expect.any(AbortSignal))
  expect(reviews.submitReviewDecision).not.toHaveBeenCalled()
  expect(auth.fetchCSRF).not.toHaveBeenCalled()
})

it.each([
  { admin: null, target: '/login' },
  { admin: { ...owner, must_change_password: true }, target: '/settings/account' },
])('withholds candidates for an incomplete session', async ({ admin, target }) => {
  if (admin) vi.mocked(auth.fetchAdmin).mockResolvedValueOnce(admin)
  else vi.mocked(auth.fetchAdmin).mockRejectedValueOnce(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  const work = mount()
  await waitFor(() => expect(work.router.state.location.pathname).toBe(target))
  expect(work.router.state.location.state?.returnTo).toBe('/ai/reviews')
  expect(reviews.fetchReviewPage).not.toHaveBeenCalled()
})

it('distinguishes all retained states and preserves effective, corrected and model claims', async () => {
  const reviewedAt = '2026-11-27T00:00:00.123456789Z'
  vi.mocked(reviews.fetchReviewPage).mockResolvedValueOnce({ data: [candidate,
    { ...candidate, id: 'accepted', state: 'accepted', effective_value: candidate.raw_value, reviewed_at: reviewedAt },
    { ...candidate, id: 'corrected-id', state: 'corrected', raw_value: 'original', corrected_value: 'corrected', effective_value: 'corrected', reviewed_at: reviewedAt, confidence: 0.3, model_id: 'model‮' },
    { ...candidate, id: 'rejected', state: 'rejected', reviewed_at: reviewedAt },
  ], next_cursor: null })
  mount()
  await screen.findByText(quoteExactText('corrected-id'))
  for (const label of Object.values(text.states)) expect(screen.getByRole('heading', { name: label })).toBeVisible()
  expect(screen.getAllByText(quoteExactText('corrected'))).toHaveLength(2)
  expect(screen.getByText(quoteExactText('model‮'))).toBeVisible()
  expect(screen.getByText('0.3')).toBeVisible()
  expect(screen.getAllByText(reviewedAt)).toHaveLength(3)
  expect(screen.getByText(new RegExp(text.confidenceHelp))).toBeVisible()
  expect(reviews.submitReviewDecision).not.toHaveBeenCalled()
})

it('filters, follows only the returned cursor, and explicitly reloads the first live page', async () => {
  vi.mocked(reviews.fetchReviewPage).mockResolvedValueOnce({ data: [candidate], next_cursor: 'private-cursor' })
    .mockResolvedValueOnce({ data: [{ ...candidate, id: 'second', raw_value: 'second page' }], next_cursor: null })
    .mockResolvedValueOnce({ data: [{ ...candidate, id: 'rejected', state: 'rejected', reviewed_at: '2026-11-27T00:00:00Z' }], next_cursor: null })
    .mockResolvedValueOnce({ data: [], next_cursor: null })
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: text.next }))
  expect(await screen.findByText(quoteExactText('second page'))).toBeVisible()
  expect(reviews.fetchReviewPage).toHaveBeenNthCalledWith(2, { limit: 20, cursor: 'private-cursor' }, expect.any(AbortSignal))
  expect(screen.queryByText(quoteExactText(candidate.raw_value))).not.toBeInTheDocument()
  await userEvent.setup().selectOptions(screen.getByRole('combobox', { name: text.filter }), 'rejected')
  expect(await screen.findByText(quoteExactText('rejected'))).toBeVisible()
  expect(reviews.fetchReviewPage).toHaveBeenNthCalledWith(3, { limit: 20, state: 'rejected' }, expect.any(AbortSignal))
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByText(text.empty)).toBeVisible()
  expect(reviews.fetchReviewPage).toHaveBeenNthCalledWith(4, { limit: 20, state: 'rejected' }, expect.any(AbortSignal))
  expect(screen.queryByText('private-cursor')).not.toBeInTheDocument()
  expect(reviews.submitReviewDecision).not.toHaveBeenCalled()
})

it('hides the previous candidate while checking authorization and after a failed read', async () => {
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(pending.promise)
  vi.mocked(reviews.fetchReviewPage).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByText(text.checking)).toBeVisible()
  expect(screen.queryByText(quoteExactText(candidate.raw_value))).not.toBeInTheDocument()
  await act(async () => { pending.resolve(owner); await pending.promise })
  expect(await screen.findByRole('alert')).toHaveTextContent(text.readError)
  expect(screen.queryByText(quoteExactText(candidate.raw_value))).not.toBeInTheDocument()
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByText(quoteExactText(candidate.id))).toBeVisible()
})

it('hides private candidates offline and starts at the first page on reconnection', async () => {
  vi.mocked(reviews.fetchReviewPage).mockResolvedValueOnce({ data: [candidate], next_cursor: 'next' })
    .mockResolvedValueOnce({ data: [{ ...candidate, id: 'later', raw_value: 'private later' }], next_cursor: null })
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: text.next }))
  await screen.findByText(quoteExactText('private later'))
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  act(() => { window.dispatchEvent(new Event('offline')) })
  expect(await screen.findByText(text.offlineHelp)).toBeVisible()
  expect(screen.queryByText(quoteExactText('private later'))).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: text.refresh })).toBeDisabled()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  act(() => { window.dispatchEvent(new Event('online')) })
  expect(await screen.findByText(quoteExactText(candidate.id))).toBeVisible()
  expect(vi.mocked(reviews.fetchReviewPage).mock.lastCall?.[0]).toEqual({ limit: 20 })
  expect(reviews.submitReviewDecision).not.toHaveBeenCalled()
})

it('clears cached candidates and ignores a late read after a session-clear signal', async () => {
  const late = deferred<reviews.ReviewPage>()
  vi.mocked(reviews.fetchReviewPage).mockReturnValueOnce(late.promise)
  const work = mount()
  await waitFor(() => expect(reviews.fetchReviewPage).toHaveBeenCalledTimes(1))
  const signal = vi.mocked(reviews.fetchReviewPage).mock.calls[0]?.[1]
  act(() => { notifyPageSuspended() })
  expect(await screen.findByText(text.sessionCleared)).toBeVisible()
  expect(signal?.aborted).toBe(true)
  await act(async () => { late.resolve(page); await late.promise })
  expect(screen.queryByText(quoteExactText(candidate.raw_value))).not.toBeInTheDocument()
  expect(work.client.getQueryData(['reviews', 'page'])).toBeUndefined()
})

it('does not read candidates after session clearing interrupts revalidation', async () => {
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(pending.promise)
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  act(() => { notifyPageSuspended() })
  expect(await screen.findByText(text.sessionCleared)).toBeVisible()
  await act(async () => { pending.resolve(owner); await pending.promise })
  expect(reviews.fetchReviewPage).toHaveBeenCalledTimes(1)
})

it.each([
  { failure: new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }), path: '/login' },
  { failure: new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }), path: '/settings/account' },
])('purges candidates when authorization changes', async ({ failure, path }) => {
  vi.mocked(reviews.fetchReviewPage).mockRejectedValueOnce(failure)
  const work = mount()
  await waitFor(() => expect(work.router.state.location.pathname).toBe(path))
  expect(work.router.state.location.state?.returnTo).toBe('/ai/reviews')
  expect(work.client.getQueryData(['reviews', 'page'])).toBeUndefined()
})

it.each(['/ai/reviews?state=private', '/ai/reviews#private'])('rejects extra route data without requesting candidates', async (path) => {
  mount(path)
  expect(await screen.findByRole('alert')).toHaveTextContent(text.invalidRoute)
  expect(reviews.fetchReviewPage).not.toHaveBeenCalled()
})

it('redacts before suspension and rechecks the session before explicit continuation', async () => {
  mount()
  await screen.findByText(quoteExactText(candidate.raw_value))
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(await screen.findByRole('heading', { name: text.restoreTitle })).toBeVisible()
  expect(screen.queryByText(quoteExactText(candidate.raw_value))).not.toBeInTheDocument()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  const resume = await screen.findByRole('button', { name: messages.scan.restoreContinue })
  await userEvent.setup().click(resume)
  expect(await screen.findByText(quoteExactText(candidate.raw_value))).toBeVisible()
  expect(reviews.fetchReviewPage).toHaveBeenCalledTimes(2)
})

it('is reachable from authenticated settings', async () => {
  const work = mount('/settings')
  await screen.findByRole('heading', { name: messages.settings.appearance })
  await userEvent.setup().click(within(screen.getByRole('list')).getByRole('link', { name: new RegExp(messages.settings.reviews) }))
  await screen.findByText(quoteExactText(candidate.id))
  expect(work.router.state.location.pathname).toBe('/ai/reviews')
})


it('explicitly rechecks the session and displays the actual Item and selected review without writing', async () => {
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockResolvedValueOnce(owner).mockReturnValueOnce(pending.promise)
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  expect(await screen.findByText(text.inspectionLoading)).toBeVisible()
  expect(screen.getByRole('heading', { name: text.inspectionTitle })).toHaveFocus()
  expect(model.readReviewContext).not.toHaveBeenCalled()
  await act(async () => { pending.resolve(owner); await pending.promise })
  const region = await screen.findByRole('region', { name: text.inspectionTitle })
  expect(within(region).getByText(quoteExactText(item.name))).toBeVisible()
  expect(within(region).getByText(quoteExactText(item.description))).toBeVisible()
  expect(within(region).getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  expect(within(region).getByRole('heading', { name: text.states.needs_review, level: 4 })).toBeVisible()
  expect(model.readReviewContext).toHaveBeenCalledExactlyOnceWith({ itemID: candidate.item_id, reviewID: candidate.id }, expect.any(AbortSignal))
  expect(reviews.submitReviewDecision).not.toHaveBeenCalled()
  expect(auth.fetchCSRF).not.toHaveBeenCalled()
})

it('clearly distinguishes a changed selected candidate from the previously displayed list row', async () => {
  vi.mocked(model.readReviewContext).mockResolvedValueOnce({ item, review: { ...candidate, revision: 8, raw_value: 'Changed retained text' } })
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  const region = await screen.findByRole('region', { name: text.inspectionTitle })
  expect(await within(region).findByText(text.inspectionChanged)).toBeVisible()
  expect(within(region).getByText(quoteExactText('Changed retained text'))).toBeVisible()
  expect(screen.getByText(quoteExactText(candidate.raw_value))).toBeVisible()
  await userEvent.setup().click(within(region).getByRole('button', { name: text.closeInspection }))
  expect(screen.queryByRole('region', { name: text.inspectionTitle })).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` })).toHaveFocus()
  expect(reviews.submitReviewDecision).not.toHaveBeenCalled()
})

it('withholds failed inspection details and retries only on explicit request', async () => {
  vi.mocked(model.readReviewContext).mockRejectedValueOnce(new Error('private transport detail'))
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  const region = await screen.findByRole('region', { name: text.inspectionTitle })
  expect(await within(region).findByText(text.inspectionError)).toBeVisible()
  expect(within(region).queryByText(quoteExactText(item.name))).not.toBeInTheDocument()
  expect(document.body).not.toHaveTextContent('private transport detail')
  act(() => { window.dispatchEvent(new Event('online')) })
  expect(model.readReviewContext).toHaveBeenCalledTimes(1)
  await userEvent.setup().click(within(region).getByRole('button', { name: text.retryInspection }))
  expect(await within(region).findByText(quoteExactText(item.name))).toBeVisible()
})

it('clears and aborts a pending inspection when starting a new list read', async () => {
  const late = deferred<model.ReviewContext>()
  vi.mocked(model.readReviewContext).mockReturnValueOnce(late.promise)
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  await waitFor(() => expect(model.readReviewContext).toHaveBeenCalledTimes(1))
  const signal = vi.mocked(model.readReviewContext).mock.calls[0]![1]
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(signal.aborted).toBe(true)
  await act(async () => { late.resolve({ item, review: candidate }); await late.promise })
  await screen.findByText(quoteExactText(candidate.id))
  expect(screen.queryByRole('region', { name: text.inspectionTitle })).not.toBeInTheDocument()
})

it('clears private inspection and safely redirects on lost authorization', async () => {
  vi.mocked(model.readReviewContext).mockRejectedValueOnce(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  const work = mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  await waitFor(() => expect(work.router.state.location.pathname).toBe('/login'))
  expect(work.router.state.location.state?.returnTo).toBe('/ai/reviews')
  expect(screen.queryByText(quoteExactText(item.name))).not.toBeInTheDocument()
  expect(work.client.getQueryData(['reviews', 'page'])).toBeUndefined()
})

it('redacts inspected Item data before suspension and does not restore it without another inspection', async () => {
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  expect(await screen.findByText(quoteExactText(item.name))).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(await screen.findByRole('heading', { name: text.restoreTitle })).toBeVisible()
  expect(screen.queryByText(quoteExactText(item.name))).not.toBeInTheDocument()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  const resume = await screen.findByRole('button', { name: messages.scan.restoreContinue })
  await userEvent.setup().click(resume)
  await screen.findByText(quoteExactText(candidate.id))
  expect(screen.queryByText(quoteExactText(item.name))).not.toBeInTheDocument()
  expect(model.readReviewContext).toHaveBeenCalledTimes(1)
})


it('clears inspected source when backgrounded and does not automatically inspect again', async () => {
  mount()
  await screen.findByText(quoteExactText(candidate.id))
  await userEvent.setup().click(screen.getByRole('button', { name: `${text.inspect} ${quoteExactText(candidate.id)}` }))
  expect(await screen.findByText(quoteExactText(item.name))).toBeVisible()
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
  act(() => { document.dispatchEvent(new Event('visibilitychange')) })
  expect(screen.queryByRole('region', { name: text.inspectionTitle })).not.toBeInTheDocument()
  expect(screen.queryByText(quoteExactText(item.name))).not.toBeInTheDocument()
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
  act(() => { document.dispatchEvent(new Event('visibilitychange')) })
  expect(screen.queryByText(quoteExactText(item.name))).not.toBeInTheDocument()
  expect(model.readReviewContext).toHaveBeenCalledTimes(1)
})
