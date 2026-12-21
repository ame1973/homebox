import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, MemoryRouter, RouterProvider } from 'react-router'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import App from '@/App'
import * as auth from '@/lib/api/auth'
import { messages } from '@/lib/messages'
import { createQueryClient } from '@/lib/query'
import { holdingRestore } from '@/features/holdings/restore-messages'
import { locationRestore } from '@/features/locations/session-messages'

vi.mock('@/features/scan/scan-page', () => ({ default: () => <p>Private scan content</p> }))
vi.mock('@/features/capture/capture-page', () => ({ default: () => <p>Private capture content</p> }))
vi.mock('@/features/catalog/catalog-page', () => ({ default: () => <p>Private Item draft and candidates</p> }))
vi.mock('@/features/holdings/holding-page', () => ({ default: () => <p>Private holdings and review</p>, UnitAlias: () => <p>Private holdings and review</p> }))
vi.mock('@/features/locations/locations-page', () => ({ default: ({ restored }: { restored?: boolean }) => <p>{restored ? 'Location explicitly restored' : 'Private location content'}</p>, LocationAlias: () => <p>Private location content</p> }))
vi.mock('@/lib/api/auth', async (original) => ({ ...await original<typeof import('@/lib/api/auth')>(), fetchAdmin: vi.fn() }))
const disposers: (() => void)[] = []
beforeAll(async () => { await Promise.all([import('@/features/scan/scan-page'), import('@/features/capture/capture-page'), import('@/features/catalog/catalog-page'), import('@/features/holdings/holding-page'), import('@/features/locations/locations-page'), import('@/lib/settings-navigation')]) })
beforeEach(() => { vi.mocked(auth.fetchAdmin).mockReset().mockResolvedValue({ id: 'owner', username: 'owner', revision: 1, must_change_password: false }) })
afterEach(() => { for (const dispose of disposers.splice(0)) dispose() })

it('suspends ordinary Item creation and its private candidates before BFCache restoration', async () => {
  const client = createQueryClient()
  client.setQueryData(['private', 'cached'], 'private candidate')
  const view = render(<QueryClientProvider client={client}><MemoryRouter initialEntries={['/items/new']}><App /></MemoryRouter></QueryClientProvider>)
  disposers.push(() => { view.unmount(); client.clear() })
  expect(await screen.findByText('Private Item draft and candidates')).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(screen.getByRole('heading', { name: messages.catalog.restorePageTitle })).toBeVisible()
  expect(screen.getByText(messages.catalog.restorePageHelp)).toBeVisible()
  expect(screen.queryByText('Private Item draft and candidates')).not.toBeInTheDocument()
  expect(client.getQueryData(['private', 'cached'])).toBeUndefined()
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  await waitFor(() => expect(auth.fetchAdmin).toHaveBeenCalledOnce())
  await userEvent.setup().click(await screen.findByRole('button', { name: messages.scan.restoreContinue }))
  expect(await screen.findByText('Private Item draft and candidates')).toBeVisible()
})

it.each([
  '/items/new/holdings', '/items/item/units/new',
  '/items/item/stock/receive?location=target', '/items/item/stock/consume',
  '/items/item/stock/transfer', '/items/item/stock/adjust',
  '/units/unit', '/units/unit/edit', '/units/unit/move', '/units/unit/status', '/u/unit',
  '/ITEMS/item/HOLDINGS///', '/items/item/stock/receive?location=target&invalid=private',
])('suspends the holding route %s and requires a fresh session', async (path) => {
  const client = createQueryClient()
  client.setQueryData(['private', 'cached'], 'private holding')
  const view = render(<QueryClientProvider client={client}><MemoryRouter initialEntries={[path]}><App /></MemoryRouter></QueryClientProvider>)
  disposers.push(() => { view.unmount(); client.clear() })
  expect(await screen.findByText('Private holdings and review')).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(screen.getByRole('heading', { name: holdingRestore.title })).toBeVisible()
  expect(screen.getByText(holdingRestore.help)).toBeVisible()
  expect(screen.queryByText('Private holdings and review')).not.toBeInTheDocument()
  expect(client.getQueryData(['private', 'cached'])).toBeUndefined()
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  await waitFor(() => expect(auth.fetchAdmin).toHaveBeenCalledOnce())
  await userEvent.setup().click(await screen.findByRole('button', { name: messages.scan.restoreContinue }))
  expect(await screen.findByText('Private holdings and review')).toBeVisible()
})

