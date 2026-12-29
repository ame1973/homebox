import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter } from 'react-router'
import { RouterProvider } from 'react-router/dom'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeAll, beforeEach, expect, it, vi } from 'vitest'
import App from '@/App'
import * as auth from '@/lib/api/auth'
import type { Item } from '@/lib/api/catalog'
import { ApiError } from '@/lib/api/client'
import { messages } from '@/lib/messages'
import { createQueryClient } from '@/lib/query'
import { readBarcodeHandoff } from '@/lib/scan-handoff'
import * as native from '@/lib/scan-native'
import { quoteExactText } from '@/lib/text-literal'
import { notifySessionCleared } from '@/lib/session-lifecycle'
import * as model from './barcode-model'
import { unitLookup } from './unit-lookup-messages'
import { fetchUnitIdentifierPage, type UnitIdentifierMatch } from '@/lib/api/unit-identifiers'
import { fetchLocationsPage } from '@/lib/api/locations'

vi.mock('@/lib/api/locations', async (original) => ({ ...await original<typeof import('@/lib/api/locations')>(), fetchLocationsPage: vi.fn() }))

vi.mock('@/lib/api/unit-identifiers', () => ({ fetchUnitIdentifierPage: vi.fn() }))

vi.mock('@/lib/api/auth', async (original) => ({ ...await original<typeof import('@/lib/api/auth')>(), fetchAdmin: vi.fn(), fetchCSRF: vi.fn() }))
vi.mock('./barcode-model', async (original) => ({ ...await original<typeof import('./barcode-model')>(), readBarcodeChoices: vi.fn() }))

const text = messages.scan, catalog = messages.catalog
const item = (id: string, name: string, status: Item['status'] = 'active'): Item => ({ id, name, status, revision: 3, tracking_mode: 'individual', unit_code: 'pcs', category_id: null,
  brand: null, model: '', description: '', notes: '', base_unit: 'pcs', scale_factor: 1 })
const choice = (barcodeID: string, owner: Item, value = '036000291452') => ({ barcode: { barcode_id: barcodeID, item_id: owner.id, normalized_value: value, symbology: 'UPC_A' as const }, item: owner })
const disposers: (() => void)[] = []
const owner = item('item', 'First item'), legacy = item('legacy/item\0😀', 'Archived item', 'archived')

beforeAll(async () => { await Promise.all([import('./scan-page'), import('@/features/auth/account-page')]) })
beforeEach(() => {
  vi.clearAllMocks()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  vi.mocked(auth.fetchAdmin).mockReset().mockResolvedValue({ id: 'admin', username: 'owner', must_change_password: false, revision: 2 })
  vi.mocked(model.readBarcodeChoices).mockReset().mockResolvedValue({ matches: [], next_cursor: null })
  vi.mocked(auth.fetchCSRF).mockReset().mockResolvedValue('C'.repeat(43))
  vi.mocked(fetchUnitIdentifierPage).mockReset().mockResolvedValue({ data: [], next_cursor: null })
  vi.mocked(fetchLocationsPage).mockReset().mockResolvedValue({ data: [], next_cursor: null })
})
afterEach(() => { for (const dispose of disposers.splice(0)) dispose() })
function mount(path = '/scan') {
  const client = createQueryClient(), url = new URL(path, 'http://homebox.test')
  const router = createMemoryRouter([{ path: '*', element: <App /> }], { initialEntries: [{ pathname: url.pathname, search: url.search, hash: url.hash }] })
  const view = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  disposers.push(() => { view.unmount(); router.dispose(); client.clear() })
  return { client, router }
}
async function ready() {
  const input = await screen.findByRole('textbox', { name: text.input })
  await waitFor(() => expect(screen.getByRole('button', { name: text.search })).toBeEnabled())
  return input
}
async function search(value = '036000291452') {
  fireEvent.change(await ready(), { target: { value } })
  await userEvent.setup().click(screen.getByRole('button', { name: text.search }))
}

const match: UnitIdentifierMatch = { item_name: 'Matched owner', item_id: 'item', unit_id: 'a', item_status: 'active',
  unit_status: 'stored', location_id: null, serial_number_match: true, asset_code_match: false }
async function enterIdentifier(value: string) {
  await ready()
  fireEvent.click(screen.getByRole('button', { name: unitLookup.open }))
  const input = screen.getByLabelText(unitLookup.input)
  fireEvent.change(input, { target: { value } })
  return { input, submit: screen.getByRole('button', { name: unitLookup.search }) }
}

