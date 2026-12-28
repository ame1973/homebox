package mediaimage

import (
	"bytes"
	"context"
	"image/jpeg"
	"image/png"
)

// CheckStored accepts only the sanitizer's output formats, never raw upload
// formats. Verify the exact buffer to be returned; re-encoding it would change
// its digest and could mask metadata still present in the stored bytes.
func CheckStored(ctx context.Context, raw []byte, mime string, width, height int64) error {
	if len(raw) == 0 || len(raw) > MaxInputBytes || width < 1 || height < 1 || width > MaxDimension || height > MaxDimension || width*height > MaxPixels {
		return ErrInvalid
	}
	frame, config, decode := inspectJPEGFrame, jpeg.DecodeConfig, jpeg.Decode
	switch mime {
	case "image/jpeg":
	case "image/png":
		frame, config, decode = inspectPNGFrame, png.DecodeConfig, png.Decode
	default:
		return ErrUnsupported
	}
	select {
	case decodeSlot <- struct{}{}:
		defer func() { <-decodeSlot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if _, err := frame(raw, true); err != nil {
		return err
	}
	cfg, err := config(bytes.NewReader(raw))
	if err != nil || cfg.Width != int(width) || cfg.Height != int(height) {
		return ErrInvalid
	}
	img, err := decode(contextReader{ctx: ctx, reader: bytes.NewReader(raw)})
	if err != nil || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return ErrInvalid
	}
	return ctx.Err()
}
