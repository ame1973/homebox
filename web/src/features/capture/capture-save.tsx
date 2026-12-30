import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Button } from '@/components/ui/button'
import { mutationControl as control } from '@/components/mutation-review'
import { freezeMediaCommand, mediaCommandReadRoots, sendMediaCommand, type MediaCommand } from '@/features/media/commands'
import { readMediaMembership, readMediaOwner, readOwnerMedia } from '@/features/media/model'
import { fetchCSRF } from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { uploadMedia, type MediaUploadResult } from '@/lib/api/media-upload'
import type { MediaOwner } from '@/lib/api/media-writes'
import type { MediaRouteScope } from '@/lib/media-navigation'
import { messages } from '@/lib/messages'
import { uncertainMutationFailure } from '@/lib/reviewed-command'
import { quoteExactText } from '@/lib/text-literal'
import { useOnline } from '@/lib/use-online'
import type { Output } from './output-preview'
import { captureOwnerLabel } from './owner-label'

const text = messages.capture, media = messages.media
export type CaptureTarget = { scope: MediaRouteScope; uploadPaused?: boolean; onDenied: (mandatory: boolean) => void }
type Attach = Extract<MediaCommand, { kind: 'attach' }>
type Step = { kind: 'upload'; owner: MediaOwner; key: string } | { kind: 'uploaded'; receipt: MediaUploadResult }
  | { kind: 'attach'; receipt: MediaUploadResult; command: Attach }

function feedback(error: ApiError, step: Step | undefined, uncertain: boolean) {
  if (step?.kind === 'upload' && error.status === 404) return text.uploadDisabled
  if (error.status === 413) return text.fileErrors['too-large']
  if (error.status === 429) return step?.kind === 'attach' && !uncertain ? text.linkRate : text.saveRate
  if (error.status === 503) return text.busyService
  if (error.code === 'MEDIA_COVER_CONFLICT') return media.coverConflict
  if (error.code === 'REVISION_CONFLICT') return text.stale
  return text.saveError
}