it('keeps exact serial text private and reports both kinds of evidence without linking unsafe IDs', async () => {
  const { router, client } = mount()
  const value = ' 0001\r\nΩ '
  const { input, submit } = await enterIdentifier(JSON.stringify(value))
  fireEvent.click(screen.getByLabelText(unitLookup.json))
  expect(auth.fetchCSRF).not.toHaveBeenCalled()
  vi.mocked(fetchUnitIdentifierPage).mockResolvedValueOnce({ data: [{ ...match, unit_id: 'legacy/id', asset_code_match: true, unit_status: 'disposed' }], next_cursor: null })
  fireEvent.click(submit)
  expect(await screen.findByText(unitLookup.unavailable)).toBeVisible()
  expect(screen.getByText(`${unitLookup.asset}、${unitLookup.serial}`)).toBeVisible()
  expect(screen.getByText(/Matched owner/)).toBeVisible()
  expect(screen.queryByRole('link', { name: new RegExp(text.nativeOpenUnit) })).not.toBeInTheDocument()
  expect(fetchUnitIdentifierPage).toHaveBeenCalledWith({ value, limit: 20 }, expect.objectContaining({ csrfToken: 'C'.repeat(43) }))
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
  expect(JSON.stringify([router.state.location, client.getQueryCache().getAll().map(q => q.queryKey)])).not.toContain('0001')
  act(() => { notifySessionCleared() })
  expect(input).not.toBeInTheDocument()
  expect(screen.queryByText(/Matched owner/)).not.toBeInTheDocument()
})

it('links only the addressable photo owner in each match and drops the links on edit', async () => {
  mount()
  const { input, submit } = await enterIdentifier('001')
  vi.mocked(fetchUnitIdentifierPage).mockResolvedValueOnce({ data: [
    { ...match, unit_id: 'a 1', item_id: 'legacy%2Fitem' },
    { ...match, unit_id: 'legacy/unit', item_id: '新 2' },
  ], next_cursor: null })
  fireEvent.click(submit)
  const region = within(await screen.findByRole('region', { name: unitLookup.results }))
  const unit = region.getByRole('link', { name: `${unitLookup.unitPhotos}："a 1"` })
  const item = region.getByRole('link', { name: `${unitLookup.itemPhotos}："新 2"` })
  expect(unit).toHaveAttribute('href', '/photos?owner_type=unit&owner_id=a+1')
  expect(item).toHaveAttribute('href', '/photos?owner_type=item&owner_id=%E6%96%B0+2')
  expect(region.getAllByRole('link')).toHaveLength(3)
  fireEvent.change(input, { target: { value: '002' } })
  expect(unit).not.toBeInTheDocument()
  expect(item).not.toBeInTheDocument()
})

it('refreshes the selected identifier page with one tree and distinguishes missing from unknown placement', async () => {
  mount()
  const { submit } = await enterIdentifier('001')
  const second = { ...match, unit_id: 'b', location_id: 'missing' }
  vi.mocked(fetchUnitIdentifierPage).mockResolvedValueOnce({ data: [match], next_cursor: 'second' })
    .mockResolvedValueOnce({ data: [second], next_cursor: null })
    .mockResolvedValueOnce({ data: [second, { ...match, unit_id: 'c' }], next_cursor: null })
  fireEvent.click(submit)
  fireEvent.click(await screen.findByText(unitLookup.next))
  await screen.findByText(/missing/)
  expect(fetchLocationsPage).not.toHaveBeenCalled()
  fireEvent.click(screen.getByText(unitLookup.showPaths))
  expect(await screen.findByText(unitLookup.missingPath)).toBeVisible()
  expect(screen.getByText(new RegExp(messages.holdings.unknownLocation))).toBeVisible()
  expect(fetchLocationsPage).toHaveBeenCalledOnce()
  expect(vi.mocked(fetchUnitIdentifierPage).mock.calls[2]![0]).toEqual({ value: '001', cursor: 'second', limit: 20 })
  fireEvent.click(screen.getByText(catalog.previousPage))
  expect(await screen.findByText(unitLookup.empty)).toBeVisible()
  expect(screen.queryByText(unitLookup.pathsHelp)).not.toBeInTheDocument()
  expect(fetchLocationsPage).toHaveBeenCalledOnce()
})

it('aborts the location read before another identifier POST when input is edited', async () => {
  mount()
  const { input, submit } = await enterIdentifier('001')
  vi.mocked(fetchUnitIdentifierPage).mockResolvedValueOnce({ data: [match], next_cursor: null })
  let finish!: () => void
  vi.mocked(fetchLocationsPage).mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve({ data: [], next_cursor: null }) }))
  fireEvent.click(submit)
  fireEvent.click(await screen.findByText(unitLookup.showPaths))
  fireEvent.change(input, { target: { value: '002' } })
  expect(vi.mocked(fetchLocationsPage).mock.calls[0]![1].aborted).toBe(true)
  await act(async () => { finish() })
  expect(fetchUnitIdentifierPage).toHaveBeenCalledOnce()
  expect(auth.fetchCSRF).toHaveBeenCalledOnce()
  expect(screen.queryByText(/Matched owner/)).not.toBeInTheDocument()
})

