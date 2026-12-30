import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { readMediaOwner } from '@/features/media/model'
import { afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import App from '@/App'
import * as auth from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { fetchMediaRecoveryStatus } from '@/lib/api/media-recovery'
import { mediaCaptureRoute } from '@/lib/media-navigation'
import { messages } from '@/lib/messages'
import { createQueryClient } from '@/lib/query'
import { notifySessionCleared } from '@/lib/session-lifecycle'
import { quoteExactText } from '@/lib/text-literal'

vi.mock('@/lib/api/media-recovery', () => ({ fetchMediaRecoveryStatus: vi.fn() }))
vi.mock('@/lib/api/auth', async (original) => ({ ...await original<typeof import('@/lib/api/auth')>(), fetchAdmin: vi.fn() }))
vi.mock('@/features/media/model', async (original) => ({ ...await original<typeof import('@/features/media/model')>(), readMediaOwner: vi.fn() }))
const admin: auth.Admin = { id: 'admin', username: 'owner', must_change_password: false, revision: 2 }
const location = { kind: 'location', value: { id: 'room', revision: 6, parent_id: null, name: 'Room', code: 'ROOM', kind: 'room', status: 'active', sort_order: 0, description: '' } } as const
const disposers: (() => void)[] = []
const originalDevices = Object.getOwnPropertyDescriptor(navigator, 'mediaDevices')
const originalOnline = Object.getOwnPropertyDescriptor(navigator, 'onLine')
const acquire = vi.fn()
beforeAll(async () => { await Promise.all([import('./capture-page'), import('@/features/auth/account-page')]) })
beforeEach(() => {
  vi.mocked(auth.fetchAdmin).mockReset().mockResolvedValue(admin)
  vi.mocked(readMediaOwner).mockReset()
  vi.mocked(fetchMediaRecoveryStatus).mockReset().mockResolvedValue({ phase: 'idle', completed: 0, saturated: false, failure: '' })
  acquire.mockReset()
  Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: { getUserMedia: acquire } })
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
})
afterEach(() => {
  for (const dispose of disposers.splice(0)) dispose()
  if (originalDevices) Object.defineProperty(navigator, 'mediaDevices', originalDevices); else Reflect.deleteProperty(navigator, 'mediaDevices')
  if (originalOnline) Object.defineProperty(navigator, 'onLine', originalOnline); else Reflect.deleteProperty(navigator, 'onLine')
})
function mount(path = mediaCaptureRoute({ kind: 'item', id: 'owner' })) {
  const client = createQueryClient(), url = new URL(path, 'http://homebox.test')
  const router = createMemoryRouter([{ path: '*', element: <App /> }], { initialEntries: [{ pathname: url.pathname, search: url.search, hash: url.hash }] })
  const view = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  disposers.push(() => { view.unmount(); router.dispose(); client.clear() })
  return { client, router }
}

it('waits for a completed session before exposing a camera gesture and explains the unsaved state', async () => {
  let finish!: (value: auth.Admin) => void
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(new Promise((resolve) => { finish = resolve }))
  mount()
  expect(await screen.findByText(messages.capture.checking)).toBeVisible()
  expect(fetchMediaRecoveryStatus).not.toHaveBeenCalled()
  expect(screen.queryByRole('button', { name: messages.scan.cameraStart })).not.toBeInTheDocument()
  expect(acquire).not.toHaveBeenCalled()
  act(() => { finish(admin) })
  expect(await screen.findByRole('button', { name: messages.scan.cameraStart })).toBeEnabled()
  expect(screen.getByText(messages.capture.unsavedHelp)).toBeVisible()
  expect(screen.getByText(messages.capture.ownerHelp)).toBeVisible()
  expect(acquire).not.toHaveBeenCalled()
  act(() => { notifySessionCleared() })
  expect(await screen.findByText(messages.capture.sessionCleared)).toBeVisible()
  expect(screen.queryByRole('button', { name: messages.scan.cameraStart })).not.toBeInTheDocument()
  expect(acquire).not.toHaveBeenCalled()
})

