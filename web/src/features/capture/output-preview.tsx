import { useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { mutationControl as control } from '@/components/mutation-review'
import { messages } from '@/lib/messages'
import type { CapturePhoto } from './album'
import { renderCapturedPhoto } from './render'

const text = messages.capture

export type Output = { blob: Blob; url: string; format: string; bytes: number; width: number; height: number }

// The workspace unmounts this preview on suspension, session loss or selection
// change. Never replace the editable frame with a lossy rendered derivative.
export function OutputPreview({ photo, locked, children, saveDisabled, onSave }: { saveDisabled?: boolean; onSave?: (output: Output) => void; photo: CapturePhoto; locked: boolean; children: ReactNode }) {
  const [output, setOutput] = useState<Output>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const task = useRef<AbortController | undefined>(undefined)
  const url = useRef<string | undefined>(undefined)

  function release() {
    task.current?.abort()
    task.current = undefined
    if (url.current) URL.revokeObjectURL(url.current)
    url.current = undefined
  }
  useLayoutEffect(() => release, [])

  function close() {
    release()
    setBusy(false); setOutput(undefined)
  }
  async function preview() {
    if (locked || task.current || document.visibilityState !== 'visible') return
    const controller = new AbortController()
    task.current = controller
    setBusy(true); setError(undefined)
    try {
      const result = await renderCapturedPhoto(photo.frame, photo.geometry, controller.signal)
      if (controller.signal.aborted || document.visibilityState !== 'visible') return
      if (result.kind !== 'rendered') {
        setError(result.kind === 'busy' ? text.frameErrors.busy : result.kind === 'timeout' ? text.outputTimeout
          : result.kind === 'too-large' ? text.fileErrors['too-large'] : text.outputFailed)
        return
      }
      url.current = URL.createObjectURL(result.blob)
      setOutput({ blob: result.blob, url: url.current, format: result.blob.type === 'image/png' ? 'PNG' : 'JPEG',
        bytes: result.blob.size, width: result.width, height: result.height })
    } catch {
      if (!controller.signal.aborted) setError(text.outputFailed)
    } finally {
      if (task.current === controller) { task.current = undefined; setBusy(false) }
    }
  }
  return <>
    {output ? <figure className="min-w-0 space-y-2">
      <img className="max-h-[32rem] w-full rounded-md bg-muted object-contain" alt={text.outputImage} src={output.url} draggable={false}
        onError={() => { if (url.current === output.url) { close(); setError(text.outputFailed) } }} />
      <figcaption role="status" className="text-base tabular-nums">{output.format} · {output.width} × {output.height} px · {output.bytes.toLocaleString('zh-TW')} {text.outputBytes}</figcaption>
    </figure> : children}
    <div className="min-w-0 space-y-2">
      <Button type="button" variant="outline" className={control} disabled={locked} aria-expanded={!!output}
        onClick={() => { if (busy || output) close(); else void preview() }}>
        {busy ? text.cancelOutput : output ? text.closeOutput : text.showOutput}
      </Button>
      {output && onSave && <Button type="button" className={`${control} w-full`} disabled={locked || saveDisabled} onClick={() => onSave(output)}>{text.prepareSave}</Button>}
      <p className="text-sm leading-relaxed text-muted-foreground">{text.outputHelp}</p>
      {busy && <p role="status">{text.preparingOutput}</p>}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
    </div>
  </>
}