it('clears the search on a denied location read without sending the identifier again', async () => {
  const { router } = mount()
  const { submit } = await enterIdentifier('private serial')
  vi.mocked(fetchUnitIdentifierPage).mockResolvedValueOnce({ data: [match], next_cursor: null })
  vi.mocked(fetchLocationsPage).mockRejectedValueOnce(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  fireEvent.click(submit)
  fireEvent.click(await screen.findByText(unitLookup.showPaths))
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(router.state.location.state).toEqual({ notice: 'expired', returnTo: '/scan' })
  expect(fetchUnitIdentifierPage).toHaveBeenCalledOnce()
})

it('checks live page boundaries and never reuses a cursor after editing', async () => {
  mount()
  const { input, submit } = await enterIdentifier('001')
  vi.mocked(fetchUnitIdentifierPage).mockResolvedValueOnce({ data: [match], next_cursor: 'cursor' })
    .mockResolvedValueOnce({ data: [{ ...match, unit_id: 'b' }], next_cursor: null })
    .mockResolvedValueOnce({ data: [match], next_cursor: 'cursor' })
    .mockResolvedValueOnce({ data: [match], next_cursor: null })
  fireEvent.click(submit)
  fireEvent.click(await screen.findByText(unitLookup.next))
  expect(await screen.findByRole('link', { name: `${text.nativeOpenUnit}："b"` })).toHaveAttribute('href', '/units/b')
  fireEvent.click(screen.getByText(catalog.previousPage))
  fireEvent.click(await screen.findByText(unitLookup.next))
  expect(await screen.findByRole('alert')).toBeVisible()
  expect(screen.queryByText(/Matched owner/)).not.toBeInTheDocument()
  fireEvent.change(input, { target: { value: '002' } })
  fireEvent.click(submit)
  expect(await screen.findByText(unitLookup.empty)).toBeVisible()
  expect(vi.mocked(fetchUnitIdentifierPage).mock.calls.map(([body]) => body.cursor)).toEqual([undefined, 'cursor', undefined, 'cursor', undefined])
})

it('rejects invalid identifiers locally and aborts late results when hidden', async () => {
  mount()
  const { input, submit } = await enterIdentifier('a'.repeat(10001))
  fireEvent.click(submit)
  expect(screen.getByText(unitLookup.invalid)).toBeVisible()
  expect(auth.fetchCSRF).not.toHaveBeenCalled()
  let finish!: () => void
  vi.mocked(fetchUnitIdentifierPage).mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve({ data: [match], next_cursor: null }) }))
  fireEvent.change(input, { target: { value: 'secret' } })
  fireEvent.click(submit)
  await waitFor(() => expect(fetchUnitIdentifierPage).toHaveBeenCalledOnce())
  const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
  try { fireEvent(document, new Event('visibilitychange')) } finally { visibility.mockRestore() }
  expect(vi.mocked(fetchUnitIdentifierPage).mock.calls[0]![1].signal.aborted).toBe(true)
  await act(async () => { finish() })
  expect(input).toHaveValue('')
  expect(screen.queryByText(/Matched owner/)).not.toBeInTheDocument()
})

it('returns only the scan route to login after a denied identifier read', async () => {
  const { router } = mount()
  const { submit } = await enterIdentifier('private identifier')
  vi.mocked(fetchUnitIdentifierPage).mockRejectedValueOnce(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  fireEvent.click(submit)
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(router.state.location.state).toEqual({ notice: 'expired', returnTo: '/scan' })
})

it('withholds the camera until a completed session and never opens it automatically', async () => {
  let finish!: (admin: auth.Admin) => void
  vi.mocked(auth.fetchAdmin).mockReturnValueOnce(new Promise((resolve) => { finish = resolve }))
  const original = Object.getOwnPropertyDescriptor(navigator, 'mediaDevices'), acquire = vi.fn()
  Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: { getUserMedia: acquire } })
  try {
    mount()
    expect(await screen.findByText(text.checking)).toBeVisible()
    expect(screen.queryByRole('button', { name: text.cameraStart })).not.toBeInTheDocument()
    act(() => { finish({ id: 'admin', username: 'owner', must_change_password: false, revision: 2 }) })
    expect(await screen.findByRole('button', { name: text.cameraStart })).toBeEnabled()
    expect(acquire).not.toHaveBeenCalled()
    act(() => { notifySessionCleared() })
    expect(await screen.findByText(text.sessionClearedHelp)).toBeVisible()
    expect(screen.queryByRole('button', { name: text.cameraStart })).not.toBeInTheDocument()
    expect(acquire).not.toHaveBeenCalled()
  } finally {
    if (original) Object.defineProperty(navigator, 'mediaDevices', original)
    else Reflect.deleteProperty(navigator, 'mediaDevices')
  }
})

