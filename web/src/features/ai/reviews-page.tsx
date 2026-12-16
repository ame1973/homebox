import { useCallback, useEffect, useRef, useState } from 'react'
import { Link } from 'react-router'
import { LoaderCircle, RefreshCw, WifiOff } from 'lucide-react'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Field, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { mutationControl as control } from '@/components/mutation-review'
import { useReadOnlyStatus } from '@/features/system/use-read-only-status'
import { fetchReviewPage, type Review, type ReviewPageQuery } from '@/lib/api/reviews'
import { messages } from '@/lib/messages'
import { subscribeSessionCleared } from '@/lib/session-lifecycle'
import { quoteExactText } from '@/lib/text-literal'
import { useReviewInspection } from './use-review-inspection'

const text = messages.aiReviews
const statusKey = ['reviews', 'page'] as const
const states = Object.keys(text.states) as Review['state'][]
const number = new Intl.NumberFormat('zh-TW')

function ReviewDetails({ review, onInspect, disabled = false, nested = false }: { review: Review; onInspect?: (review: Review, trigger: HTMLButtonElement) => void; disabled?: boolean; nested?: boolean }) {
  const Heading = nested ? 'h4' : 'h2'
  const literal = (value: string | null) => value === null ? text.missing : quoteExactText(value)
  const instant = (value: string | null) => value === null ? text.missing : <time dateTime={value}>{value}</time>
  const fields = [
    [text.id, literal(review.id)], [text.item, literal(review.item_id)], [text.field, literal(review.field_key)],
    [text.revision, number.format(review.revision)], [text.raw, literal(review.raw_value)],
    [text.corrected, literal(review.corrected_value)], [text.effective, literal(review.effective_value)],
    [text.media, literal(review.media_id)], [text.job, literal(review.source_job_id)], [text.model, literal(review.model_id)],
    [text.confidence, review.confidence === null ? text.missing : String(review.confidence)],
    [text.reviewedAt, instant(review.reviewed_at)],
  ]
  return <Card className="[--card-spacing:--spacing(6)]"><CardContent className="space-y-5 pt-6">
    <Heading className="text-xl font-semibold">{text.states[review.state]}</Heading>
    <dl className="grid min-w-0 gap-x-6 gap-y-4 border-t pt-5 sm:grid-cols-2">{fields.map(([label, value]) => <div key={label as string} className="min-w-0 space-y-1"><dt className="font-medium">{label}</dt><dd className="[overflow-wrap:anywhere]">{value}</dd></div>)}</dl>
    {onInspect && <Button type="button" variant="outline" className={control} disabled={disabled} aria-label={`${text.inspect} ${quoteExactText(review.id)}`} onClick={(event) => onInspect(review, event.currentTarget)}>{text.inspect}</Button>}
  </CardContent></Card>
}