it('checks the exact location only on request and removes the old label on failed refresh', async () => {
  const scope = { kind: 'location', id: 'room' } as const
  vi.mocked(readMediaOwner).mockResolvedValueOnce(location).mockRejectedValueOnce(new ApiError('NOT_FOUND'))
  mount(mediaCaptureRoute(scope))
  const check = await screen.findByRole('button', { name: messages.capture.checkOwner })
  expect(readMediaOwner).not.toHaveBeenCalled()
  fireEvent.click(check)
  expect(await screen.findByText('"Room" ("ROOM")')).toBeVisible()
  expect(readMediaOwner).toHaveBeenCalledWith(scope, expect.any(AbortSignal))
  fireEvent.click(check)
  expect(await screen.findByText(messages.capture.ownerMissing)).toBeVisible()
  expect(screen.queryByText('"Room" ("ROOM")')).not.toBeInTheDocument()
  expect(acquire).not.toHaveBeenCalled()
})

it('shows the Unit asset code instead of a parent Item label and clears it on logout', async () => {
  vi.mocked(readMediaOwner).mockResolvedValueOnce({ kind: 'unit', value: { id: 'unit', item_id: 'parent', revision: 3,
    location_id: null, asset_code: 'UNIT-1', status: 'stored', serial_number: null, notes: 'private notes' } })
  mount(mediaCaptureRoute({ kind: 'unit', id: 'unit' }))
  fireEvent.click(await screen.findByRole('button', { name: messages.capture.checkOwner }))
  expect(await screen.findByText('"UNIT-1"')).toBeVisible()
  expect(document.body).not.toHaveTextContent('private notes')
  act(() => { notifySessionCleared() })
  expect(screen.queryByText('"UNIT-1"')).not.toBeInTheDocument()
  expect(screen.queryByRole('link', { name: messages.capture.back })).not.toBeInTheDocument()
})

it('discards the capture view when the owner read requires a password change', async () => {
  vi.mocked(readMediaOwner).mockRejectedValueOnce(new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }))
  const path = mediaCaptureRoute({ kind: 'item', id: 'owner' })
  const { router } = mount(path)
  fireEvent.click(await screen.findByRole('button', { name: messages.capture.checkOwner }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/settings/account'))
  expect(router.state.location.state).toEqual({ returnTo: path })
  expect(screen.queryByRole('button', { name: messages.scan.cameraStart })).not.toBeInTheDocument()
})

it('aborts an offline owner check and ignores a late result without automatic retry', async () => {
  let finish!: (value: typeof location) => void
  vi.mocked(readMediaOwner).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  mount(mediaCaptureRoute({ kind: 'location', id: 'room' }))
  fireEvent.click(await screen.findByRole('button', { name: messages.capture.checkOwner }))
  expect(screen.getByText(messages.capture.checkingOwner)).toBeVisible()
  const signal = vi.mocked(readMediaOwner).mock.calls[0]![1]
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  act(() => { window.dispatchEvent(new Event('offline')) })
  expect(signal.aborted).toBe(true)
  await act(async () => { finish(location) })
  expect(screen.queryByText('"Room" ("ROOM")')).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: messages.scan.cameraStart })).toBeEnabled()
  expect(readMediaOwner).toHaveBeenCalledTimes(1)
})

it('retains an exact owner only as a validated scope and never accepts draft data in the route', async () => {
  const id = 'item/\0😀', path = mediaCaptureRoute({ kind: 'item', id })
  mount(path)
  expect(await screen.findByText(quoteExactText(id))).toBeVisible()
  expect(screen.getByRole('link', { name: messages.capture.back })).toHaveAttribute('href', expect.stringContaining('owner_id='))
  expect(acquire).not.toHaveBeenCalled()
  for (const dispose of disposers.splice(0)) dispose()
  vi.mocked(fetchMediaRecoveryStatus).mockClear()
  mount(`${path}&description=private`)
  expect(await screen.findByText(messages.capture.invalidRoute)).toBeVisible()
  expect(fetchMediaRecoveryStatus).not.toHaveBeenCalled()
  expect(screen.queryByRole('button', { name: messages.scan.cameraStart })).not.toBeInTheDocument()
})

