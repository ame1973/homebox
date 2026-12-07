import { expect, it, vi } from 'vitest'
import { readAllMetadata } from './metadata'

it('does not invoke a page reader after the caller has already cancelled', async () => {
  const controller = new AbortController()
  controller.abort()
  const readPage = vi.fn().mockResolvedValue({ data: [{ id: 'private' }], next_cursor: null })

  await expect(readAllMetadata(readPage, controller.signal)).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(readPage).not.toHaveBeenCalled()
})

it('discards a late page and never reads its continuation after cancellation', async () => {
  const controller = new AbortController()
  let finish: ((page: { data: { id: string }[]; next_cursor: string }) => void) | undefined
  const readPage = vi.fn().mockImplementation(() => new Promise((resolve) => { finish = resolve }))
  const result = readAllMetadata(readPage, controller.signal)
  controller.abort()
  finish?.({ data: [{ id: 'private' }], next_cursor: 'next' })

  await expect(result).rejects.toMatchObject({ code: 'REQUEST_ABORTED' })
  expect(readPage).toHaveBeenCalledTimes(1)
})
