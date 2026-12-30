import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { useQueryClient } from '@tanstack/react-query'
import { Link, NavLink, Route, Routes, useLocation } from 'react-router'
import { MapPin, NotebookTabs, Package, ReceiptText, ScanLine, Settings, UserRound } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ThemeMenu } from '@/components/theme-menu'
import { AppErrorBoundary } from '@/components/app-error-boundary'
import { messages } from '@/lib/messages'
import { clearBarcodeHandoff, retainBarcodeHandoff } from '@/lib/scan-handoff'
import { notifyPageSuspended, subscribeSessionCleared } from '@/lib/session-lifecycle'
import { RestoreGate, type RestoreKind } from '@/features/auth/restore-gate'
import { ConnectivityIndicator } from '@/features/system/connectivity-indicator'
import { ShellIndicator } from '@/features/system/shell-indicator'

const AIJobsPage = lazy(() => import('@/features/ai/jobs-page'))
const AIReviewsPage = lazy(() => import('@/features/ai/reviews-page'))
const ConnectionPage = lazy(() => import('@/features/system/connection-page'))
const MediaRecoveryPage = lazy(() => import('@/features/system/media-recovery-page'))
const SyncStatusPage = lazy(() => import('@/features/system/sync-status-page'))
const VersionStatusPage = lazy(() => import('@/features/system/version-status-page'))
const ServerStoragePage = lazy(() => import('@/features/system/server-storage-page'))
const AccountPage = lazy(() => import('@/features/auth/account-page'))
const SettingsPage = lazy(() => import('@/features/taxonomy/settings-page'))
const CatalogPage = lazy(() => import('@/features/catalog/catalog-page'))
const OwnedPage = lazy(() => import('@/features/catalog/owned-page'))
const HoldingPage = lazy(() => import('@/features/holdings/holding-page'))
const PurchasePage = lazy(() => import('@/features/purchases/purchase-page'))
const AssetPage = lazy(() => import('@/features/assets/asset-page'))
const MediaPage = lazy(() => import('@/features/media/media-page'))
const ScanPage = lazy(() => import('@/features/scan/scan-page'))
const CapturePage = lazy(() => import('@/features/capture/capture-page'))
const DisposalCorrectionPage = lazy(() => import('@/features/financial-corrections/disposal-page'))
const PurchaseCorrectionHistoryPage = lazy(() => import('@/features/financial-corrections/purchase-history-page'))
const PurchaseCorrectionPage = lazy(() => import('@/features/financial-corrections/purchase-page'))
const UnitAlias = lazy(() => import('@/features/holdings/holding-page').then((module) => ({ default: module.UnitAlias })))
const LocationsPage = lazy(() => import('@/features/locations/locations-page'))
const LocationAlias = lazy(() => import('@/features/locations/locations-page').then((module) => ({ default: module.LocationAlias })))

