import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter } from 'react-router'
import { RouterProvider } from 'react-router/dom'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import App from '@/App'
import * as auth from '@/lib/api/auth'
import * as jobs from '@/lib/api/ai-jobs'
import { ApiError } from '@/lib/api/client'
import { messages } from '@/lib/messages'
import { createQueryClient } from '@/lib/query'
import { notifyPageSuspended } from '@/lib/session-lifecycle'
import { quoteExactText } from '@/lib/text-literal'

vi.mock('@/lib/api/client', async (original) => ({ ...await original<typeof import('@/lib/api/client')>(), fetchHealth: vi.fn().mockResolvedValue({ status: 'ok' }) }))
vi.mock('@/lib/api/auth', async (original) => ({ ...await original<typeof import('@/lib/api/auth')>(), fetchAdmin: vi.fn(), fetchCSRF: vi.fn(), login: vi.fn() }))
vi.mock('@/lib/api/ai-jobs', async (original) => ({ ...await original<typeof import('@/lib/api/ai-jobs')>(), fetchAIJobStatusPage: vi.fn() }))

const text = messages.aiJobs
const owner: auth.Admin = { id: 'owner', username: 'owner', revision: 2, must_change_password: false }
const instant = '2026-11-27T00:00:00.123456789Z'
const job: jobs.AIJobStatus = { id: 'job\0家', kind: 'ocr', status: 'pending', item_id: 'item/家', media_id: null,
  model_id: null, model_revision: null, content_sha256: null, attempts: 0, priority: -5, available_at: instant,
  lease_expires_at: null, created_at: instant, updated_at: instant, has_error_message: false }
const page: jobs.AIJobStatusPage = { data: [job], next_cursor: null }
const disposers: (() => void)[] = []

beforeAll(async () => { await Promise.all([import('./jobs-page'), import('@/features/auth/account-page')]) })
beforeEach(() => {
  vi.clearAllMocks()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  vi.mocked(auth.fetchAdmin).mockReset().mockResolvedValue(owner)
  vi.mocked(auth.fetchCSRF).mockReset()
  vi.mocked(jobs.fetchAIJobStatusPage).mockReset().mockResolvedValue(page)
})
afterEach(() => { for (const dispose of disposers.splice(0)) dispose() })

