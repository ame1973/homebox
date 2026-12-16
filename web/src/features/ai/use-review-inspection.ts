import { useCallback, useEffect, useRef, useState } from 'react'
import { fetchAdmin } from '@/lib/api/auth'
import { ApiError } from '@/lib/api/client'
import { input } from '@/lib/api/domain'
import { reviewSchema, type Review } from '@/lib/api/reviews'
import { sameRecord } from '@/features/purchases/display'
import { subscribeSessionCleared } from '@/lib/session-lifecycle'
import { readReviewContext, type ReviewContext } from './model'

export type ReviewInspection =
  | Readonly<{ phase: 'loading'; original: Review }>
  | Readonly<{ phase: 'error'; original: Review }>
  | Readonly<{ phase: 'ready'; original: Review; source: ReviewContext; changed: boolean }>

// A selected live page is only a locator. Recheck the session and bracket the
// complete Item-scoped review read before showing the actual selected source.
export function useReviewInspection(onSessionLost: (mandatory: boolean) => void) {
  const [inspection, setInspection] = useState<ReviewInspection>()
  const active = useRef<AbortController | null>(null)
  const mounted = useRef(false)
  const callback = useRef(onSessionLost)
  useEffect(() => { callback.current = onSessionLost }, [onSessionLost])

  const clear = useCallback(() => {
    active.current?.abort()
    active.current = null
    setInspection(undefined)
  }, [])

  useEffect(() => {
    mounted.current = true
    const visibility = () => { if (document.visibilityState !== 'visible') clear() }
    window.addEventListener('offline', clear)
    document.addEventListener('visibilitychange', visibility)
    const unsubscribe = subscribeSessionCleared(clear)
    return () => {
      mounted.current = false
      window.removeEventListener('offline', clear)
      document.removeEventListener('visibilitychange', visibility)
      unsubscribe()
      active.current?.abort()
      active.current = null
    }
  }, [clear])

  const inspect = useCallback(async (value: Review) => {
    if (!mounted.current) return
    if (!navigator.onLine || document.visibilityState !== 'visible') { clear(); return }
    let original: Review
    try { original = input(reviewSchema, value) } catch { clear(); return }
    active.current?.abort()
    const controller = new AbortController()
    active.current = controller
    const live = () => {
      if (mounted.current && active.current === controller && !controller.signal.aborted && (!navigator.onLine || document.visibilityState !== 'visible')) clear()
      return mounted.current && active.current === controller && !controller.signal.aborted && navigator.onLine && document.visibilityState === 'visible'
    }
    setInspection({ phase: 'loading', original })
    try {
      const admin = await fetchAdmin(controller.signal)
      if (!live()) return
      if (admin.must_change_password) { clear(); callback.current(true); return }
      const source = await readReviewContext({ itemID: original.item_id, reviewID: original.id }, controller.signal)
      if (!live()) return
      setInspection({ phase: 'ready', original, source, changed: !sameRecord(original, source.review) })
    } catch (cause) {
      if (!live()) return
      if (cause instanceof ApiError && (cause.status === 401 || cause.code === 'PASSWORD_CHANGE_REQUIRED')) {
        const mandatory = cause.code === 'PASSWORD_CHANGE_REQUIRED'
        clear(); callback.current(mandatory); return
      }
      setInspection({ phase: 'error', original })
    } finally {
      if (active.current === controller) active.current = null
    }
  }, [clear])

  return { inspection, inspect, clear }
}