export default function AIReviewsPage() {
  const scope = useRef<ReviewPageQuery>({ limit: 20 })
  const reading = useRef(false)
  const inspectionTrigger = useRef<HTMLButtonElement | null>(null)
  const inspectionHeading = useRef<HTMLHeadingElement | null>(null)
  const [inspectionFocus, setInspectionFocus] = useState(0)
  const [filter, setFilter] = useState<Review['state'] | ''>('')
  const [switching, setSwitching] = useState(false)
  const read = useCallback((signal: AbortSignal) => fetchReviewPage(scope.current, signal), [])
  const { valid, online, blocked, transitioning, fetching, waiting, error, checking, status, refresh, sessionLost } =
    useReadOnlyStatus('/ai/reviews', statusKey, read)
  const { inspection, inspect, clear: clearInspection } = useReviewInspection(sessionLost)
  const enabled = valid && online && !blocked && !transitioning && !fetching && !switching
  const page = status.data

  useEffect(() => { if (inspectionFocus) inspectionHeading.current?.focus() }, [inspectionFocus])
  useEffect(() => {
    // The cursor may contain private identities; discard it after session loss or an offline transition.
    const reset = () => { scope.current = { limit: 20, ...(scope.current.state ? { state: scope.current.state } : {}) } }
    window.addEventListener('offline', reset)
    const unsubscribe = subscribeSessionCleared(reset)
    return () => { window.removeEventListener('offline', reset); unsubscribe() }
  }, [])

  async function openPage(next: ReviewPageQuery) {
    if (!enabled || reading.current) return
    reading.current = true
    clearInspection()
    scope.current = next
    setSwitching(true)
    try { await refresh() } finally { reading.current = false; setSwitching(false) }
  }
  function firstPage(state: Review['state'] | '') {
    return { limit: 20, ...(state ? { state } : {}) }
  }
  function openInspection(value: Review, trigger?: HTMLButtonElement) {
    if (trigger) inspectionTrigger.current = trigger
    setInspectionFocus((current) => current + 1)
    void inspect(value)
  }
  function closeInspection() {
    clearInspection()
    const target = inspectionTrigger.current
    if (target?.isConnected && !target.disabled) target.focus()
    else document.getElementById('main')?.focus()
  }

  return <div className="min-w-0 space-y-7 py-8 md:py-10">
    <header className="flex min-w-0 flex-wrap items-start justify-between gap-4">
      <div className="min-w-0 space-y-3"><h1 className="text-3xl leading-snug font-semibold [overflow-wrap:anywhere] md:text-4xl">{text.title}</h1><p className="max-w-prose text-base leading-relaxed text-muted-foreground">{text.intro}</p></div>
      <div className="flex max-w-full flex-wrap gap-2"><Button asChild variant="outline" className={control}><Link to="/settings">{text.back}</Link></Button>
        <Button type="button" variant="outline" className={`${control} gap-2`} disabled={!enabled} onClick={() => { void openPage(firstPage(filter)) }}><RefreshCw aria-hidden="true" className={`size-4 ${fetching || switching ? 'animate-spin motion-reduce:animate-none' : ''}`} />{text.refresh}</Button></div>
    </header>
    {!valid ? <Alert role="alert" className="p-4"><AlertDescription className="text-base">{text.invalidRoute}</AlertDescription></Alert>
      : blocked ? <Alert role="alert" className="p-4"><AlertDescription className="space-y-3 text-base"><p>{text.sessionCleared}</p><Button asChild variant="outline" className={control}><Link to="/login" state={{ notice: 'expired', returnTo: '/ai/reviews' }}>{messages.scan.signIn}</Link></Button></AlertDescription></Alert>
        : !online ? <Alert role="status" className="p-4"><WifiOff aria-hidden="true" /><AlertTitle>{text.offline}</AlertTitle><AlertDescription className="text-base">{text.offlineHelp}</AlertDescription></Alert>
          : waiting && !error || switching ? <p role="status" className="flex min-h-24 items-center gap-3 text-base"><LoaderCircle aria-hidden="true" className="size-6 animate-spin motion-reduce:animate-none" />{checking ? text.checking : text.loading}</p>
            : error ? <Alert role="alert" className="p-4"><AlertDescription className="text-base">{text.readError}</AlertDescription></Alert>
              : page && <div className="max-w-3xl space-y-5">
                <p className="text-base leading-relaxed">{text.pageHelp}</p><p className="text-base leading-relaxed text-muted-foreground">{text.privacyHelp}</p>
                <p className="text-base leading-relaxed text-muted-foreground">{text.effectiveHelp} {text.confidenceHelp}</p>
                <Field className="max-w-xs"><FieldLabel htmlFor="ai-review-filter" className="text-base">{text.filter}</FieldLabel><NativeSelect id="ai-review-filter" value={filter} disabled={!enabled} className="w-full [&_select]:min-h-12 [&_select]:text-base" onChange={(event) => {
                  const value = event.target.value
                  if (value !== '' && !Object.hasOwn(text.states, value)) return
                  const selected = value as Review['state'] | ''
                  setFilter(selected)
                  void openPage(firstPage(selected))
                }}><NativeSelectOption value="">{text.all}</NativeSelectOption>{states.map((value) => <NativeSelectOption key={value} value={value}>{text.states[value]}</NativeSelectOption>)}</NativeSelect></Field>
                {inspection && <section aria-labelledby="ai-review-inspection-title" className="space-y-4 rounded-lg border bg-card p-5">
                  <div className="flex flex-wrap items-start justify-between gap-3"><div className="space-y-2"><h2 id="ai-review-inspection-title" ref={inspectionHeading} tabIndex={-1} className="rounded-sm text-xl font-semibold focus-visible:outline-2 focus-visible:outline-ring">{text.inspectionTitle}</h2><p className="text-base leading-relaxed">{text.inspectionHelp}</p></div><Button type="button" variant="outline" className={control} onClick={closeInspection}>{text.closeInspection}</Button></div>
                  {inspection.phase === 'loading' ? <p role="status">{text.inspectionLoading}</p> : inspection.phase === 'error' ? <Alert role="alert" className="p-4"><AlertDescription className="space-y-3 text-base"><p>{text.inspectionError}</p><Button type="button" variant="outline" className={control} onClick={() => openInspection(inspection.original)}>{text.retryInspection}</Button></AlertDescription></Alert> : <>
                    <p role="status">{text.inspectionReady}</p>
                    {inspection.changed && <Alert role="status" className="p-4"><AlertDescription className="text-base">{text.inspectionChanged}</AlertDescription></Alert>}
                    <section className="min-w-0 space-y-3"><h3 className="text-lg font-semibold">{text.itemSource}</h3><dl className="grid min-w-0 gap-x-6 gap-y-4 sm:grid-cols-2">{[
                      [text.item, quoteExactText(inspection.source.item.id)], [text.itemRevision, number.format(inspection.source.item.revision)],
                      ...(Object.entries(messages.catalog.fields) as [keyof typeof messages.catalog.fields, string][]).map(([key, label]) => {
                        const value = inspection.source.item[key]
                        return [label, value === null ? text.missing : typeof value === 'number' ? number.format(value) : quoteExactText(value)]
                      }),
                    ].map(([label, value]) => <div key={label} className="min-w-0 space-y-1"><dt className="font-medium">{label}</dt><dd className="[overflow-wrap:anywhere]">{value}</dd></div>)}</dl></section>
                    <section className="space-y-3"><h3 className="text-lg font-semibold">{text.currentCandidate}</h3><ReviewDetails review={inspection.source.review} nested /></section>
                  </>}
                </section>}
                {page.data.length === 0 ? <p role="status" className="py-4">{text.empty}</p> : <ul className="space-y-4">{page.data.map((review) => <li key={review.id}><ReviewDetails review={review} disabled={!enabled} onInspect={(value, trigger) => openInspection(value, trigger)} /></li>)}</ul>}
                {page.next_cursor && <Button type="button" variant="outline" className={control} disabled={!enabled} onClick={() => { void openPage({ ...firstPage(filter), cursor: page.next_cursor! }) }}>{text.next}</Button>}
              </div>}
  </div>
}