function mount(path = '/settings/ai-jobs') {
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

it('waits for a completed session and shows retained claims without implying execution', async () => {
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(pending.promise)
  mount()
  expect(await screen.findByText(text.checking)).toBeVisible()
  expect(jobs.fetchAIJobStatusPage).not.toHaveBeenCalled()
  await act(async () => { pending.resolve(owner); await pending.promise })
  expect(await screen.findByText(quoteExactText(job.id))).toBeVisible()
  expect(screen.getByText(quoteExactText(job.item_id!))).toBeVisible()
  expect(screen.getByText(text.noErrorRecorded)).toBeVisible()
  expect(screen.getByText(text.claimHelp)).toBeVisible()
  expect(screen.getByText(text.pageHelp)).toBeVisible()
  expect(screen.getAllByText(instant)).toHaveLength(3)
  expect(screen.getByText('-5')).toBeVisible()
  expect(jobs.fetchAIJobStatusPage).toHaveBeenCalledExactlyOnceWith({ limit: 20 }, expect.any(AbortSignal))
  expect(auth.fetchCSRF).not.toHaveBeenCalled()
})

it.each([
  { admin: null, target: '/login' },
  { admin: { ...owner, must_change_password: true }, target: '/settings/account' },
])('withholds job reads for an incomplete session', async ({ admin, target }) => {
  if (admin) vi.mocked(auth.fetchAdmin).mockResolvedValueOnce(admin)
  else vi.mocked(auth.fetchAdmin).mockRejectedValueOnce(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  const work = mount()
  await waitFor(() => expect(work.router.state.location.pathname).toBe(target))
  expect(work.router.state.location.state?.returnTo).toBe('/settings/ai-jobs')
  expect(jobs.fetchAIJobStatusPage).not.toHaveBeenCalled()
})

it('renders each retained state and historical-error flag without exposing unreturned details', async () => {
  const statuses: jobs.AIJobStatus['status'][] = ['pending', 'leased', 'retry_wait', 'completed', 'failed', 'cancelled']
  const kinds: jobs.AIJobStatus['kind'][] = ['ocr', 'embedding', 'classification', 'rebuild']
  vi.mocked(jobs.fetchAIJobStatusPage).mockResolvedValueOnce({ data: statuses.map((status, index) => ({ ...job, id: `job-${index}`, status,
    kind: kinds[index % kinds.length]!, media_id: 'image‮1', model_id: 'model\0id', model_revision: 'v1',
    content_sha256: 'a'.repeat(64), lease_expires_at: instant, has_error_message: index === 3 })), next_cursor: null })
  mount()
  await screen.findByText(quoteExactText('job-5'))
  for (const status of statuses) expect(screen.getAllByText(text.statuses[status]).length).toBeGreaterThan(0)
  for (const kind of kinds) expect(screen.getAllByRole('heading', { name: text.kinds[kind] }).length).toBeGreaterThan(0)
  expect(screen.getAllByText(quoteExactText('model\0id'))).toHaveLength(6)
  expect(screen.getAllByText(quoteExactText('image‮1'))).toHaveLength(6)
  expect(screen.getByText(text.errorRecorded)).toBeVisible()
  expect(screen.getAllByText(text.noErrorRecorded)).toHaveLength(5)
  expect(screen.getByText(text.claimHelp)).toBeVisible()
})

it('filters and follows only the returned live cursor, with an explicit first-page refresh', async () => {
  vi.mocked(jobs.fetchAIJobStatusPage).mockResolvedValueOnce({ data: [job], next_cursor: 'opaque-private' })
    .mockResolvedValueOnce({ data: [{ ...job, id: 'second' }], next_cursor: null })
    .mockResolvedValueOnce({ data: [{ ...job, id: 'failed-job', status: 'failed' }], next_cursor: null })
    .mockResolvedValueOnce({ data: [], next_cursor: null })
  mount()
  await screen.findByText(quoteExactText(job.id))
  await userEvent.setup().click(screen.getByRole('button', { name: text.next }))
  expect(await screen.findByText(quoteExactText('second'))).toBeVisible()
  expect(jobs.fetchAIJobStatusPage).toHaveBeenNthCalledWith(2, { limit: 20, cursor: 'opaque-private' }, expect.any(AbortSignal))
  expect(screen.queryByText(quoteExactText(job.id))).not.toBeInTheDocument()
  await userEvent.setup().selectOptions(screen.getByRole('combobox', { name: text.filter }), 'failed')
  expect(await screen.findByText(quoteExactText('failed-job'))).toBeVisible()
  expect(jobs.fetchAIJobStatusPage).toHaveBeenNthCalledWith(3, { limit: 20, status: 'failed' }, expect.any(AbortSignal))
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByText(text.empty)).toBeVisible()
  expect(jobs.fetchAIJobStatusPage).toHaveBeenNthCalledWith(4, { limit: 20, status: 'failed' }, expect.any(AbortSignal))
  expect(screen.queryByText('opaque-private')).not.toBeInTheDocument()
  expect(auth.fetchCSRF).not.toHaveBeenCalled()
})

it('hides the previous page while authorization is rechecked and on read failure', async () => {
  mount()
  await screen.findByText(quoteExactText(job.id))
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(pending.promise)
  vi.mocked(jobs.fetchAIJobStatusPage).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByText(text.checking)).toBeVisible()
  expect(screen.queryByText(quoteExactText(job.id))).not.toBeInTheDocument()
  await act(async () => { pending.resolve(owner); await pending.promise })
  expect(await screen.findByRole('alert')).toHaveTextContent(text.readError)
  expect(screen.queryByText(quoteExactText(job.id))).not.toBeInTheDocument()
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByText(quoteExactText(job.id))).toBeVisible()
})

