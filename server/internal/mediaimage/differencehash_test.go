package mediaimage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func hashPattern(rect image.Rectangle, pixels func(x, y int) color.Color) *image.NRGBA64 {
	img := image.NewNRGBA64(rect)
	for y := 0; y < rect.Dy(); y++ {
		for x := 0; x < rect.Dx(); x++ {
			img.Set(rect.Min.X+x, rect.Min.Y+y, pixels(x, y))
		}
	}
	return img
}

func TestDifferenceHashV1BitOrderAndDistance(t *testing.T) {
	if DifferenceHashV1Algorithm != "dhash9x8-box-luma299587114-white-v1" {
		t.Fatalf("unexpected algorithm identity: %q", DifferenceHashV1Algorithm)
	}
	for _, tc := range []struct {
		name  string
		pixel func(x, y int) color.Color
		want  string
	}{
		{"flat", func(_, _ int) color.Color { return color.White }, "0000000000000000"},
		{"ascending", func(x, _ int) color.Color { return color.Gray{Y: uint8(x * 20)} }, "0000000000000000"},
		{"descending", func(x, _ int) color.Color { return color.Gray{Y: uint8(200 - x*20)} }, "ffffffffffffffff"},
		{"alternating", func(x, _ int) color.Color {
			if x%2 == 0 {
				return color.White
			}
			return color.Black
		}, "aaaaaaaaaaaaaaaa"},
		{"first row", func(x, y int) color.Color {
			if y == 0 {
				return color.Gray{Y: uint8(200 - x*20)}
			}
			return color.Black
		}, "ff00000000000000"},
		{"last row", func(x, y int) color.Color {
			if y == 7 {
				return color.Gray{Y: uint8(200 - x*20)}
			}
			return color.Black
		}, "00000000000000ff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DifferenceHash(t.Context(), hashPattern(image.Rect(-12, 11, -3, 19), tc.pixel))
			if err != nil || got.String() != tc.want {
				t.Fatalf("hash = %s, err = %v; want %s", got, err, tc.want)
			}
		})
	}
	zero, all := DifferenceHashV1(0), DifferenceHashV1(^uint64(0))
	if zero.Distance(zero) != 0 || zero.Distance(all) != 64 || all.Distance(zero) != 64 ||
		DifferenceHashV1(0x8000000000000001).Distance(zero) != 2 {
		t.Fatal("incorrect Hamming distance")
	}
}

