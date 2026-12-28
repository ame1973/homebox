import { useCallback, useEffect, useId, useState } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { LoaderCircle, Plus, RefreshCw, WifiOff } from 'lucide-react'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { MutationNotice, mutationControl as control } from '@/components/mutation-review'
import { fetchAdmin } from '@/lib/api/auth'
import { fetchItem, fetchItemsPage, type Item } from '@/lib/api/catalog'
import { ApiError } from '@/lib/api/client'
import { pathIDSchema } from '@/lib/api/domain'
import { catalogListRoute, catalogNavigationState, catalogOwnedCreateRoute, catalogOwnedKinds, catalogOwnedRoute, catalogQuery, catalogReturnPath, catalogRoute } from '@/lib/catalog-navigation'
import { messages } from '@/lib/messages'
import { advanceBarcodeHandoff, clearBarcodeHandoff, useBarcodeHandoff } from '@/lib/scan-handoff'
import { quoteExactText } from '@/lib/text-literal'
import { itemHoldingsRoute, stockRoute, unitCreateRoute } from '@/lib/holding-navigation'
import { itemPurchasesRoute } from '@/lib/purchase-navigation'
import { mediaOwnerRoute } from '@/lib/media-navigation'
import { useOnline } from '@/lib/use-online'
import { clearSessionQueries } from '@/features/auth/use-auth-action'
import { readCategoryTree } from '@/features/taxonomy/model'
import { readLocationTree } from '@/features/locations/tree'
import { CatalogActions } from './actions'
import { CatalogError } from './catalog-error'
import { CatalogEditor } from './editor'
import { CatalogFilters } from './filters'
import { CatalogReviewDialog } from './review-dialog'
import { catalogDisplay } from './display'
import { useCatalogMutation } from './use-catalog-mutation'
import { SessionClearBoundary } from './session-clear-boundary'
import type { CatalogCommand, CatalogResult } from './commands'

const text = messages.catalog
type Mode = 'list' | 'detail' | 'create' | 'edit'
function addressable(id: string) {
  return pathIDSchema.safeParse(id).success && !id.includes('%2F')
}

function CatalogResultRow({ item, navigationState }: { item: Item; navigationState: ReturnType<typeof catalogNavigationState> }) {
  const nameID = useId()
  const label = item.tracking_mode === 'individual' ? messages.holdings.units : messages.holdings.stock
  const summary = <>
    <span id={nameID} className="block whitespace-pre-wrap text-lg font-semibold underline-offset-4 hover:underline [overflow-wrap:anywhere]">{item.name}</span>
    <span className="mt-2 block text-base text-muted-foreground [overflow-wrap:anywhere]">{catalogDisplay('tracking_mode', item.tracking_mode)}；{catalogDisplay('status', item.status)}<br />{text.identifier}：{item.id}</span>
  </>
  return <li className="flex min-w-0 flex-col items-start gap-3 p-5 [content-visibility:auto] [contain-intrinsic-size:auto_10rem] sm:flex-row sm:items-center">
    {addressable(item.id) ? <>
      <Link to={catalogRoute(item.id)} state={navigationState} className="block min-h-12 min-w-0 self-stretch rounded-sm py-2 focus-visible:outline-2 focus-visible:outline-ring sm:flex-1">{summary}</Link>
      <Button asChild variant="outline" className={control}>
        <Link to={itemHoldingsRoute(item.id)} state={navigationState} aria-label={`${label}：${quoteExactText(item.id)}`} aria-describedby={nameID}>{label}</Link>
      </Button>
    </> : <div className="min-w-0 self-stretch">{summary}<p className="mt-2 text-sm text-muted-foreground">{messages.holdings.unaddressable}</p></div>}
  </li>
}

export default function CatalogPage(props: { mode: Mode }) {
  return <SessionClearBoundary resolveReturnPath={props.mode === 'list' ? () => '/items' : catalogReturnPath}>
    <CatalogPageContent {...props} />
  </SessionClearBoundary>
}

