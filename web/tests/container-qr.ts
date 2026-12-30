import { BinaryBitmap, ChecksumException, FormatException, HybridBinarizer, NotFoundException, QRCodeReader, RGBLuminanceSource } from '@zxing/library'

// Match the camera worker's three scan directions. The finder can mistake data
// modules for a finder pattern. Never use the expected URL to select a result.
export function decodeRoomLabel(pixels: Uint8ClampedArray, width: number): string {
  if (!Number.isInteger(width) || width < 29 * 4 || width > 185 * 4 || pixels.length !== width * width) {
    throw new Error('Invalid label raster')
  }
  let frame = pixels
  for (let turn = 0; ; turn++) {
    const source = new RGBLuminanceSource(frame, width, width)
    try {
      return new QRCodeReader().decode(new BinaryBitmap(new HybridBinarizer(source))).getText()
    } catch (error) {
      if (turn === 2 || !(error instanceof NotFoundException || error instanceof ChecksumException || error instanceof FormatException)) throw error
    }
    const rotated = new Uint8ClampedArray(frame.length)
    for (let y = 0; y < width; y++) for (let x = 0; x < width; x++) {
      rotated[(width - 1 - x) * width + y] = frame[y * width + x]!
    }
    frame = rotated
  }
}