func TestDifferenceHashV1BoxAveragingAndTinyImages(t *testing.T) {
	pattern := func(x, y int) color.Color {
		if (x+y)%2 == 0 {
			return color.White
		}
		return color.Black
	}
	base := hashPattern(image.Rect(0, 0, 9, 8), pattern)
	scaled := hashPattern(image.Rect(7, -4, 25, 12), func(x, y int) color.Color { return pattern(x/2, y/2) })
	one, err := DifferenceHash(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	two, err := DifferenceHash(t.Context(), scaled)
	if err != nil || one != two {
		t.Fatalf("nearest twofold cells differ: %s %s %v", one, two, err)
	}
	single, err := DifferenceHash(t.Context(), hashPattern(image.Rect(0, 0, 1, 1), func(_, _ int) color.Color { return color.Black }))
	if err != nil || single.String() != "0000000000000000" {
		t.Fatalf("single pixel: %s %v", single, err)
	}
	split, err := DifferenceHash(t.Context(), hashPattern(image.Rect(0, 0, 2, 1), func(x, _ int) color.Color {
		if x == 0 {
			return color.White
		}
		return color.Black
	}))
	if err != nil || split.String() != "0808080808080808" {
		t.Fatalf("two pixels: %s %v", split, err)
	}
}

func TestDifferenceHashV1CompositesAlphaAndKeepsSixteenBitPrecision(t *testing.T) {
	transparent := hashPattern(image.Rect(0, 0, 9, 8), func(x, y int) color.Color {
		return color.NRGBA64{R: uint16(x * 5000), G: uint16(y * 5000), B: 65535, A: 0}
	})
	got, err := DifferenceHash(t.Context(), transparent)
	if err != nil || got.String() != "0000000000000000" {
		t.Fatalf("transparent pixels: %s %v", got, err)
	}
	alpha := hashPattern(image.Rect(0, 0, 9, 8), func(x, _ int) color.Color {
		if x%2 == 0 {
			return color.White
		}
		return color.NRGBA64{A: 32768}
	})
	composited := hashPattern(image.Rect(0, 0, 9, 8), func(x, _ int) color.Color {
		if x%2 == 0 {
			return color.White
		}
		return color.RGBA64{R: 32767, G: 32767, B: 32767, A: 65535}
	})
	one, err := DifferenceHash(t.Context(), alpha)
	if err != nil {
		t.Fatal(err)
	}
	two, err := DifferenceHash(t.Context(), composited)
	if err != nil || one != two || one.String() != "aaaaaaaaaaaaaaaa" {
		t.Fatalf("alpha: %s %s %v", one, two, err)
	}
	precision := hashPattern(image.Rect(0, 0, 9, 8), func(x, _ int) color.Color {
		return color.Gray16{Y: uint16(30008 - x)}
	})
	got, err = DifferenceHash(t.Context(), precision)
	if err != nil || got.String() != "ffffffffffffffff" {
		t.Fatalf("16-bit values: %s %v", got, err)
	}
	colors := hashPattern(image.Rect(0, 0, 9, 8), func(x, _ int) color.Color {
		if x%2 == 0 {
			return color.RGBA{R: 255, A: 255}
		}
		return color.RGBA{B: 255, A: 255}
	})
	got, err = DifferenceHash(t.Context(), colors)
	if err != nil || got.String() != "aaaaaaaaaaaaaaaa" {
		t.Fatalf("luminance: %s %v", got, err)
	}
}

type hashTestImage struct {
	bounds  image.Rectangle
	pixel   color.Color
	calls   int
	onPixel func()
}

func (img *hashTestImage) ColorModel() color.Model { return color.RGBAModel }
func (img *hashTestImage) Bounds() image.Rectangle { return img.bounds }
func (img *hashTestImage) At(x, y int) color.Color {
	if !image.Pt(x, y).In(img.bounds) {
		panic("out-of-bounds pixel")
	}
	img.calls++
	if img.onPixel != nil {
		img.onPixel()
	}
	return img.pixel
}

type invalidHashColor struct{ r, g, b, a uint32 }

func (c invalidHashColor) RGBA() (uint32, uint32, uint32, uint32) { return c.r, c.g, c.b, c.a }

func TestDifferenceHashV1BoundsCancellationAndMalformedPixels(t *testing.T) {
	if _, err := DifferenceHash(nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil input: %v", err)
	}
	if _, err := DifferenceHash(t.Context(), nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil image: %v", err)
	}
	maxInt := int(^uint(0) >> 1)
	for _, rect := range []image.Rectangle{
		{}, {Min: image.Pt(2, 1), Max: image.Pt(1, 2)},
		{Min: image.Pt(-maxInt-1, 0), Max: image.Pt(maxInt, 1)},
	} {
		img := &hashTestImage{bounds: rect, pixel: color.White}
		if _, err := DifferenceHash(t.Context(), img); !errors.Is(err, ErrInvalid) || img.calls != 0 {
			t.Fatalf("invalid bounds %v: %v, %d reads", rect, err, img.calls)
		}
	}
	for _, rect := range []image.Rectangle{image.Rect(0, 0, MaxDimension+1, 1), image.Rect(0, 0, 16000, 5000)} {
		img := &hashTestImage{bounds: rect, pixel: color.White}
		if _, err := DifferenceHash(t.Context(), img); !errors.Is(err, ErrTooLarge) || img.calls != 0 {
			t.Fatalf("oversized %v: %v, %d reads", rect, err, img.calls)
		}
	}
	for _, pixel := range []color.Color{nil, invalidHashColor{r: 2, a: 1}, invalidHashColor{g: 65536, a: 65535}, invalidHashColor{b: 2, a: 1}, invalidHashColor{a: 65536}} {
		img := &hashTestImage{bounds: image.Rect(0, 0, 9, 8), pixel: pixel}
		if _, err := DifferenceHash(t.Context(), img); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid color: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	img := &hashTestImage{bounds: image.Rect(0, 0, 9, 8), pixel: color.White}
	if _, err := DifferenceHash(ctx, img); !errors.Is(err, context.Canceled) || img.calls != 0 {
		t.Fatalf("pre-canceled: %v, %d reads", err, img.calls)
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	img = &hashTestImage{bounds: image.Rect(0, 0, 9, 8), pixel: color.White}
	img.onPixel = func() {
		if img.calls == 3 {
			cancel()
		}
	}
	if hash, err := DifferenceHash(ctx, img); !errors.Is(err, context.Canceled) || hash != 0 || img.calls != 3 {
		t.Fatalf("in-flight cancellation: %s %v, %d reads", hash, err, img.calls)
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	img = &hashTestImage{bounds: image.Rect(0, 0, 9, 8), pixel: color.White}
	img.onPixel = func() {
		if img.calls%2 == 0 {
			img.pixel = color.Black
		} else {
			img.pixel = color.White
		}
		if img.calls == 72 {
			cancel()
		}
	}
	if hash, err := DifferenceHash(ctx, img); !errors.Is(err, context.Canceled) || hash != 0 || img.calls != 72 {
		t.Fatalf("final-pixel cancellation: %s %v, %d reads", hash, err, img.calls)
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	img = &hashTestImage{bounds: image.Rect(0, 0, 16000, 4000), pixel: color.White}
	img.onPixel = func() {
		if img.calls == 1 {
			cancel()
		}
	}
	if hash, err := DifferenceHash(ctx, img); !errors.Is(err, context.Canceled) || hash != 0 || img.calls != 16000/9 {
		t.Fatalf("maximum-pixel cancellation: %s %v, %d reads", hash, err, img.calls)
	}
}

func TestDifferenceHashV1MatchesActualSanitizedOrientedPNGPixels(t *testing.T) {
	source := hashPattern(image.Rect(0, 0, 18, 16), func(x, y int) color.Color {
		return color.NRGBA64{R: uint16(x * 3000), G: uint16(y * 4000), B: uint16((x + y) % 3 * 20000), A: uint16(20000 + x*2000)}
	})
	for orientation := 1; orientation <= 8; orientation++ {
		raw := insertPNGChunk(encodePNG(t, source), "eXIf", testEXIF(binary.LittleEndian, uint16(orientation)), false)
		var output bytes.Buffer
		result, err := Sanitize(t.Context(), raw, "image/png", &output, Limits{})
		if err != nil {
			t.Fatalf("orientation %d: %v", orientation, err)
		}
		decoded, err := png.Decode(bytes.NewReader(output.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		actual, err := DifferenceHash(t.Context(), decoded)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := DifferenceHash(t.Context(), orient(source, orientation))
		if err != nil || actual != expected || result.Width != decoded.Bounds().Dx() || result.Height != decoded.Bounds().Dy() {
			t.Fatalf("orientation %d: %s != %s (%v), result %+v", orientation, actual, expected, err, result)
		}
	}
}

func FuzzDifferenceHashV1Scaled(f *testing.F) {
	f.Add(uint8(1), uint8(0), []byte{255, 0})
	f.Add(uint8(18), uint8(16), []byte{1, 20, 255, 0, 100})
	f.Fuzz(func(t *testing.T, widthByte, heightByte uint8, pixels []byte) {
		width, height := int(widthByte%32)+1, int(heightByte%32)+1
		img := image.NewGray(image.Rect(0, 0, width, height))
		copy(img.Pix, pixels)
		var want uint64
		for y := 0; y < 8; y++ {
			y0, y1 := y*height/8, max(y*height/8+1, (y+1)*height/8)
			var leftSum, leftCount uint64
			for x := 0; x < 9; x++ {
				x0, x1 := x*width/9, max(x*width/9+1, (x+1)*width/9)
				var sum, count uint64
				for sy := y0; sy < y1; sy++ {
					for sx := x0; sx < x1; sx++ {
						sum += uint64(img.GrayAt(sx, sy).Y)
						count++
					}
				}
				if x > 0 {
					want <<= 1
					if leftSum*count > sum*leftCount {
						want |= 1
					}
				}
				leftSum, leftCount = sum, count
			}
		}
		got, err := DifferenceHash(t.Context(), img)
		if err != nil || uint64(got) != want {
			t.Fatalf("%dx%d: %s, expected %016x: %v", width, height, got, want, err)
		}
	})
}

func FuzzDifferenceHashV1(f *testing.F) {
	f.Add([]byte{0, 255, 0, 255, 0, 255})
	f.Add([]byte(strings.Repeat("x", 72)))
	f.Fuzz(func(t *testing.T, data []byte) {
		img := image.NewGray(image.Rect(0, 0, 9, 8))
		copy(img.Pix, data)
		var expected uint64
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				expected <<= 1
				if img.GrayAt(x, y).Y > img.GrayAt(x+1, y).Y {
					expected |= 1
				}
			}
		}
		got, err := DifferenceHash(t.Context(), img)
		if err != nil || uint64(got) != expected || len(got.String()) != 16 || got.Distance(got) != 0 {
			t.Fatalf("hash %s, expected %016x: %v", got, expected, err)
		}
	})
}