// Keep the suspension boundary aligned with the holding routes below. Match
// even invalid identities and queries so they cannot bypass privacy cleanup.
function isHoldingPath(path: string) {
  return /^\/items\/[^/]+\/(?:holdings|units\/new|stock\/(?:receive|consume|transfer|adjust))\/*$/i.test(path)
    || /^\/(?:units\/[^/]+(?:\/(?:edit|move|status))?|u\/[^/]+)\/*$/i.test(path)
}

function isLocationPath(path: string) {
  return /^\/(?:locations(?:\/[^/]+(?:\/(?:edit|view))?)?|l\/[^/]+)\/*$/i.test(path)
}

function suspensionKind(path: string, scanMarker: boolean): RestoreKind | undefined {
  // Match encoded static segments as well as case and trailing slash variants.
  // Keep encoded slashes inside a single identity segment.
  try { path = decodeURI(path) } catch { /* Match the original path on malformed input. */ }
  if (/^\/photos(?:\/(?:attach|edit))?\/*$/i.test(path)) return 'media'
  if (/^\/assets(?:\/|$)/i.test(path)) return 'assets'
  if (/^\/purchases(?:\/|$)/i.test(path) || /^\/items\/[^/]+\/purchases\/*$/i.test(path)) return 'purchases'
  if (isHoldingPath(path)) return 'holding'
  if (isLocationPath(path)) return 'location'
  if (/^\/items\/new\/*$/i.test(path)) return scanMarker ? 'scan' : 'item'
  if (/^\/items(?:\/[^/]+(?:\/(?:edit|view))?)?\/*$/i.test(path)) return 'catalog'
  switch (path) {
    case '/scan': return 'scan'
    case '/photos/capture': return 'capture'
    case '/settings/media-recovery': return 'recovery'
    case '/settings/sync-status': return 'sync'
    case '/settings/version': return 'version'
    case '/settings/storage': return 'storage'
    case '/settings/ai-jobs': return 'jobs'
    case '/ai/reviews': return 'reviews'
    default: return scanMarker ? 'scan' : undefined
  }
}

type ContentsScope = 'direct' | 'subtree'

export default function App() {
  const location = useLocation()
  const client = useQueryClient()
  const main = useRef<HTMLElement>(null)
  const previousPath = useRef(location.pathname)
  const restoreGuard = useRef(false)
  const restoreFocus = useRef(false)
  // Retain only the non-sensitive contents scope for this history entry.
  // Reset synchronously on SPA navigation so Back cannot inherit old gates.
  const [locationState, setLocationState] = useState<{ key: string; scope: ContentsScope; resumed: boolean }>(() => ({ key: location.key, scope: 'subtree', resumed: false }))
  if (locationState.key !== location.key) setLocationState({ key: location.key, scope: 'subtree', resumed: false })
  const [restoration, setRestoration] = useState<'active' | 'suspended' | 'checking'>('active')
  const [restoreKind, setRestoreKind] = useState<RestoreKind>('scan')
  const [restoreGeneration, setRestoreGeneration] = useState(0)
  useEffect(() => {
    if (restoration === 'active' && (previousPath.current !== location.pathname || restoreFocus.current)) {
      main.current?.focus()
      restoreFocus.current = false
    }
    previousPath.current = location.pathname
  }, [location.pathname, restoration])
  useEffect(() => {
    const unsubscribe = subscribeSessionCleared(() => {
      clearBarcodeHandoff()
      if (restoreGuard.current) {
        void client.cancelQueries()
        client.clear()
        setRestoreGeneration((value) => value + 1)
      }
    })
    return () => { unsubscribe(); clearBarcodeHandoff() }
  }, [client])
  useLayoutEffect(() => {
    const pagehide = () => {
      const marker: unknown = location.state?.scanToken
      const scanMarker = typeof marker === 'string' && marker.length === 36
      const guarded = restoreGuard.current, kind = suspensionKind(location.pathname, scanMarker)
      if (!guarded && !kind) return
      restoreGuard.current = true
      // Wipe only this page's volatile state; suspension is not a logout in
      // another tab. Commit the redacted screen before the browser freezes it.
      notifyPageSuspended()
      flushSync(() => {
        clearBarcodeHandoff()
        if (!guarded && kind) setRestoreKind(kind)
        setRestoration('suspended')
      })
      void client.cancelQueries()
      client.clear()
    }
    const pageshow = (event: PageTransitionEvent) => { if (restoreGuard.current && event.persisted) setRestoration('checking') }
    window.addEventListener('pagehide', pagehide)
    window.addEventListener('pageshow', pageshow)
    return () => { window.removeEventListener('pagehide', pagehide); window.removeEventListener('pageshow', pageshow) }
  }, [client, location.pathname, location.state])
  useEffect(() => {
    retainBarcodeHandoff(location.state?.scanToken, location.pathname + location.search + location.hash)
  }, [location.pathname, location.search, location.hash, location.state])
  // Keep financial filters and record IDs out of the session check and login handoff.
  const returnPath = restoreKind === 'purchases' || restoreKind === 'assets' ? `/${restoreKind}`
    : restoreKind === 'catalog' ? location.pathname : location.pathname + location.search
  if (restoration !== 'active') return <RestoreGate kind={restoreKind} restored={restoration === 'checking'} generation={restoreGeneration} returnPath={returnPath} onLeave={() => {
    if (restoreKind === 'location') setLocationState((current) => current.key === location.key ? { ...current, resumed: true } : { key: location.key, scope: 'subtree', resumed: true })
    restoreGuard.current = false; restoreFocus.current = true; setRestoration('active')
  }} />
  const locationRestored = locationState.key === location.key && locationState.resumed
  const initialContentsScope = locationState.key === location.key ? locationState.scope : 'subtree'
  const rememberContentsScope = (scope: ContentsScope) => setLocationState((current) => current.key === location.key && current.scope === scope ? current : { key: location.key, scope, resumed: current.key === location.key && current.resumed })
  return (
    <div className="safe-page mx-auto flex min-h-dvh max-w-5xl flex-col">
      <a href="#main" onClick={(event) => { event.preventDefault(); main.current?.focus() }} className="sr-only z-50 rounded-md bg-primary p-3 text-primary-foreground focus:not-sr-only focus:absolute focus:top-2">{messages.app.skip}</a>
      <header className="flex flex-wrap items-center justify-between gap-4 border-b py-4">
        <Link to="/" aria-label={messages.app.home} className="flex min-h-11 min-w-0 max-w-full items-center gap-2 rounded-md text-base font-semibold focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-ring sm:gap-3 sm:text-xl">
          <Package className="size-6 shrink-0 text-primary sm:size-7" aria-hidden="true" /><span className="min-w-0 [overflow-wrap:anywhere]">HomeBox</span>
        </Link>
        <nav aria-label={messages.app.navigation} className="flex max-w-full flex-wrap items-center gap-2">
          <Button variant="outline" asChild className="min-h-11 h-auto gap-2 whitespace-normal text-base aria-[current=page]:border-primary aria-[current=page]:bg-muted"><NavLink to="/locations"><MapPin className="size-4" aria-hidden="true" />{messages.locations.nav}</NavLink></Button>
          <Button variant="outline" asChild className="min-h-11 h-auto gap-2 whitespace-normal text-base aria-[current=page]:border-primary aria-[current=page]:bg-muted"><NavLink to="/scan"><ScanLine className="size-4" aria-hidden="true" />{messages.scan.nav}</NavLink></Button>
          <Button variant="outline" asChild className="min-h-11 h-auto gap-2 whitespace-normal text-base aria-[current=page]:border-primary aria-[current=page]:bg-muted"><NavLink to="/items"><Package className="size-4" aria-hidden="true" />{messages.catalog.nav}</NavLink></Button>
          <Button variant="outline" asChild className="min-h-11 h-auto gap-2 whitespace-normal text-base aria-[current=page]:border-primary aria-[current=page]:bg-muted"><NavLink to="/purchases"><ReceiptText className="size-4" aria-hidden="true" />{messages.purchases.nav}</NavLink></Button>
          <Button variant="outline" asChild className="min-h-11 h-auto gap-2 whitespace-normal text-base aria-[current=page]:border-primary aria-[current=page]:bg-muted"><NavLink to="/assets"><NotebookTabs className="size-4" aria-hidden="true" />{messages.assets.nav}</NavLink></Button>
          {/* This is a routing hint only. The account page checks the session on entry. */}
          <Button variant="outline" asChild className="min-h-11 gap-2 text-base"><Link to={client.getQueryData(['auth', 'me']) ? '/settings/account' : '/login'}><UserRound className="size-4" aria-hidden="true" />{messages.app.account}</Link></Button>
          <Button variant="outline" asChild className="min-h-11 h-auto gap-2 whitespace-normal text-base aria-[current=page]:border-primary aria-[current=page]:bg-muted"><NavLink to="/settings"><Settings className="size-4" aria-hidden="true" />{messages.settings.nav}</NavLink></Button>
          <ThemeMenu />
        </nav>
      </header>
      <ConnectivityIndicator />
      <ShellIndicator />
      <main id="main" ref={main} tabIndex={-1} className="flex-1 outline-none">
        <AppErrorBoundary key={location.pathname}>
          <Suspense fallback={<p role="status" className="py-12">{messages.app.loading}</p>}>
            <Routes>
              <Route path="/" element={<ConnectionPage />} />
              <Route path="/login" element={<AccountPage key={location.key} mode="login" />} />
              <Route path="/setup" element={<AccountPage key={location.key} mode="setup" />} />
              <Route path="/settings/account" element={<AccountPage key={location.key} mode="account" />} />
              <Route path="/settings/ai-jobs" element={<AIJobsPage key={location.key} />} />
              <Route path="/ai/reviews" element={<AIReviewsPage key={location.key} />} />
              <Route path="/settings/media-recovery" element={<MediaRecoveryPage key={location.key} />} />
              <Route path="/settings/sync-status" element={<SyncStatusPage key={location.key} />} />
              <Route path="/settings/version" element={<VersionStatusPage key={location.key} />} />
              <Route path="/settings/storage" element={<ServerStoragePage key={location.key} />} />
              <Route path="/settings" element={<SettingsPage key={location.key} mode="home" />} />
              <Route path="/settings/categories" element={<SettingsPage key={location.key} kind="categories" mode="list" />} />
              <Route path="/settings/categories/new" element={<SettingsPage key={location.key} kind="categories" mode="create" />} />
              <Route path="/settings/categories/:id/edit" element={<SettingsPage key={location.key} kind="categories" mode="edit" />} />
              <Route path="/settings/tags" element={<SettingsPage key={location.key} kind="tags" mode="list" />} />
              <Route path="/settings/tags/new" element={<SettingsPage key={location.key} kind="tags" mode="create" />} />
              <Route path="/settings/tags/:id/edit" element={<SettingsPage key={location.key} kind="tags" mode="edit" />} />
              <Route path="/locations" element={<LocationsPage key={location.key} mode="list" restored={locationRestored} />} />
              <Route path="/locations/new" element={<LocationsPage key={location.key} mode="create" restored={locationRestored} />} />
              <Route path="/locations/:id/view" element={<LocationsPage key={location.key} mode="detail" restored={locationRestored} initialContentsScope={initialContentsScope} onContentsScopeChange={rememberContentsScope} />} />
              <Route path="/locations/:id" element={<LocationsPage key={location.key} mode="detail" restored={locationRestored} initialContentsScope={initialContentsScope} onContentsScopeChange={rememberContentsScope} />} />
              <Route path="/locations/:id/edit" element={<LocationsPage key={location.key} mode="edit" restored={locationRestored} />} />
              <Route path="/scan" element={<ScanPage key={location.key} />} />
              <Route path="/items" element={<CatalogPage key={location.key} mode="list" />} />
              <Route path="/items/new" element={<CatalogPage key={location.key} mode="create" />} />
              <Route path="/items/:id/view" element={<CatalogPage key={location.key} mode="detail" />} />
              <Route path="/items/:id/edit" element={<CatalogPage key={location.key} mode="edit" />} />
              <Route path="/items/:id" element={<CatalogPage key={location.key} mode="detail" />} />
              {(['barcodes', 'aliases', 'attributes'] as const).map((kind) => <Route key={kind}>
                <Route path={`/items/:id/${kind}`} element={<OwnedPage key={location.key} kind={kind} mode="list" />} />
                <Route path={`/items/:id/${kind}/new`} element={<OwnedPage key={location.key} kind={kind} mode="create" />} />
                <Route path={`/items/:id/${kind}/:rowID/edit`} element={<OwnedPage key={location.key} kind={kind} mode="edit" />} />
              </Route>)}
              <Route path="/items/:id/tags" element={<OwnedPage key={location.key} kind="tags" mode="list" />} />
              <Route path="/items/:id/holdings" element={<HoldingPage key={location.key} mode="item" />} />
              <Route path="/items/:id/units/new" element={<HoldingPage key={location.key} mode="create-unit" />} />
              <Route path="/units/:id" element={<HoldingPage key={location.key} mode="unit" />} />
              <Route path="/units/:id/edit" element={<HoldingPage key={location.key} mode="edit-unit" />} />
              <Route path="/units/:id/move" element={<HoldingPage key={location.key} mode="move-unit" />} />
              <Route path="/units/:id/status" element={<HoldingPage key={location.key} mode="status-unit" />} />
              {(['receive', 'consume', 'transfer', 'adjust'] as const).map((action) => <Route key={action} path={`/items/:id/stock/${action}`} element={<HoldingPage key={location.key} mode="stock" action={action} />} />)}
              <Route path="/photos" element={<MediaPage key={location.key} mode="list" />} />
              <Route path="/photos/capture" element={<CapturePage key={location.key} />} />
              <Route path="/photos/attach" element={<MediaPage key={location.key} mode="attach" />} />
              <Route path="/photos/edit" element={<MediaPage key={location.key} mode="edit" />} />
              <Route path="/purchases" element={<PurchasePage key={location.key} mode="list" />} />
              <Route path="/purchases/new" element={<PurchasePage key={location.key} mode="create" />} />
              <Route path="/purchases/:id/view" element={<PurchasePage key={location.key} mode="detail" />} />
              <Route path="/purchases/:id/edit" element={<PurchasePage key={location.key} mode="edit" />} />
              <Route path="/purchases/:id/allocate" element={<PurchasePage key={location.key} mode="select-item" />} />
              <Route path="/purchases/:id/allocate/:itemID" element={<PurchasePage key={location.key} mode="allocate" />} />
              <Route path="/purchases/:id/line-corrections" element={<PurchaseCorrectionHistoryPage key={location.key} />} />
              <Route path="/purchases/:id/line-corrections/edit" element={<PurchaseCorrectionPage key={location.key} />} />
              <Route path="/purchases/:id" element={<PurchasePage key={location.key} mode="detail" />} />
              <Route path="/items/:id/purchases" element={<PurchasePage key={location.key} mode="item" />} />
              <Route path="/assets" element={<AssetPage key={location.key} mode="list" />} />
              <Route path="/assets/:id" element={<AssetPage key={location.key} mode="detail" />} />
              <Route path="/assets/:id/edit" element={<AssetPage key={location.key} mode="edit" />} />
              <Route path="/assets/:id/usage" element={<AssetPage key={location.key} mode="usage" />} />
              <Route path="/assets/:id/usage/new" element={<AssetPage key={location.key} mode="usage-new" />} />
              <Route path="/assets/:id/costs" element={<AssetPage key={location.key} mode="costs" />} />
              <Route path="/assets/:id/costs/new" element={<AssetPage key={location.key} mode="costs-new" />} />
              <Route path="/assets/:id/retire" element={<AssetPage key={location.key} mode="retire" />} />
              <Route path="/assets/:id/dispose" element={<AssetPage key={location.key} mode="dispose" />} />
              <Route path="/assets/:id/disposal-corrections" element={<DisposalCorrectionPage key={location.key} />} />
              <Route path="/assets/:id/summary" element={<AssetPage key={location.key} mode="summary" />} />
              <Route path="/u/:id" element={<UnitAlias />} />
              <Route path="/l/:id" element={<LocationAlias />} />
              <Route path="*" element={
                <section className="space-y-6 py-12">
                  <h1 className="text-3xl font-semibold">{messages.app.notFound}</h1>
                  <Button asChild className="min-h-11 text-base focus-visible:ring-ring"><Link to="/">{messages.app.returnHome}</Link></Button>
                </section>
              } />
            </Routes>
          </Suspense>
        </AppErrorBoundary>
      </main>
      <footer className="border-t py-6 text-sm leading-relaxed text-muted-foreground">{messages.app.development}</footer>
    </div>
  )
}
