import { useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { Link } from 'react-router'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import { mutationControl as control } from '@/components/mutation-review'
import { CatalogError } from '@/features/catalog/catalog-error'
import { catalogDisplay } from '@/features/catalog/display'
import { HoldingListPath } from '@/features/holdings/holding-fields'
import { readLocationTree, type LocationTree } from '@/features/locations/tree'
import { fetchCSRF } from '@/lib/api/auth'
import { ApiError, validText } from '@/lib/api/client'
import { orderedUTF8, pathIDSchema } from '@/lib/api/domain'
import { fetchUnitIdentifierPage, type UnitIdentifierMatch, type UnitIdentifierPage } from '@/lib/api/unit-identifiers'
import { addressableItem } from '@/lib/catalog-navigation'
import { unitRoute } from '@/lib/holding-navigation'
import { mediaOwnerRoute } from '@/lib/media-navigation'
import { messages } from '@/lib/messages'
import { quoteExactText } from '@/lib/text-literal'
import { unitLookup as text } from './unit-lookup-messages'

const holdings = messages.holdings

type Step = { cursor: string; after: string }
type Result = 'pending' | 'invalid' | ApiError | { page: UnitIdentifierPage; trail: Step[]; locations?: LocationTree }

function exactValue(raw: string, json: boolean) {
  try {
    const value: unknown = json ? JSON.parse(raw) : raw
    return typeof value === 'string' && validText(value, 1, 10000) ? value : undefined
  } catch { return undefined }
}

function Match({ row, locations }: { row: UnitIdentifierMatch; locations?: LocationTree }) {
  const id = quoteExactText(row.unit_id)
  return <li className="min-w-0 space-y-2 p-4 [overflow-wrap:anywhere]">
    <h2 className="whitespace-pre-wrap text-lg font-semibold">{quoteExactText(row.item_name)}</h2>
    <p className="font-medium">{[row.asset_code_match && text.asset, row.serial_number_match && text.serial].filter(Boolean).join('、')}</p>
    <p className="whitespace-pre-wrap text-sm leading-relaxed text-muted-foreground">
      {messages.scan.itemID}：{quoteExactText(row.item_id)}（{catalogDisplay('status', row.item_status)}）<br />
      {text.unit}：{id}（{holdings.statuses[row.unit_status]}）<br />
      {text.location}：{row.location_id === null ? holdings.unknownLocation : quoteExactText(row.location_id)}
    </p>
    {locations && row.location_id !== null && (locations.byID.has(row.location_id)
      ? <HoldingListPath locations={locations} locationID={row.location_id} />
      : <p className="text-sm">{text.missingPath}</p>)}
    <div className="flex flex-wrap gap-2">
      {pathIDSchema.safeParse(row.unit_id).success ? <>
        <Button asChild variant="outline" className={control}><Link to={unitRoute(row.unit_id)} aria-label={`${messages.scan.nativeOpenUnit}：${id}`}>{messages.scan.nativeOpenUnit}</Link></Button>
        <Button asChild variant="outline" className={control}>
          <Link to={mediaOwnerRoute({ kind: 'unit', id: row.unit_id })} aria-label={`${text.unitPhotos}：${id}`}>{text.unitPhotos}</Link>
        </Button>
      </> : <p>{text.unavailable}</p>}
      {addressableItem(row.item_id) && <Button asChild variant="outline" className={control}>
        <Link to={mediaOwnerRoute({ kind: 'item', id: row.item_id })} aria-label={`${text.itemPhotos}：${quoteExactText(row.item_id)}`}>{text.itemPhotos}</Link>
      </Button>}
    </div>
  </li>
}

// Keep identifiers and live cursors local to this foreground visit, never in a
// query key, route or handoff. Editing either input invalidates the entire trail.
export function UnitLookup({ onDenied }: { onDenied: (mandatory: boolean) => void }) {
  const [raw, setRaw] = useState(''), [json, setJSON] = useState(false)
  const [result, setResult] = useState<Result>()
  const active = useRef<AbortController | undefined>(undefined)
  function reset() {
    active.current?.abort(); active.current = undefined
    setResult(undefined)
  }
  function clear() { reset(); setRaw(''); setJSON(false) }
  useLayoutEffect(() => {
    const hide = () => { if (document.visibilityState !== 'visible') flushSync(clear) }
    document.addEventListener('visibilitychange', hide)
    return () => { active.current?.abort(); document.removeEventListener('visibilitychange', hide) }
  }, [])

  async function lookup(trail: Step[], withLocations = false) {
    if (active.current || !navigator.onLine || document.visibilityState !== 'visible') return
    const value = exactValue(raw, json)
    if (value === undefined) { setResult('invalid'); return }
    const controller = new AbortController(), { signal } = controller
    active.current = controller
    setResult('pending')
    try {
      // Read the shared hierarchy first so the last read checks the actual
      // matches again, including Units moved while the tree was loading.
      const locations = withLocations ? await readLocationTree(signal) : undefined
      if (signal.aborted) return
      const step = trail.at(-1)
      const csrfToken = await fetchCSRF(signal)
      if (signal.aborted) return
      const page = await fetchUnitIdentifierPage({ value, limit: 20, ...(step && { cursor: step.cursor }) }, { csrfToken, signal })
      if (signal.aborted) return
      if (step && page.data[0] && !orderedUTF8([step.after, page.data[0].unit_id]) || trail.some(entry => entry.cursor === page.next_cursor)) {
        throw new ApiError('INVALID_RESPONSE')
      }
      setResult({ page, trail, locations })
    } catch (error) {
      if (signal.aborted) return
      if (error instanceof ApiError && (error.status === 401 || error.code === 'PASSWORD_CHANGE_REQUIRED')) {
        onDenied(error.code === 'PASSWORD_CHANGE_REQUIRED')
        return
      }
      setResult(error instanceof ApiError ? error : new ApiError('UNKNOWN_ERROR'))
    } finally {
      if (active.current === controller) active.current = undefined
    }
  }
  const found = typeof result === 'object' && 'page' in result ? result : undefined
  const cursor = found?.page.next_cursor, last = found?.page.data.at(-1)
  return <div className="min-w-0 max-w-3xl space-y-5">
    <form noValidate onSubmit={event => { event.preventDefault(); void lookup([]) }} className="space-y-4 rounded-lg border p-4">
      <label htmlFor="unit-identifier" className="block font-medium">{text.input}</label>
      <p id="identifier-help" className="text-sm leading-relaxed text-muted-foreground">{text.help}</p>
      <Textarea id="unit-identifier" value={raw} rows={2} autoComplete="off" autoCapitalize="none" autoCorrect="off" spellCheck={false}
        aria-invalid={result === 'invalid'} aria-describedby={result === 'invalid' ? 'identifier-error' : 'identifier-help'}
        onChange={event => { reset(); setRaw(event.target.value) }} className="min-h-20 text-base md:text-base" />
      {result === 'invalid' && <p role="alert" id="identifier-error">{text.invalid}</p>}
      <label className="flex min-h-12 items-center gap-3"><input type="checkbox" className="size-5 shrink-0" checked={json} onChange={event => { reset(); setJSON(event.target.checked) }} />{text.json}</label>
      <div className="flex flex-wrap gap-2">
        <Button type="submit" className={control} disabled={result === 'pending'}>{text.search}</Button>
        <Button type="button" variant="outline" className={control} onClick={clear}>{text.clear}</Button>
      </div>
    </form>
    {result === 'pending' && <p role="status">{messages.scan.searching}</p>}
    {result instanceof ApiError && <CatalogError error={result} />}
    {found && <section className="space-y-4" aria-label={text.results}>
      <p role="status">{found.page.data.length ? `${messages.catalog.pageCount}${found.page.data.length}` : text.empty}</p>
      {found.page.data.length > 0 && <>
        <p className="text-sm leading-relaxed text-muted-foreground">{text.note}</p>
        <Button type="button" variant="outline" className={control} onClick={() => void lookup(found.trail, true)}>{text.showPaths}</Button>
        {found.locations && <p className="text-sm leading-relaxed text-muted-foreground">{text.pathsHelp}</p>}
        <ul className="divide-y rounded-lg border">{found.page.data.map(row => <Match key={row.unit_id} row={row} locations={found.locations} />)}</ul>
      </>}
      <div className="flex flex-wrap gap-2">
        {found.trail.length > 0 && <Button variant="outline" className={control} onClick={() => void lookup(found.trail.slice(0, -1))}>{messages.catalog.previousPage}</Button>}
        {cursor && last && <Button variant="outline" className={control} onClick={() => void lookup([...found.trail, { cursor, after: last.unit_id }])}>{text.next}</Button>}
      </div>
    </section>}
  </div>
}
