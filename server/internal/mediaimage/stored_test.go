package mediaimage

import (
	"encoding/binary"
	"testing"
)

func TestCheckStoredSanitizedFramesOnly(t *testing.T) {
	jpeg := encodeJPEG(t, sampleImage())
	png := encodePNG(t, sampleImage())
	exif := testEXIF(binary.LittleEndian, 1)
	for _, tc := range []struct {
		mime string
		raw  []byte
	}{
		{"image/jpeg", insertJPEGEXIF(jpeg, exif)},
		{"image/png", insertPNGChunk(png, "eXIf", exif, true)},
		{"image/png", insertPNGChunk(png, "tEXt", []byte("Location\x00private"), false)},
	} {
		if CheckStored(t.Context(), tc.raw, tc.mime, 2, 3) == nil {
			t.Fatal("metadata accepted")
		}
		_, clean := sanitize(t, tc.raw, tc.mime, Limits{})
		if err := CheckStored(t.Context(), clean, tc.mime, 2, 3); err != nil {
			t.Fatal(err)
		}
		if CheckStored(t.Context(), clean, tc.mime, 3, 2) == nil || CheckStored(t.Context(), clean, "image/webp", 2, 3) == nil ||
			CheckStored(t.Context(), append(clean, 1), tc.mime, 2, 3) == nil || CheckStored(t.Context(), clean, tc.mime, MaxDimension, MaxDimension) == nil {
			t.Fatal("unsafe stored claim accepted")
		}
	}
}