it('uses a chosen exact native result only as a new explicitly submitted lookup', async () => {
  const device = Object.getOwnPropertyDescriptor(navigator, 'mediaDevices'), source = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'srcObject')
  class Track extends EventTarget {
    readonly kind = 'video'
    readyState: 'live' | 'ended' = 'live'
    enabled = true
    muted = false
    stop() { this.readyState = 'ended' }
    getCapabilities() { return {} }
  }
  const track = new Track(), stream = Object.assign(new EventTarget(), { getTracks: () => [track], getVideoTracks: () => [track] }) as unknown as MediaStream
  Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: { getUserMedia: vi.fn().mockResolvedValue(stream) } })
  Object.defineProperty(HTMLMediaElement.prototype, 'srcObject', { configurable: true, writable: true, value: null })
  vi.stubGlobal('isSecureContext', true)
  const spies = [vi.spyOn(HTMLMediaElement.prototype, 'readyState', 'get').mockReturnValue(2), vi.spyOn(HTMLMediaElement.prototype, 'paused', 'get').mockReturnValue(false), vi.spyOn(HTMLVideoElement.prototype, 'videoWidth', 'get').mockReturnValue(640),
    vi.spyOn(HTMLVideoElement.prototype, 'videoHeight', 'get').mockReturnValue(480), vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(),
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {}), vi.spyOn(native, 'createNativeBarcodeDecoder').mockResolvedValue({
      formats: ['UPC_A'], detect: vi.fn().mockResolvedValue([{ format: 'UPC_A', rawValue: '\0é\r\n001' }]),
    })]
  try {
    mount()
    await search('previous')
    await screen.findByRole('heading', { name: text.empty })
    await userEvent.setup().click(screen.getByRole('button', { name: text.cameraStart }))
    const results = await screen.findByRole('list', { name: text.nativeResults })
    expect(track.readyState).toBe('ended')
    expect(model.readBarcodeChoices).toHaveBeenCalledTimes(1)
    await userEvent.setup().click(within(results).getByRole('button', { name: text.nativeUse }))
    const input = screen.getByRole('textbox', { name: text.input })
    expect(input).toHaveFocus()
    expect(input).toHaveValue(quoteExactText('\0é\r\n001'))
    expect(screen.getByRole('combobox', { name: text.inputFormat })).toHaveValue('json')
    expect(screen.getByRole('combobox', { name: text.symbology })).toHaveValue('UPC_A')
    expect(screen.queryByRole('heading', { name: text.empty })).not.toBeInTheDocument()
    expect(model.readBarcodeChoices).toHaveBeenCalledTimes(1)
    await userEvent.setup().click(screen.getByRole('button', { name: text.search }))
    await screen.findByRole('heading', { name: text.empty })
    expect(model.readBarcodeChoices).toHaveBeenLastCalledWith({ value: '\0é\r\n001', symbology: 'UPC_A' }, expect.any(AbortSignal))
  } finally {
    for (const restore of spies) restore.mockRestore()
    vi.unstubAllGlobals()
    if (device) Object.defineProperty(navigator, 'mediaDevices', device); else Reflect.deleteProperty(navigator, 'mediaDevices')
    if (source) Object.defineProperty(HTMLMediaElement.prototype, 'srcObject', source); else Reflect.deleteProperty(HTMLMediaElement.prototype, 'srcObject')
  }
})