it.each([
  '/locations', '/locations/new?parent=room', '/locations/room', '/locations/new/view',
  '/locations/room/edit', '/LOCATIONS/room///', '/locations/new?parent=room&private=secret',
])('suspends the whole location route %s before restoration', async (path) => {
  const client = createQueryClient()
  client.setQueryData(['private', 'cached'], 'private location')
  const view = render(<QueryClientProvider client={client}><MemoryRouter initialEntries={[path]}><App /></MemoryRouter></QueryClientProvider>)
  disposers.push(() => { view.unmount(); client.clear() })
  expect(await screen.findByText('Private location content')).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(screen.getByRole('heading', { name: locationRestore.title })).toBeVisible()
  expect(screen.getByText(locationRestore.help)).toBeVisible()
  expect(screen.queryByText('Private location content')).not.toBeInTheDocument()
  expect(client.getQueryData(['private', 'cached'])).toBeUndefined()
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  await waitFor(() => expect(auth.fetchAdmin).toHaveBeenCalledOnce())
  await userEvent.setup().click(await screen.findByRole('button', { name: messages.scan.restoreContinue }))
  expect(await screen.findByText('Location explicitly restored')).toBeVisible()
})

it('does not carry a location restoration flag across later SPA navigation and Back', async () => {
  const client = createQueryClient()
  const router = createMemoryRouter([{ path: '*', element: <App /> }], { initialEntries: ['/locations/room'] })
  const view = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  disposers.push(() => { view.unmount(); router.dispose(); client.clear() })
  expect(await screen.findByText('Private location content')).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  await userEvent.setup().click(await screen.findByRole('button', { name: messages.scan.restoreContinue }))
  expect(await screen.findByText('Location explicitly restored')).toBeVisible()
  await act(async () => { await router.navigate('/locations/other') })
  expect(await screen.findByText('Private location content')).toBeVisible()
  await act(async () => { await router.navigate(-1) })
  expect(await screen.findByText('Private location content')).toBeVisible()
  expect(screen.queryByText('Location explicitly restored')).not.toBeInTheDocument()
})

it('redacts a capture screen before BFCache and requires a fresh session before continuing', async () => {
  const client = createQueryClient()
  client.setQueryData(['private', 'cached'], 'private capture')
  const path = '/photos/capture?owner_type=item&owner_id=object'
  const view = render(<QueryClientProvider client={client}><MemoryRouter initialEntries={[path]}><App /></MemoryRouter></QueryClientProvider>)
  disposers.push(() => { view.unmount(); client.clear() })
  expect(await screen.findByText('Private capture content')).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(screen.getByRole('heading', { name: messages.capture.restoreTitle })).toBeVisible()
  expect(screen.getByText(messages.capture.restoreHelp)).toBeVisible()
  expect(screen.queryByText('Private capture content')).not.toBeInTheDocument()
  expect(client.getQueryData(['private', 'cached'])).toBeUndefined()
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  await waitFor(() => expect(auth.fetchAdmin).toHaveBeenCalledOnce())
  await userEvent.setup().click(await screen.findByRole('button', { name: messages.scan.restoreContinue }))
  expect(await screen.findByText('Private capture content')).toBeVisible()
})

it('does not resume a suspended scan screen on a non-persisted pageshow', async () => {
  const client = createQueryClient()
  client.setQueryData(['private', 'cached'], 'private cache')
  const view = render(<QueryClientProvider client={client}><MemoryRouter initialEntries={['/scan']}><App /></MemoryRouter></QueryClientProvider>)
  disposers.push(() => { view.unmount(); client.clear() })
  expect(await screen.findByText('Private scan content')).toBeVisible()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })) })
  expect(screen.getByText(messages.scan.restoreWaiting)).toBeVisible()
  expect(screen.queryByText('Private scan content')).not.toBeInTheDocument()
  expect(client.getQueryData(['private', 'cached'])).toBeUndefined()
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: false })) })
  expect(screen.getByText(messages.scan.restoreWaiting)).toBeVisible()
  expect(auth.fetchAdmin).not.toHaveBeenCalled()
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  await waitFor(() => expect(auth.fetchAdmin).toHaveBeenCalledOnce())
  await userEvent.setup().click(await screen.findByRole('button', { name: messages.scan.restoreContinue }))
  expect(await screen.findByText('Private scan content')).toBeVisible()
  expect(screen.getByRole('main')).toHaveFocus()
})
