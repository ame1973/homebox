import { useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { Button } from '@/components/ui/button'
import { mutationControl as control } from '@/components/mutation-review'
import { readMediaOwner } from '@/features/media/model'
import { ApiError } from '@/lib/api/client'
import type { MediaRouteScope } from '@/lib/media-navigation'
import { messages } from '@/lib/messages'
import { subscribeSessionCleared } from '@/lib/session-lifecycle'
import { quoteExactText } from '@/lib/text-literal'

const text = messages.capture

type Check = 'pending' | 'missing' | 'failed' | { label: string; revision: number }

// Keep only the displayed fields for this foreground visit. An owner lookup
// must not read media, populate a shared cache or reset the editing workspace.
export function OwnerCheck({ scope, onDenied }: { scope: MediaRouteScope; onDenied: (mandatory: boolean) => void }) {
  const [check, setCheck] = useState<Check>()
  const pending = useRef<AbortController | undefined>(undefined)
  useLayoutEffect(() => {
    const cancel = () => { pending.current?.abort(); pending.current = undefined }
    const clear = () => { cancel(); setCheck(undefined) }
    const hide = () => { if (document.visibilityState !== 'visible') flushSync(clear) }
    const unsubscribe = subscribeSessionCleared(clear)
    document.addEventListener('visibilitychange', hide)
    window.addEventListener('pagehide', clear)
    return () => {
      cancel(); unsubscribe()
      document.removeEventListener('visibilitychange', hide)
      window.removeEventListener('pagehide', clear)
    }
  }, [])

  async function lookup() {
    if (pending.current || document.visibilityState !== 'visible' || !navigator.onLine) return
    const controller = new AbortController()
    pending.current = controller
    setCheck('pending')
    try {
      const owner = await readMediaOwner(scope, controller.signal)
      if (controller.signal.aborted || document.visibilityState !== 'visible') return
      const label = owner.kind === 'unit' ? quoteExactText(owner.value.asset_code)
        : owner.kind === 'location' ? `${quoteExactText(owner.value.name)} (${quoteExactText(owner.value.code)})`
          : quoteExactText(owner.value.name)
      setCheck({ label, revision: owner.value.revision })
    } catch (error) {
      if (controller.signal.aborted) return
      if (error instanceof ApiError && (error.status === 401 || error.code === 'PASSWORD_CHANGE_REQUIRED')) {
        onDenied(error.code === 'PASSWORD_CHANGE_REQUIRED')
        return
      }
      setCheck(error instanceof ApiError && (error.status === 404 || error.code === 'NOT_FOUND') ? 'missing' : 'failed')
    } finally {
      if (pending.current === controller) pending.current = undefined
    }
  }

  return <div className="min-w-0 space-y-2 pt-2">
    <Button type="button" variant="outline" className={control} disabled={check === 'pending'} onClick={() => { void lookup() }}>{text.checkOwner}</Button>
    <div role="status" className="min-w-0 space-y-1 [overflow-wrap:anywhere]">
      {check === 'pending' ? text.checkingOwner : check === 'failed' ? text.ownerFailed : check === 'missing' ? text.ownerMissing
        : check && <><p className="text-sm text-muted-foreground">{text.checkedOwner} · {messages.media.version}：{check.revision}</p>
          <p className="whitespace-pre-wrap text-lg font-semibold">{check.label}</p></>}
    </div>
  </div>
}