it('shows actual shared Item choices, including archived and path-unaddressable owners, without writes', async () => {
  vi.mocked(model.readBarcodeChoices).mockResolvedValueOnce({ matches: [choice('barcode-1', owner), choice('barcode-2', legacy), choice('barcode-3', owner)], next_cursor: null })
  mount()
  const input = await ready()
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
  fireEvent.change(input, { target: { value: '036000291452' } })
  await userEvent.setup().selectOptions(screen.getByRole('combobox', { name: text.symbology }), 'UPC_A')
  await userEvent.setup().click(screen.getByRole('button', { name: text.search }))
  const legacyHeading = await screen.findByRole('heading', { name: JSON.stringify(legacy.name) })
  expect(legacyHeading).toBeVisible()
  expect(model.readBarcodeChoices).toHaveBeenCalledExactlyOnceWith({ value: '036000291452', symbology: 'UPC_A' }, expect.any(AbortSignal))
  const results = screen.getByRole('list', { name: text.results })
  expect(within(results).getAllByRole('listitem')).toHaveLength(3)
  expect(screen.getByText(`${catalog.pageCount}3`)).toHaveAttribute('role', 'status')
  expect(within(results).getAllByRole('link', { name: /開啟物品資料/ })).toHaveLength(2)
  expect(within(results).getAllByRole('link', { name: /開啟物品資料/ })[0]).toHaveAttribute('href', '/items/item')
  const holdings = within(results).getAllByRole('link', { name: new RegExp(`^${messages.holdings.nav}`) })
  expect(holdings).toHaveLength(2)
  expect(holdings[0]).toHaveAttribute('href', '/items/item/holdings')
  const photos = within(results).getAllByRole('link', { name: `${messages.media.nav}："First item" "item"` })
  expect(photos).toHaveLength(2)
  for (const link of photos) expect(link).toHaveAttribute('href', '/photos?owner_type=item&owner_id=item')
  expect(legacyHeading.closest('li')).not.toHaveTextContent(messages.media.nav)
  expect(legacyHeading.closest('li')).not.toHaveTextContent(messages.holdings.nav)
  expect(within(results).getByText(text.unavailableItem)).toBeVisible()
  expect(legacyHeading.closest('li')).toHaveTextContent(catalog.archived)
  expect(legacyHeading.closest('li')).toHaveTextContent(JSON.stringify(legacy.id))
  expect(screen.getByText(text.cameraUnavailable)).toBeVisible()
})

it('offers a manual label only for explicit QR input and keeps product lookup separate', async () => {
  const { router } = mount(), user = userEvent.setup()
  const input = await ready(), selector = screen.getByRole('combobox', { name: text.symbology })
  const url = `${window.location.origin}/l/new`
  fireEvent.change(input, { target: { value: url } })
  const label = () => screen.queryByRole('link', { name: text.nativeOpenLocation })
  expect(label()).toBeNull()
  await user.selectOptions(selector, 'QR_CODE')
  expect(label()).toHaveAttribute('href', '/locations/new/view')
  expect(router.state.location.pathname).toBe('/scan')
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: text.search }))
  await screen.findByRole('heading', { name: text.empty })
  expect(model.readBarcodeChoices).toHaveBeenCalledExactlyOnceWith({ value: url, symbology: 'QR_CODE' }, expect.any(AbortSignal))
  await user.selectOptions(selector, 'OTHER')
  expect(label()).toBeNull()
})

it('rejects unsafe manual QR text, keeps exact JSON identities and clears links on session loss', async () => {
  mount()
  const input = await ready(), user = userEvent.setup()
  await user.selectOptions(screen.getByRole('combobox', { name: text.symbology }), 'QR_CODE')
  await user.selectOptions(screen.getByRole('combobox', { name: text.inputFormat }), 'json')
  const url = `${window.location.origin}/u/device%2B1`
  const label = () => screen.queryByRole('link', { name: text.nativeOpenUnit })
  for (const value of ['https://outside.example/u/private', `${url}?next=1`, `${url}#section`, `${url}%252F`, `${url}\n`, 'x'.repeat(513)]) {
    fireEvent.change(input, { target: { value: JSON.stringify(value) } })
    expect(label()).toBeNull()
    expect(screen.getByText(text.nativeUntrustedQR)).toBeVisible()
  }
  fireEvent.change(input, { target: { value: JSON.stringify(url) } })
  expect(label()).toHaveAttribute('href', '/units/device%2B1')
  expect(screen.getByText('"device+1"')).toBeVisible()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  act(() => { window.dispatchEvent(new Event('offline')) })
  expect(label()).toBeNull()
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  act(() => { window.dispatchEvent(new Event('online')) })
  const resumed = await ready()
  expect(resumed).toHaveValue(JSON.stringify(url))
  expect(label()).toBeVisible()
  fireEvent.change(resumed, { target: { value: JSON.stringify(url).slice(0, -1) } })
  expect(label()).toBeNull()
  fireEvent.change(resumed, { target: { value: JSON.stringify(url) } })
  expect(label()).toBeVisible()
  act(() => { notifySessionCleared() })
  expect(label()).toBeNull()
  expect(screen.queryByText('"device+1"')).toBeNull()
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
})

