import { Button } from '@/components/ui/button'
import { mutationControl as control } from '@/components/mutation-review'
import type { Media, MediaLinkView } from '@/lib/api/media'
import { supportsMediaContent } from '@/lib/api/media-content'
import { messages } from '@/lib/messages'
import type { usePhotoPreview } from './use-photo-preview'

const text = messages.media
export type PhotoController = ReturnType<typeof usePhotoPreview>

export function PhotoPreview({ photo, target }: { photo: PhotoController; target: MediaLinkView | Media }) {
  const media = 'media' in target ? target.media : target
  if (!supportsMediaContent(media)) return media.verification === 'verified' ? <p className="text-sm text-muted-foreground">{text.previewUnavailable}</p> : null
  const preview = photo.preview?.target === target ? photo.preview : undefined
  const toggle = preview ? text.closePreview : text.preview
  const alt = 'media' in target ? target.description.trim() || text.previewAlt : text.previewAlt
  return <div className="min-w-0 space-y-3">
    <Button type="button" className={control} variant={preview ? 'outline' : 'default'} disabled={!photo.enabled} aria-expanded={!!preview} aria-label={`${toggle} ${JSON.stringify(target.id)}`} onClick={() => { if (preview) photo.close(); else void photo.open(target) }}>{toggle}</Button>
    {preview && (preview.failure ? <div className="space-y-2">
        <div role="alert" className="text-base text-destructive">
          <p>{preview.failure === 'rate' ? text.previewRate : preview.failure === 'unavailable' ? text.previewService : text.previewFailed}</p>
          {preview.retryAfterSeconds !== undefined && <p>{messages.auth.seconds}{preview.retryAfterSeconds}</p>}
        </div>
        {preview.failure !== 'invalid' && <Button type="button" className={control} disabled={!photo.enabled}
          aria-label={`${text.retryPreview} ${JSON.stringify(target.id)}`} onClick={() => void photo.open(target)}>{text.retryPreview}</Button>}
      </div>
      : preview.url ? <figure className="min-w-0 overflow-hidden rounded-lg bg-muted">
        <img className="mx-auto max-h-[60dvh] max-w-full object-contain" src={preview.url} alt={alt} draggable={false} onError={() => photo.failed(preview.url!)} />
        <figcaption className="px-3 py-2 text-sm text-muted-foreground tabular-nums">{media.width} × {media.height} px</figcaption>
      </figure> : <p role="status">{text.loadingPreview}</p>)}
  </div>
}
