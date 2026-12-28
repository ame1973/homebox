import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { ApiError } from '@/lib/api/client'
import type { MediaLinkView } from '@/lib/api/media'
import { fetchMediaContent } from '@/lib/api/media-content'
import type { OwnerMedia } from './model'

type Preview = { link: MediaLinkView; url?: string; failed?: boolean }

// A single foreground read belongs to this exact owner snapshot. Nothing in
// the query cache or history can open it again without a new user action.
export function usePhotoPreview(source: OwnerMedia | undefined, sessionLost: (mandatory: boolean) => void) {
  const active = useRef<{ controller: AbortController; url?: string } | undefined>(undefined)
  const [preview, setPreview] = useState<Preview>()
  const [owner, setOwner] = useState(source)
  if (owner !== source) { setOwner(source); setPreview(undefined) }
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

  async function open(link: MediaLinkView) {
    if (!source?.links.includes(link) || document.visibilityState !== 'visible') return
    release()
    const controller = new AbortController()
    active.current = { controller }
    setPreview({ link })
    try {
      const blob = await fetchMediaContent(link.media, controller.signal)
      if (active.current?.controller !== controller || document.visibilityState !== 'visible') return
      const url = URL.createObjectURL(blob)
      active.current.url = url
      setPreview({ link, url })
    } catch (error) {
      if (active.current?.controller !== controller) return
      release()
      if (error instanceof ApiError && (error.status === 401 || error.code === 'PASSWORD_CHANGE_REQUIRED')) {
        setPreview(undefined)
        sessionLost(error.code === 'PASSWORD_CHANGE_REQUIRED')
      } else setPreview({ link, failed: true })
    }
  }
  function failed(url: string) {
    if (active.current?.url !== url || !preview) return
    release()
    setPreview({ link: preview.link, failed: true })
  }
  return { preview: source ? preview : undefined, open, close, failed }
}