it('preserves JSON-escaped controls and shows empty results without inventing inventory', async () => {
  mount()
  const input = await ready(), user = userEvent.setup()
  await user.selectOptions(screen.getByRole('combobox', { name: text.inputFormat }), 'json')
  fireEvent.change(input, { target: { value: '"\\u0000é\\r\\n001"' } })
  await user.click(screen.getByRole('button', { name: text.search }))
  expect(await screen.findByRole('heading', { name: text.empty })).toBeVisible()
  expect(model.readBarcodeChoices).toHaveBeenCalledExactlyOnceWith({ value: '\0é\r\n001' }, expect.any(AbortSignal))
  expect(screen.getByText(text.createHelp)).toBeVisible()
  expect(screen.getByRole('button', { name: text.create })).toBeEnabled()
  expect(screen.getByRole('region', { name: text.results })).toHaveTextContent(JSON.stringify('\0é\r\n001'))
})

it('accepts all 512 astral code points as fully escaped JSON', async () => {
  mount()
  const input = await ready(), user = userEvent.setup()
  await user.selectOptions(screen.getByRole('combobox', { name: text.inputFormat }), 'json')
  const escaped = `"${'\\ud83d\\ude00'.repeat(512)}"`
  expect(input).toHaveAttribute('maxlength', String(escaped.length))
  fireEvent.change(input, { target: { value: escaped } })
  await user.click(screen.getByRole('button', { name: text.search }))
  await screen.findByRole('heading', { name: text.empty })
  expect(model.readBarcodeChoices).toHaveBeenCalledExactlyOnceWith({ value: '😀'.repeat(512) }, expect.any(AbortSignal))
})

it('hands a first-page empty search to Item creation without putting the barcode in router state', async () => {
  const work = mount(), user = userEvent.setup()
  await ready()
  await user.selectOptions(screen.getByRole('combobox', { name: text.symbology }), 'UPC_A')
  fireEvent.change(screen.getByRole('textbox', { name: text.input }), { target: { value: '012345678905' } })
  await user.click(screen.getByRole('button', { name: text.search }))
  await screen.findByRole('heading', { name: text.empty })
  await user.click(screen.getByRole('button', { name: text.create }))
  await waitFor(() => expect(work.router.state.location.pathname).toBe('/items/new'))
  const state = work.router.state.location.state as { scanToken: string }
  expect(state.scanToken).toEqual(expect.any(String))
  expect(JSON.stringify(state)).not.toContain('012345678905')
  expect(readBarcodeHandoff(state.scanToken, '/items/new')).toEqual({ rawValue: '012345678905', symbology: 'UPC_A' })
})

it('rejects invalid text and JSON without querying and focuses the field', async () => {
  mount()
  const input = await ready(), user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: text.search }))
  expect(screen.getByText(text.invalid)).toBeVisible(); expect(input).toHaveFocus()
  await user.selectOptions(screen.getByRole('combobox', { name: text.inputFormat }), 'json')
  for (const raw of ['123', '"\\ud800"', '{"value":"001"}', '""', '"broken']) {
    fireEvent.change(input, { target: { value: raw } })
    await user.click(screen.getByRole('button', { name: text.search }))
    expect(screen.getByText(text.invalid)).toBeVisible()
  }
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
})

it('pages only on explicit actions and rejects a repeated identity across live pages', async () => {
  const first = Array.from({ length: 5 }, (_, index) => choice(`barcode-${index}`, item(`item-${index}`, `Item ${index}`)))
  vi.mocked(model.readBarcodeChoices).mockResolvedValueOnce({ matches: first, next_cursor: 'next' })
    .mockResolvedValueOnce({ matches: [first[0]!], next_cursor: null })
    .mockResolvedValueOnce({ matches: first, next_cursor: 'next' })
  mount(); await search()
  await screen.findByRole('heading', { name: JSON.stringify('Item 0') })
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: catalog.nextPage }))
  expect(await screen.findByText(text.changed)).toBeVisible()
  expect(screen.queryByRole('list', { name: text.results })).not.toBeInTheDocument()
  expect(model.readBarcodeChoices).toHaveBeenNthCalledWith(2, { value: '036000291452', cursor: 'next' }, expect.any(AbortSignal))
  await user.click(screen.getByRole('button', { name: text.reset }))
  expect(await screen.findByRole('heading', { name: JSON.stringify('Item 0') })).toBeVisible()
  expect(model.readBarcodeChoices).toHaveBeenCalledTimes(3)
})

