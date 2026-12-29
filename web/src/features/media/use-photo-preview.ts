import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { ApiError } from '@/lib/api/client'
import type { Media, MediaLinkView } from '@/lib/api/media'
import { fetchMediaContent } from '@/lib/api/media-content'
import type { MediaMembership, OwnerMedia } from './model'

type Target = MediaLinkView | Media
type Preview = { target: Target; url?: string; failure?: 'rate' | 'unavailable' | 'invalid'; retryAfterSeconds?: number }

// Bind each foreground read to an exact owner list or selected membership.
// Nothing in the query cache or history can reopen it without a user action.
export function usePhotoPreview(source: OwnerMedia | MediaMembership | undefined, sessionLost: (mandatory: boolean) => void) {
  const active = useRef<{ controller: AbortController; url?: string } | undefined>(undefined)
  const [preview, setPreview] = useState<Preview>()
  const [snapshot, setSnapshot] = useState(source)
  if (snapshot !== source) { setSnapshot(source); setPreview(undefined) }
  const release = useCallback(() => {
    const old = active.current
    active.current = undefined
    old?.controller.abort()
    if (old?.url) URL.revokeObjectURL(old.url)
  }, [])
  const close = useCallback(() => { release(); setPreview(undefined) }, [release])
  useLayoutEffect(() => {
    if (!source) return
    const hide = () => { if (document.visibilityState !== 'visible') flushSync(close) }
    document.addEventListener('visibilitychange', hide)
    return () => { document.removeEventListener('visibilitychange', hide); release() }
  }, [source, close, release])

  async function open(target: Target) {
    if (!source || document.visibilityState !== 'visible') return
    const belongs = 'media' in source ? source.media === target : 'media' in target && source.links.includes(target)
    if (!belongs) return
    release()
    const controller = new AbortController()
    active.current = { controller }
    setPreview({ target })
    try {
      const blob = await fetchMediaContent('media' in target ? target.media : target, controller.signal)
      if (active.current?.controller !== controller || document.visibilityState !== 'visible') return
      const url = URL.createObjectURL(blob)
      active.current.url = url
      setPreview({ target, url })
    } catch (error) {
      if (active.current?.controller !== controller) return
      release()
      if (error instanceof ApiError && (error.status === 401 || error.code === 'PASSWORD_CHANGE_REQUIRED')) {
        setPreview(undefined)
        sessionLost(error.code === 'PASSWORD_CHANGE_REQUIRED')
      } else if (error instanceof ApiError && (error.status === 429 || error.status === 503)) {
        setPreview({ target, failure: error.status === 429 ? 'rate' : 'unavailable', retryAfterSeconds: error.retryAfterSeconds })
      } else setPreview({ target, failure: 'invalid' })
    }
  }
  function failed(url: string) {
    if (active.current?.url !== url || !preview) return
    release()
    setPreview({ target: preview.target, failure: 'invalid' })
  }
  return { enabled: !!source, preview: source ? preview : undefined, open, close, failed }
}