// This review owns one immutable rendered Blob. Do not put the bytes, key or
// receipt in router state, persistent storage or a background mutation queue.
export function CaptureSave({ target: { scope: { kind, id }, onDenied, uploadPaused }, output, active, description, cover, order, onBack, onLinked }: {
  target: CaptureTarget; output: Omit<Output, 'url'>; active: boolean; description: string; cover: boolean; order: number
  onBack: () => void; onLinked: () => void
}) {
  const client = useQueryClient(), online = useOnline()
  const [step, setStep] = useState<Step>(), [error, setError] = useState<ApiError>()
  const [busy, setBusy] = useState(true), [uncertain, setUncertain] = useState(false), [decoded, setDecoded] = useState(false)
  const task = useRef<AbortController | null>(null), image = useRef<HTMLImageElement>(null), heading = useRef<HTMLHeadingElement>(null)
  const owner = step?.kind === 'attach' ? step.command.owner.owner : step?.kind === 'upload' ? step.owner : undefined
  const key = step?.kind === 'upload' ? step.key : step?.kind === 'attach' ? step.command.key : undefined
  const paused = step?.kind === 'upload' && uploadPaused
  const sending = step?.kind === 'upload' || step?.kind === 'attach'

  useLayoutEffect(() => {
    const controller = new AbortController(), url = URL.createObjectURL(output.blob)
    task.current = controller
    if (image.current) image.current.src = url
    heading.current?.focus()
    const interrupt = () => task.current?.abort()
    window.addEventListener('offline', interrupt)
    async function prepare() {
      try {
        if (!navigator.onLine) throw new ApiError('NETWORK_ERROR')
        const owner = await readMediaOwner({ kind, id }, controller.signal)
        if (controller.signal.aborted) throw new ApiError('REQUEST_ABORTED')
        setStep({ kind: 'upload', owner, key: crypto.randomUUID() })
      } catch (cause) {
        if (task.current !== controller) return
        if (cause instanceof ApiError && (cause.status === 401 || cause.code === 'PASSWORD_CHANGE_REQUIRED')) onDenied(cause.code === 'PASSWORD_CHANGE_REQUIRED')
        else setError(cause instanceof ApiError ? cause : new ApiError('UNKNOWN_ERROR'))
      } finally {
        if (task.current === controller) { task.current = null; setBusy(false) }
      }
    }
    void prepare()
    return () => {
      window.removeEventListener('offline', interrupt)
      interrupt(); task.current = null
      URL.revokeObjectURL(url)
    }
  }, [output, kind, id, onDenied])

  useLayoutEffect(() => {
    if (!active) task.current?.abort()
  }, [active])

  // The pending state removes the action. Restore its lost focus, but never
  // move away from another control the user reached while waiting.
  const restoreHeading = useRef(false)
  useLayoutEffect(() => {
    if (busy && active) return
    if (restoreHeading.current && active && document.visibilityState === 'visible' && document.activeElement === document.body) {
      heading.current?.focus()
    }
    restoreHeading.current = false
  }, [active, busy])

  async function proceed(trigger: HTMLButtonElement) {
    if (!step || paused || task.current || !active || !decoded || !navigator.onLine || document.visibilityState !== 'visible') return
    restoreHeading.current = document.activeElement === trigger
    const controller = new AbortController(), { signal } = controller
    task.current = controller; setBusy(true); setError(undefined)
    let sent = false
    function check() {
      if (signal.aborted || document.visibilityState !== 'visible' || !navigator.onLine) throw new ApiError('REQUEST_ABORTED')
    }
    try {
      if (step.kind === 'uploaded') {
        // The acknowledgement may be old. Collect both complete, current scopes
        // and check the image identity before proposing a separate link.
        const current = await readOwnerMedia({ kind, id }, signal)
        check()
        const membership = await readMediaMembership(step.receipt.id, signal)
        check()
        if (membership.media.verification !== 'verified' || membership.media.sha256 !== step.receipt.sha256) throw new ApiError('INVALID_RESPONSE')
        const command = freezeMediaCommand({ kind: 'attach', owner: current, membership, body: { description, is_cover: cover, sort_order: order } })
        if (command.kind === 'attach') setStep({ ...step, kind: 'attach', command })
      } else {
        const csrfToken = await fetchCSRF(signal)
        check()
        sent = true
        if (step.kind === 'upload') {
          const receipt = await uploadMedia(output.blob, { csrfToken, signal, idempotencyKey: step.key })
          check()
          if (receipt.width !== output.width || receipt.height !== output.height || receipt.mime_type !== output.blob.type) throw new ApiError('INVALID_RESPONSE')
          setStep({ kind: 'uploaded', receipt })
        } else {
          await sendMediaCommand(step.command, csrfToken, signal)
          check()
          onLinked()
        }
        setUncertain(false)
      }
    } catch (cause) {
      if (task.current !== controller) return
      const failure = cause instanceof ApiError ? cause : new ApiError('UNKNOWN_ERROR')
      if (failure.status === 401 || failure.code === 'PASSWORD_CHANGE_REQUIRED') { onDenied(failure.code === 'PASSWORD_CHANGE_REQUIRED'); return }
      setError(failure)
      // A later failed CSRF read or rate limit cannot disprove an earlier commit.
      if (uncertain || sent && (signal.aborted || uncertainMutationFailure(failure))) setUncertain(true)
      else if (step.kind === 'attach' && failure.status === 409) setStep({ kind: 'uploaded', receipt: step.receipt })
    } finally {
      if (sent && task.current === controller) for (const queryKey of step.kind === 'attach' ? mediaCommandReadRoots(step.command) : [['media']]) {
        void client.invalidateQueries({ queryKey, refetchType: 'none' })
      }
      if (task.current === controller) { task.current = null; setBusy(false) }
    }
  }

  return <section aria-labelledby="capture-save-title" className="max-w-2xl space-y-4 [overflow-wrap:anywhere]">
    <h2 ref={heading} id="capture-save-title" tabIndex={-1} className="text-2xl font-semibold focus-visible:outline-2">{step?.kind === 'attach' ? media.attachReviewTitle : step?.kind === 'uploaded' ? text.uploaded : text.uploadTitle}</h2>
    <img ref={image} alt={text.outputImage} draggable={false} className="max-h-[35vh] w-full rounded-md bg-muted object-contain" onLoad={() => setDecoded(true)} onError={() => { setDecoded(false); setError(new ApiError('INVALID_RESPONSE')) }} />
    <p className="text-sm tabular-nums">{output.format} · {output.width} × {output.height} px · {output.bytes.toLocaleString('zh-TW')} {text.outputBytes}</p>
    {owner && <p className="whitespace-pre-wrap">{media.ownerKinds[owner.kind]}：{captureOwnerLabel(owner)} · {quoteExactText(owner.value.id)} · {media.version}：{owner.value.revision}</p>}
    {step?.kind === 'upload' && <p>{text.uploadHelp}</p>}
    {step && step.kind !== 'upload' && <p>{media.mediaID}：{quoteExactText(step.receipt.id)}</p>}
    {step?.kind === 'uploaded' && <p role="status">{text.uploadedHelp}</p>}
    {step?.kind === 'attach' && <div className="space-y-2 border-y py-3">
      <p role="status">{media.attachReviewHelp}</p>
      <p>{media.mediaVersion}{step.command.membership.media.revision}；{media.ownerLinkCount}{step.command.owner.links.length}；{media.membershipCount}{step.command.membership.links.length}</p>
      <p>{media.cover}：{cover ? media.yes : media.no}；{media.order}：{order}</p>
      <p className="whitespace-pre-wrap">{media.description}：{quoteExactText(description)}</p>
      {step.command.owner.links.some(link => link.media_id === step.receipt.id) && <p role="alert">{media.alreadyLinked}</p>}
    </div>}
    {key && <p className="text-sm text-muted-foreground">{media.requestKey}：{key}</p>}
    {busy && <p role="status">{!step ? text.checkingOwner : step.kind === 'uploaded' ? media.mediaLoading : step.kind === 'upload' ? text.uploading : text.linking}</p>}
    {error && <p role="alert">{feedback(error, step, uncertain)}{error.retryAfterSeconds && ` ${messages.auth.seconds}${error.retryAfterSeconds}`}</p>}
    {uncertain && <p role="alert">{text.uncertain}</p>}
    <div className="flex flex-wrap gap-3">
      {step && !busy && <Button type="button" className={control} disabled={paused || !online || !active || !decoded} onClick={event => void proceed(event.currentTarget)}>{uncertain ? text.retryOriginal : step.kind === 'upload' ? text.confirmUpload : step.kind === 'uploaded' ? text.reviewLink : media.confirmAttach}</Button>}
      {busy && sending && <Button type="button" variant="outline" className={control} onClick={() => task.current?.abort()}>{text.stopWaiting}</Button>}
      {!uncertain && !(busy && sending) && <Button type="button" variant="outline" className={control} onClick={onBack}>{step && step.kind !== 'upload' ? text.skipLink : text.returnEdit}</Button>}
    </div>
  </section>
}