it('rejects a cyclic continuation without offering the page for selection', async () => {
  const first = Array.from({ length: 5 }, (_, index) => choice(`first-${index}`, item(`first-${index}`, `First ${index}`)))
  const second = Array.from({ length: 5 }, (_, index) => choice(`second-${index}`, item(`second-${index}`, `Second ${index}`)))
  vi.mocked(model.readBarcodeChoices).mockResolvedValueOnce({ matches: first, next_cursor: 'cycle' }).mockResolvedValueOnce({ matches: second, next_cursor: 'cycle' })
  mount(); await search()
  await screen.findByRole('heading', { name: JSON.stringify('First 0') })
  await userEvent.setup().click(screen.getByRole('button', { name: catalog.nextPage }))
  expect(await screen.findByText(text.changed)).toBeVisible()
  expect(screen.queryByRole('list', { name: text.results })).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: catalog.nextPage })).toBeDisabled()
})

it('does not call an empty continuation page an entirely empty search', async () => {
  const first = Array.from({ length: 5 }, (_, index) => choice(`barcode-${index}`, item(`item-${index}`, `Item ${index}`)))
  vi.mocked(model.readBarcodeChoices).mockResolvedValueOnce({ matches: first, next_cursor: 'next' }).mockResolvedValueOnce({ matches: [], next_cursor: null })
  mount(); await search()
  await screen.findByRole('heading', { name: JSON.stringify('Item 0') })
  await userEvent.setup().click(screen.getByRole('button', { name: catalog.nextPage }))
  expect(await screen.findByRole('heading', { name: text.emptyPage })).toBeVisible()
  expect(screen.queryByRole('heading', { name: text.empty })).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: text.create })).not.toBeInTheDocument()
})

it('discards late results after the input changes and cancels the old read', async () => {
  let finish: ((value: model.BarcodeChoices) => void) | undefined, observed: AbortSignal | undefined
  vi.mocked(model.readBarcodeChoices).mockImplementationOnce((_query, signal) => {
    observed = signal
    return new Promise((resolve) => { finish = resolve })
  }).mockResolvedValueOnce({ matches: [], next_cursor: null })
  mount(); await search('old')
  await waitFor(() => expect(finish).toBeDefined())
  fireEvent.change(screen.getByRole('textbox', { name: text.input }), { target: { value: 'new' } })
  expect(observed?.aborted).toBe(true)
  await act(async () => { finish?.({ matches: [choice('late', owner, 'old')], next_cursor: null }) })
  expect(screen.queryByRole('heading', { name: JSON.stringify(owner.name) })).not.toBeInTheDocument()
  await userEvent.setup().click(screen.getByRole('button', { name: text.search }))
  expect(await screen.findByRole('heading', { name: text.empty })).toBeVisible()
  expect(model.readBarcodeChoices).toHaveBeenLastCalledWith({ value: 'new' }, expect.any(AbortSignal))
})

it('withholds failed reads, retains input and requires an explicit retry', async () => {
  vi.mocked(model.readBarcodeChoices).mockRejectedValueOnce(new ApiError('RATE_LIMITED', { status: 429, retryAfterSeconds: 20 }))
    .mockResolvedValueOnce({ matches: [], next_cursor: null })
  mount(); await search('001')
  expect(await screen.findByText(messages.locations.rate)).toBeVisible()
  expect(screen.getByText(`${messages.auth.seconds}20`)).toBeVisible()
  expect(screen.getByRole('textbox', { name: text.input })).toHaveValue('001')
  expect(screen.queryByRole('heading', { name: text.empty })).not.toBeInTheDocument()
  await userEvent.setup().click(screen.getByRole('button', { name: text.refresh }))
  expect(await screen.findByRole('heading', { name: text.empty })).toBeVisible()
  expect(model.readBarcodeChoices).toHaveBeenCalledTimes(2)
})

it('does not retry a failed lookup when the session is revalidated', async () => {
  vi.mocked(model.readBarcodeChoices).mockRejectedValueOnce(new ApiError('NETWORK_ERROR'))
  const work = mount(); await search('001')
  await screen.findByText(messages.locations.network)
  let finish: ((admin: auth.Admin) => void) | undefined
  vi.mocked(auth.fetchAdmin).mockImplementationOnce(() => new Promise((resolve) => { finish = resolve }))
  act(() => { void work.client.invalidateQueries({ queryKey: ['auth', 'me'] }) })
  await waitFor(() => expect(finish).toBeDefined())
  await act(async () => { finish?.({ id: 'admin', username: 'owner', must_change_password: false, revision: 2 }) })
  await waitFor(() => expect(screen.getByRole('button', { name: text.search })).toBeEnabled())
  expect(model.readBarcodeChoices).toHaveBeenCalledTimes(1)
  expect(screen.getByText(messages.locations.network)).toBeVisible()
})