it('withholds stale pages offline and restarts at the first page on reconnect', async () => {
  vi.mocked(jobs.fetchAIJobStatusPage).mockResolvedValueOnce({ data: [job], next_cursor: 'next' })
    .mockResolvedValueOnce({ data: [{ ...job, id: 'later' }], next_cursor: null })
  mount()
  await screen.findByText(quoteExactText(job.id))
  await userEvent.setup().click(screen.getByRole('button', { name: text.next }))
  await screen.findByText(quoteExactText('later'))
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  act(() => { window.dispatchEvent(new Event('offline')) })
  expect(await screen.findByText(text.offlineHelp)).toBeVisible()
  expect(screen.queryByText(quoteExactText('later'))).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: text.refresh })).toBeDisabled()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  act(() => { window.dispatchEvent(new Event('online')) })
  expect(await screen.findByText(quoteExactText(job.id))).toBeVisible()
  expect(vi.mocked(jobs.fetchAIJobStatusPage).mock.lastCall?.[0]).toEqual({ limit: 20 })
})

it('purges a page and discards an in-flight read when the session is cleared', async () => {
  const late = deferred<jobs.AIJobStatusPage>()
  vi.mocked(jobs.fetchAIJobStatusPage).mockReturnValueOnce(late.promise)
  const work = mount()
  await waitFor(() => expect(jobs.fetchAIJobStatusPage).toHaveBeenCalledTimes(1))
  const signal = vi.mocked(jobs.fetchAIJobStatusPage).mock.calls[0]?.[1]
  act(() => { notifyPageSuspended() })
  expect(await screen.findByText(text.sessionCleared)).toBeVisible()
  expect(signal?.aborted).toBe(true)
  await act(async () => { late.resolve(page); await late.promise })
  expect(screen.queryByText(quoteExactText(job.id))).not.toBeInTheDocument()
  expect(work.client.getQueryData(['system', 'ai-jobs'])).toBeUndefined()
})

it('does not read another page if session clearing interrupts revalidation', async () => {
  mount()
  await screen.findByText(quoteExactText(job.id))
  const pending = deferred<auth.Admin>()
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(pending.promise)
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  act(() => { notifyPageSuspended() })
  expect(await screen.findByText(text.sessionCleared)).toBeVisible()
  await act(async () => { pending.resolve(owner); await pending.promise })
  expect(jobs.fetchAIJobStatusPage).toHaveBeenCalledTimes(1)
})

it.each([
  { failure: new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }), path: '/login' },
  { failure: new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }), path: '/settings/account' },
])('purges the page when authorization changes', async ({ failure, path }) => {
  vi.mocked(jobs.fetchAIJobStatusPage).mockRejectedValueOnce(failure)
  const work = mount()
  await waitFor(() => expect(work.router.state.location.pathname).toBe(path))
  expect(work.router.state.location.state?.returnTo).toBe('/settings/ai-jobs')
  expect(work.client.getQueryData(['system', 'ai-jobs'])).toBeUndefined()
})

it.each(['/settings/ai-jobs?cursor=private', '/settings/ai-jobs#private'])('rejects extra URL data without reading jobs', async (path) => {
  mount(path)
  expect(await screen.findByRole('alert')).toHaveTextContent(text.invalidRoute)
  expect(jobs.fetchAIJobStatusPage).not.toHaveBeenCalled()
})

it('redacts before page suspension and requires fresh authorization and explicit continuation', async () => {
  mount()
  await screen.findByText(quoteExactText(job.id))
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(await screen.findByRole('heading', { name: text.restoreTitle })).toBeVisible()
  expect(screen.queryByText(quoteExactText(job.id))).not.toBeInTheDocument()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  const resume = await screen.findByRole('button', { name: messages.scan.restoreContinue })
  await userEvent.setup().click(resume)
  expect(await screen.findByText(quoteExactText(job.id))).toBeVisible()
  expect(jobs.fetchAIJobStatusPage).toHaveBeenCalledTimes(2)
})

it('is reachable from the authenticated settings overview', async () => {
  const work = mount('/settings')
  await screen.findByRole('heading', { name: messages.settings.appearance })
  await userEvent.setup().click(within(screen.getByRole('list')).getByRole('link', { name: new RegExp(messages.settings.jobs) }))
  await screen.findByText(quoteExactText(job.id))
  expect(work.router.state.location.pathname).toBe('/settings/ai-jobs')
})