function CatalogPageContent({ mode }: { mode: Mode }) {
  const route = useLocation()
  const navigate = useNavigate()
  const client = useQueryClient()
  const { id = '' } = useParams()
  const online = useOnline()
  const [transitioning, setTransitioning] = useState(false)
  const [remembered, setRemembered] = useState<Item>()
  const validPath = catalogReturnPath(route.pathname + route.search) !== undefined
  const scanToken: unknown = route.state?.scanToken
  const handoff = useBarcodeHandoff(scanToken, route.pathname + route.search + route.hash)
  const scanDraft = mode === 'create' ? handoff : undefined
  const [scanHandoffRequested] = useState(() => mode === 'create' && typeof scanToken === 'string' && scanToken.length === 36)
  const query = mode === 'list' ? catalogQuery(route.search) : undefined
  const needRecord = mode === 'edit' || mode === 'detail'
  const navigationState = catalogNavigationState(mode === 'list' ? route.pathname + route.search : route.state?.catalogList, route.state?.catalogCursors)
  const { catalogList: listReturn, catalogCursors: trail } = navigationState
  const returnTo = validPath ? route.pathname + route.search : '/items'
  const auth = useQuery({ queryKey: ['auth', 'me'], enabled: online && !transitioning, staleTime: 0, refetchOnMount: 'always', queryFn: async ({ signal }) => {
    try { return await fetchAdmin(signal) } catch (error) { if (error instanceof ApiError && error.status === 401) return null; throw error }
  } })
  const authorized = !!auth.data && !auth.data.must_change_password
  const enabled = online && authorized && validPath && !transitioning
  // Share the existing taxonomy/location cache shapes, not a parallel replica.
  const categories = useQuery({ queryKey: ['taxonomy', 'categories'], enabled, staleTime: 0, refetchOnMount: 'always', queryFn: async ({ signal }) => ({ kind: 'categories' as const, value: await readCategoryTree(signal) }) })
  const locations = useQuery({ queryKey: ['locations', 'tree'], enabled: enabled && mode === 'list', staleTime: 0, refetchOnMount: 'always', queryFn: ({ signal }) => readLocationTree(signal) })
  const record = useQuery({ queryKey: ['catalog', 'item', id], enabled: enabled && needRecord, staleTime: 0, refetchOnMount: 'always', queryFn: async ({ signal }) => {
    try { return await fetchItem(id, signal) } catch (error) { if (error instanceof ApiError && error.status === 404) return null; throw error }
  } })
  const list = useQuery({ queryKey: ['catalog', 'items', query], enabled: enabled && mode === 'list', staleTime: 0, refetchOnMount: 'always', queryFn: ({ signal }) => fetchItemsPage(query ?? {}, signal) })
  const tree = categories.data?.value
  const current = needRecord ? record.data : undefined
  if (current && current !== remembered) setRemembered(current)
  const subject = current ?? remembered
  const removed = needRecord && current === null && remembered !== undefined
  const sessionLost = useCallback((mandatory: boolean) => {
    setTransitioning(true)
    clearSessionQueries(client)
    if (!mandatory) client.setQueryData(['auth', 'me'], null)
    navigate(mandatory ? '/settings/account' : '/login', { replace: true, state: { ...(scanHandoffRequested ? { notice: 'scanHandoffLost' } : mandatory ? {} : { notice: 'expired' }), returnTo } })
  }, [client, navigate, returnTo, scanHandoffRequested])
  function confirmed(command: CatalogCommand, result: CatalogResult) {
    if (command.kind === 'create' && 'id' in result && scanHandoffRequested) {
      const canOpen = addressable(result.id)
      if (canOpen) {
        const target = catalogOwnedCreateRoute(result.id, 'barcodes')
        if (advanceBarcodeHandoff(scanToken, target)) {
          navigate(target, { replace: true, state: { ...navigationState, scanToken } })
          return
        }
      }
      clearBarcodeHandoff(typeof scanToken === 'string' ? scanToken : undefined)
      navigate(canOpen ? catalogRoute(result.id) : listReturn, { replace: true, state: { ...navigationState, catalogNotice: 'confirmed', scanNotice: 'unavailable' } })
      return
    }
    const target = command.kind === 'delete' ? listReturn : command.kind === 'create' && 'id' in result ? catalogRoute(result.id) : command.kind !== 'create' ? catalogRoute(command.subject.id) : listReturn
    navigate(target, { replace: true, state: { catalogNotice: 'confirmed', catalogList: listReturn, catalogCursors: trail } })
  }
  const operation = useCatalogMutation(confirmed, sessionLost, true)
  const errors = [categories.error, ...(mode === 'list' ? [locations.error, list.error] : needRecord ? [record.error] : [])]
  const credentialFailure = errors.find((error) => error instanceof ApiError && (error.status === 401 || error.code === 'PASSWORD_CHANGE_REQUIRED'))
  const mandatory = !!auth.data?.must_change_password || credentialFailure instanceof ApiError && credentialFailure.code === 'PASSWORD_CHANGE_REQUIRED'
  const denied = mandatory || !auth.isFetching && auth.data === null || credentialFailure !== undefined
  const { allowNavigation } = operation
  const candidateSessionLost = useCallback((mandatory: boolean) => { allowNavigation(); sessionLost(mandatory) }, [allowNavigation, sessionLost])
  useEffect(() => {
    if (!online || transitioning || !denied) return
    allowNavigation()
    clearSessionQueries(client)
    if (!mandatory) client.setQueryData(['auth', 'me'], null)
    navigate(mandatory ? '/settings/account' : '/login', { replace: true, state: { ...(scanHandoffRequested ? { notice: 'scanHandoffLost' } : mandatory ? {} : { notice: 'expired' }), returnTo } })
  }, [online, transitioning, denied, mandatory, allowNavigation, client, navigate, returnTo, scanHandoffRequested])
  async function readCurrent() {
    return Promise.all([auth.refetch(), ...(validPath ? [categories.refetch(), ...(mode === 'list' ? [locations.refetch(), list.refetch()] : needRecord ? [record.refetch()] : [])] : [])])
  }
  const reading = auth.isFetching || categories.isFetching || mode === 'list' && (locations.isFetching || list.isFetching) || needRecord && record.isFetching
  const pending = transitioning || denied || online && (auth.isPending || !authorized && !auth.isError || enabled && (categories.isPending || mode === 'list' && (locations.isPending || list.isPending) || needRecord && record.isPending))
  const readError = auth.error ?? categories.error ?? (mode === 'list' ? locations.error ?? list.error : needRecord ? record.error : undefined)
  const fatal = auth.isError && !auth.data ? auth.error : categories.isError && !tree ? categories.error : mode === 'list' && (locations.isError && !locations.data || list.isError && !list.data) ? readError : needRecord && record.isError && !subject ? record.error : undefined
  const inconsistent = !!tree && (subject?.category_id != null && !tree.byID.has(subject.category_id) || mode === 'list' && list.data?.data.some((item) => item.category_id !== null && !tree.byID.has(item.category_id)))
  const permitted = online && authorized && !transitioning && !denied && !auth.isError
  const canWrite = permitted && validPath && !reading && !readError && !!tree && !inconsistent && !removed && (!needRecord || !!current)
  const title = mode === 'list' ? text.title : mode === 'create' ? text.createTitle : mode === 'edit' ? text.editTitle : subject?.name ?? text.detail
  const invalidContinuation = list.data?.next_cursor != null && trail.includes(list.data.next_cursor)
  const readAt = Math.min(categories.dataUpdatedAt, ...(mode === 'list' ? [locations.dataUpdatedAt, list.dataUpdatedAt] : needRecord ? [record.dataUpdatedAt] : []))
  function page(cursor: string | null, cursors: (string | null)[]) {
    if (!query) return
    const { cursor: _previous, ...scope } = query
    navigate(catalogListRoute({ ...scope, ...(cursor ? { cursor } : {}) }), { state: { catalogCursors: cursors } })
  }
  return <div className="min-w-0 space-y-7 py-8 md:py-10">
    <header className="flex min-w-0 flex-wrap items-start justify-between gap-4"><div className="min-w-0 space-y-3"><h1 className="text-3xl leading-snug font-semibold [overflow-wrap:anywhere] md:text-4xl">{title}</h1><p className="max-w-prose text-base leading-relaxed text-muted-foreground">{text.intro}</p></div>
      <div className="flex max-w-full flex-wrap gap-2">
        {mode === 'list' ? canWrite && !invalidContinuation ? <Button asChild className={`${control} gap-2`}><Link to="/items/new" state={navigationState}><Plus aria-hidden="true" />{text.create}</Link></Button> : <Button disabled className={control}>{text.create}</Button>
          : <Button asChild variant="outline" className={control}><Link to={listReturn} state={{ catalogCursors: trail }}>{text.back}</Link></Button>}
        {mode === 'edit' && subject && <Button asChild variant="outline" className={control}><Link to={catalogRoute(subject.id)} state={navigationState}>{text.backDetail}</Link></Button>}
        <Button type="button" variant="outline" disabled={!online || reading || transitioning || !validPath} className={`${control} gap-2`} onClick={() => { void readCurrent() }}><RefreshCw aria-hidden="true" className={`size-4 ${reading ? 'animate-spin motion-reduce:animate-none' : ''}`} />{text.refresh}</Button>
      </div>
    </header>
    {!online && <Alert role="status" className="p-4"><WifiOff aria-hidden="true" /><AlertTitle>{text.offline}</AlertTitle><AlertDescription className="text-base">{text.offlineHelp}</AlertDescription></Alert>}
    {route.state?.catalogNotice === 'confirmed' && <Alert role="status" className="p-4"><AlertDescription className="text-base">{text.done}</AlertDescription></Alert>}
    {route.state?.scanNotice === 'unavailable' && <Alert role="alert" className="p-4"><AlertDescription className="text-base">{messages.scan.handoffUnavailable}</AlertDescription></Alert>}
    <MutationNotice operation={operation} online={permitted} onReadCurrent={readCurrent} />
    {transitioning || denied || pending && (!tree || needRecord && !subject || mode === 'list' && (!locations.data || !list.data)) ? <p role="status" className="flex min-h-28 items-center gap-3"><LoaderCircle aria-hidden="true" className="size-6 animate-spin motion-reduce:animate-none" />{auth.isPending || denied || transitioning ? text.checking : text.loading}</p>
      : !validPath ? <><CatalogError error={new ApiError('INVALID_QUERY')} /><Button asChild variant="outline" className={control}><Link to="/items">{text.firstPage}</Link></Button></>
        : fatal ? <CatalogError error={fatal} />
          : needRecord && current === null && !subject ? <section className="space-y-3"><h2 className="text-xl font-semibold">{text.missing}</h2><p>{text.missingHelp}</p></section>
            : !tree ? <p role="status">{text.offlineHelp}</p>
              : <>
                {readError && <CatalogError error={readError} />}
                {inconsistent && <CatalogError error={new ApiError('INVALID_RESPONSE')} />}
                {removed && <Alert role="alert" className="p-4"><AlertTitle>{text.missing}</AlertTitle><AlertDescription className="text-base">{text.missingHelp}</AlertDescription></Alert>}
                {mode === 'list' && query && locations.data && <>
                  <CatalogFilters query={query} categories={tree} locations={locations.data} disabled={!permitted || reading} onApply={(values) => navigate(catalogListRoute(values))} />
                  {invalidContinuation ? <CatalogError error={new ApiError('INVALID_RESPONSE')} /> : list.data && <>
                    <p className="text-sm text-muted-foreground">{text.pageCount}{list.data.data.length}</p>
                    {list.data.data.length === 0 ? <section className="space-y-3 rounded-lg border p-6"><h2 className="text-xl font-semibold">{text.empty}</h2><p className="text-base leading-relaxed text-muted-foreground">{text.emptyHelp}</p></section>
                      : <ul className="divide-y rounded-lg border bg-card">{list.data.data.map((item) => <CatalogResultRow key={item.id} item={item} navigationState={navigationState} />)}</ul>}
                    <nav aria-label={text.pagination} className="flex flex-wrap gap-2"><Button type="button" variant="outline" disabled={!permitted || reading || !trail.length} className={control} onClick={() => page(trail.at(-1) ?? null, trail.slice(0, -1))}>{text.previousPage}</Button><Button type="button" variant="outline" disabled={!permitted || reading || !query.cursor} className={control} onClick={() => page(null, [])}>{text.firstPage}</Button><Button type="button" variant="outline" disabled={!permitted || reading || !list.data.next_cursor} className={control} onClick={() => page(list.data!.next_cursor, [...trail, query.cursor ?? null])}>{text.nextPage}</Button></nav>
                  </>}
                </>}
                {mode === 'create' && scanHandoffRequested && !scanDraft && <Alert role="alert" className="max-w-3xl p-4"><AlertDescription className="text-base">{messages.scan.handoffLost}</AlertDescription></Alert>}
                {mode === 'create' && scanDraft && <Alert className="max-w-3xl p-4"><AlertTitle>{messages.scan.handoffTitle}</AlertTitle><AlertDescription className="space-y-2 text-base leading-relaxed"><p>{messages.scan.handoffHelp}</p><p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{messages.scan.input}：{quoteExactText(scanDraft.rawValue)}<br />{messages.scan.symbology}：{scanDraft.symbology ? messages.owned.symbologies[scanDraft.symbology] : messages.scan.chooseFormatLater}</p></AlertDescription></Alert>}
                {(mode === 'create' || mode === 'edit' && subject) && <Card className="max-w-3xl [--card-spacing:--spacing(6)]"><CardContent className="pt-6"><CatalogEditor mode={mode === 'create' ? 'create' : 'edit'} subject={subject} categories={tree} operation={operation} online={online} canWrite={canWrite} pendingBarcode={!!scanDraft} /></CardContent></Card>}
                {mode === 'detail' && subject && <section className="min-w-0 max-w-3xl space-y-6"><div className="flex flex-wrap items-center justify-between gap-3"><h2 className="text-xl font-semibold">{text.detail}</h2>{canWrite ? <Button asChild className={control}><Link to={catalogRoute(subject.id, 'edit')} state={navigationState}>{text.edit}</Link></Button> : <Button disabled className={control}>{text.edit}</Button>}</div>
                  <dl className="grid min-w-0 gap-5 sm:grid-cols-2">{Object.entries(text.fields).map(([key, label]) => <div key={key} className="min-w-0 space-y-2"><dt className="text-sm font-medium text-muted-foreground">{label}</dt><dd className="whitespace-pre-wrap text-base [overflow-wrap:anywhere]">{key === 'category_id' && subject.category_id && tree.byID.has(subject.category_id) ? `「${tree.byID.get(subject.category_id)!.name}」 (${subject.category_id})` : catalogDisplay(key, subject[key as keyof typeof text.fields])}</dd></div>)}</dl>
                  <p className="text-sm text-muted-foreground [overflow-wrap:anywhere]">{text.identifier}：{subject.id}<br />{text.version}：{subject.revision}</p>
                  <nav aria-label={messages.owned.navigation} className="flex flex-wrap gap-2">{catalogOwnedKinds.map((kind) => <Button key={kind} asChild variant="outline" className={control}><Link to={catalogOwnedRoute(subject.id, kind)} state={navigationState}>{messages.owned.collections[kind]}</Link></Button>)}</nav>
                  <div className="flex flex-wrap gap-2">
                    <Button asChild variant="outline" className={control}><Link to={itemHoldingsRoute(subject.id)} state={navigationState}>{subject.tracking_mode === 'individual' ? messages.holdings.units : messages.holdings.stock}</Link></Button>
                    {canWrite && subject.status === 'active' && addressable(subject.id) && !operation.command && <Button asChild className={control}>
                      <Link to={subject.tracking_mode === 'individual' ? unitCreateRoute(subject.id) : stockRoute(subject.id, 'receive')} state={navigationState}>
                        {subject.tracking_mode === 'individual' ? messages.holdings.createUnit : messages.holdings.actions.receive}
                      </Link>
                    </Button>}
                  </div>
                  <Button asChild variant="outline" className={control}><Link to={itemPurchasesRoute(subject.id)} state={navigationState}>{messages.purchases.itemPurchases}</Link></Button>
                  <Button asChild variant="outline" className={control}><Link to={mediaOwnerRoute({ kind: 'item', id: subject.id })} state={navigationState}>{messages.media.nav}</Link></Button>
                  <CatalogActions item={subject} operation={operation} online={online} canWrite={canWrite} />
                </section>}
                <p className="max-w-prose text-sm leading-relaxed text-muted-foreground">{text.future}</p>
                {readAt > 0 && <p className="text-sm text-muted-foreground">{text.readAt}：{new Intl.DateTimeFormat('zh-TW', { dateStyle: 'short', timeStyle: 'short' }).format(readAt)}</p>}
              </>}
    <CatalogReviewDialog operation={operation} online={permitted} networkOnline={online} sessionChecking={auth.isFetching} onReadCurrent={readCurrent} onSessionLost={candidateSessionLost} scanDraft={scanDraft} scanHandoffRequested={scanHandoffRequested} />
  </div>
}