it.each([
  { error: new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }), target: '/login', notice: 'expired' },
  { error: new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }), target: '/settings/account', notice: undefined },
])('returns to only the validated owner scope after session transition: $target', async ({ error, target, notice }) => {
  vi.mocked(auth.fetchAdmin).mockRejectedValue(error)
  const path = mediaCaptureRoute({ kind: 'location', id: 'room/\0😀' }), { router } = mount(path)
  await waitFor(() => expect(router.state.location.pathname).toBe(target))
  expect(router.state.location.state).toEqual({ ...(notice ? { notice } : {}), returnTo: path })
  expect(fetchMediaRecoveryStatus).not.toHaveBeenCalled()
  expect(acquire).not.toHaveBeenCalled()
})

it.each([
  { phase: 'unavailable', failure: 'storage-unavailable', warning: messages.capture.storageOff },
  { phase: 'blocked', failure: 'staging-unproven', warning: messages.capture.storageBlocked },
  { phase: 'stopped', failure: '', warning: messages.capture.storageBlocked },
] as const)('keeps local capture available when storage is $phase', async ({ phase, failure, warning }) => {
  vi.mocked(fetchMediaRecoveryStatus).mockResolvedValueOnce({ phase, failure, saturated: false, completed: 0 })
  mount()
  expect(await screen.findByText(warning)).toBeVisible()
  expect(screen.getByText(messages.capture.localOnly)).toBeVisible()
  expect(screen.getByRole('button', { name: messages.scan.cameraStart })).toBeEnabled()
  expect(screen.getByLabelText(messages.capture.fileInput)).toBeEnabled()
  expect(readMediaOwner).not.toHaveBeenCalled()
  expect(acquire).not.toHaveBeenCalled()
})

it.each(['idle', 'queued', 'running'] as const)('distinguishes an unreadable status from disabled storage and rechecks only storage: %s', async phase => {
  vi.mocked(fetchMediaRecoveryStatus).mockRejectedValueOnce(new Error('private detail'))
    .mockResolvedValueOnce({ phase, failure: '', saturated: false, completed: 0 })
  mount()
  expect(await screen.findByText(messages.capture.storageUnknown)).toBeVisible()
  expect(document.body).not.toHaveTextContent('private detail')
  expect(fetchMediaRecoveryStatus).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: messages.capture.checkStorage }))
  await waitFor(() => expect(screen.queryByText(messages.capture.localOnly)).not.toBeInTheDocument())
  expect(fetchMediaRecoveryStatus).toHaveBeenCalledTimes(2)
  expect(screen.getByRole('button', { name: messages.scan.cameraStart })).toBeEnabled()
  expect(readMediaOwner).not.toHaveBeenCalled()
  expect(acquire).not.toHaveBeenCalled()
})

it.each([
  { error: new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }), target: '/login' },
  { error: new ApiError('PASSWORD_CHANGE_REQUIRED', { status: 403 }), target: '/settings/account' },
])('clears capture when a storage read requires $target', async ({ error, target }) => {
  vi.mocked(fetchMediaRecoveryStatus).mockRejectedValueOnce(error)
  const { router } = mount()
  await waitFor(() => expect(router.state.location.pathname).toBe(target))
  expect(screen.queryByRole('button', { name: messages.scan.cameraStart })).not.toBeInTheDocument()
  expect(screen.queryByText(messages.capture.storageUnknown)).not.toBeInTheDocument()
})

it('ignores a late storage response after a delivered logout', async () => {
  let finish!: () => void
  vi.mocked(fetchMediaRecoveryStatus).mockImplementationOnce(() => new Promise(resolve => {
    finish = () => resolve({ phase: 'blocked', failure: 'object-unproven', completed: 0, saturated: false })
  }))
  mount()
  expect(await screen.findByText(messages.capture.checkingStorage)).toBeVisible()
  expect(screen.getByRole('button', { name: messages.capture.checkStorage })).toBeDisabled()
  expect(screen.getByRole('button', { name: messages.scan.cameraStart })).toBeEnabled()
  act(() => { notifySessionCleared() })
  await act(async () => { finish() })
  expect(await screen.findByText(messages.capture.sessionCleared)).toBeVisible()
  expect(screen.queryByText(messages.capture.storageBlocked)).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: messages.scan.cameraStart })).not.toBeInTheDocument()
})