it('clears displayed results offline and does not automatically search again on reconnect', async () => {
  vi.mocked(model.readBarcodeChoices).mockResolvedValue({ matches: [choice('barcode', owner)], next_cursor: null })
  mount(); await search()
  await screen.findByRole('heading', { name: JSON.stringify(owner.name) })
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: false })
  act(() => { window.dispatchEvent(new Event('offline')) })
  expect(await screen.findByText(text.offlineHelp)).toBeVisible()
  expect(screen.queryByText(JSON.stringify(owner.name))).not.toBeInTheDocument()
  expect(screen.getByRole('textbox', { name: text.input })).toHaveValue('036000291452')
  Object.defineProperty(navigator, 'onLine', { configurable: true, value: true })
  act(() => { window.dispatchEvent(new Event('online')) })
  await waitFor(() => expect(screen.getByRole('button', { name: text.search })).toBeEnabled())
  expect(model.readBarcodeChoices).toHaveBeenCalledTimes(1)
  await userEvent.setup().click(screen.getByRole('button', { name: text.search }))
  expect(await screen.findByRole('heading', { name: JSON.stringify(owner.name) })).toBeVisible()
  expect(model.readBarcodeChoices).toHaveBeenCalledTimes(2)
})

it('clears the current query and input when a session-clear signal arrives', async () => {
  vi.mocked(model.readBarcodeChoices).mockResolvedValue({ matches: [choice('barcode', owner)], next_cursor: null })
  const { client } = mount(); await search()
  await screen.findByRole('heading', { name: JSON.stringify(owner.name) })
  act(() => { notifySessionCleared() })
  expect(await screen.findByText(text.sessionClearedHelp)).toBeVisible()
  expect(screen.queryByText(JSON.stringify(owner.name))).not.toBeInTheDocument()
  expect(screen.queryByRole('textbox', { name: text.input })).not.toBeInTheDocument()
  const remaining = client.getQueryCache().findAll({ queryKey: ['catalog', 'barcode-choices'] })
  expect(remaining.every((query) => query.state.data === undefined && !JSON.stringify(query.queryKey).includes('036000291452'))).toBe(true)
  expect(screen.getByRole('link', { name: text.signIn })).toHaveAttribute('href', '/login')
})

it('does not install a late response after a session-clear signal', async () => {
  let finish: ((value: model.BarcodeChoices) => void) | undefined, observed: AbortSignal | undefined
  vi.mocked(model.readBarcodeChoices).mockImplementationOnce((_query, signal) => {
    observed = signal
    return new Promise((resolve) => { finish = resolve })
  })
  mount(); await search('private-value')
  await waitFor(() => expect(finish).toBeDefined())
  act(() => { notifySessionCleared() })
  expect(observed?.aborted).toBe(true)
  await act(async () => { finish?.({ matches: [choice('late', owner, 'private-value')], next_cursor: null }) })
  expect(await screen.findByText(text.sessionClearedHelp)).toBeVisible()
  expect(screen.queryByRole('heading', { name: JSON.stringify(owner.name) })).not.toBeInTheDocument()
  expect(screen.queryByRole('textbox', { name: text.input })).not.toBeInTheDocument()
})

it('redirects an expired search session using only the parameter-free safe return', async () => {
  vi.mocked(model.readBarcodeChoices).mockRejectedValueOnce(new ApiError('AUTHENTICATION_REQUIRED', { status: 401 }))
  const work = mount(); await search('private-value')
  await waitFor(() => expect(work.router.state.location.pathname).toBe('/login'))
  expect(work.router.state.location.state).toEqual({ notice: 'expired', returnTo: '/scan' })
  expect(JSON.stringify(work.router.state.location.state)).not.toContain('private-value')
})

it('routes a mandatory password-change session to the account page without querying', async () => {
  vi.mocked(auth.fetchAdmin).mockResolvedValue({ id: 'admin', username: 'owner', must_change_password: true, revision: 2 })
  const work = mount()
  await waitFor(() => expect(work.router.state.location.pathname).toBe('/settings/account'))
  expect(work.router.state.location.state).toEqual({ returnTo: '/scan' })
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
})

it('rejects query-bearing scan routes rather than reflecting their contents', async () => {
  mount('/scan?value=private-value')
  expect(await screen.findByText(text.invalidRoute)).toBeVisible()
  expect(screen.queryByRole('textbox', { name: text.input })).not.toBeInTheDocument()
  expect(screen.getByRole('link', { name: text.title })).toHaveAttribute('href', '/scan')
  expect(model.readBarcodeChoices).not.toHaveBeenCalled()
})
