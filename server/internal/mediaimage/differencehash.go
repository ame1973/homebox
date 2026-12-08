package mediaimage

import (
	"context"
	"fmt"
	"image"
	"math/bits"
)

// DifferenceHashV1Algorithm names the exact pixel interpretation used below.
// The 16-digit value alone does not identify this algorithm or its source.
const DifferenceHashV1Algorithm = "dhash9x8-box-luma299587114-white-v1"

// DifferenceHashV1 is a visual similarity hint, not an identity or content digest.
type DifferenceHashV1 uint64

// String returns 16 lowercase hexadecimal digits in row-major comparison order.
func (hash DifferenceHashV1) String() string { return fmt.Sprintf("%016x", uint64(hash)) }

// Distance returns the number of differing comparison bits, from 0 to 64.
// Both values must have been independently produced with this exact algorithm.
func (hash DifferenceHashV1) Distance(other DifferenceHashV1) int {
	return bits.OnesCount64(uint64(hash ^ other))
}

// DifferenceHash reduces caller-owned, already-oriented pixels to a 9-by-8 grid.
// Each cell averages 16-bit RGB composited onto white, weighted 299:587:114;
// small images repeat pixels in empty cells. A bit is set only when its left cell
// is brighter than its right cell. The first comparison is the most significant
// bit. The caller must keep pixels unchanged and independently establish their
// source and interpretation. This does not decode or verify image bytes.
func DifferenceHash(ctx context.Context, img image.Image) (DifferenceHashV1, error) {
	if ctx == nil || img == nil {
		return 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	bounds := img.Bounds()
	if bounds.Max.X <= bounds.Min.X || bounds.Max.Y <= bounds.Min.Y {
		return 0, ErrInvalid
	}
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 { // Subtraction can overflow for invalid bounds.
		return 0, ErrInvalid
	}
	if width > MaxDimension || height > MaxDimension || uint64(width)*uint64(height) > MaxPixels {
		return 0, ErrTooLarge
	}

	var hash DifferenceHashV1
	for y := 0; y < 8; y++ {
		y0, y1 := y*height/8, (y+1)*height/8
		if y1 == y0 {
			y1++
		}
		var left uint64
		for x := 0; x < 9; x++ {
			x0, x1 := x*width/9, (x+1)*width/9
			if x1 == x0 {
				x1++
			}
			var sum uint64
			for sy := y0; sy < y1; sy++ {
				if err := ctx.Err(); err != nil {
					return 0, err
				}
				for sx := x0; sx < x1; sx++ {
					pixel := img.At(bounds.Min.X+sx, bounds.Min.Y+sy)
					if pixel == nil {
						return 0, ErrInvalid
					}
					r, g, b, a := pixel.RGBA()
					if a > 0xffff || r > a || g > a || b > a {
						return 0, ErrInvalid
					}
					white := 0xffff - a
					sum += uint64(299*(r+white) + 587*(g+white) + 114*(b+white))
				}
			}
			count := uint64((x1 - x0) * (y1 - y0))
			brightness := (sum + count/2) / count
			if x > 0 {
				hash <<= 1
				if left > brightness {
					hash |= 1
				}
			}
			left = brightness
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return hash, nil
}
