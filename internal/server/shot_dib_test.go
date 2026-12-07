package server

import (
	"image"
	"testing"
)

// buildDIB lays out a BI_RGB bitmap the way the Snipping Tool does: BGR(A)
// pixels, rows padded to a 4-byte boundary, and — unless the height is negative
// — stored bottom row first.
func buildDIB(w, h, bytesPP int, topDown bool) []byte {
	stride := ((w*bytesPP + 3) / 4) * 4
	raw := make([]byte, 40+stride*h)
	for row := 0; row < h; row++ {
		srcRow := row
		if !topDown {
			srcRow = h - 1 - row
		}
		base := 40 + srcRow*stride
		for col := 0; col < w; col++ {
			p := base + col*bytesPP
			raw[p+0] = uint8(col * 7)     // B
			raw[p+1] = uint8(row * 11)    // G
			raw[p+2] = uint8(col + row*3) // R
			if bytesPP == 4 {
				raw[p+3] = 0 // source alpha is ignored: the output is opaque
			}
		}
	}
	return raw
}

func dibStride(w, bytesPP int) int { return ((w*bytesPP + 3) / 4) * 4 }

// refDibToRGBA is the original conversion, kept verbatim as the reference: the
// rewrite must not move a single pixel.
func refDibToRGBA(raw []byte, offset, w, hgt, bytesPP, stride int, topDown bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, hgt))
	for row := 0; row < hgt; row++ {
		srcRow := row
		if !topDown {
			srcRow = hgt - 1 - row
		}
		src := offset + srcRow*stride
		for col := 0; col < w; col++ {
			p := src + col*bytesPP
			di := img.PixOffset(col, row)
			img.Pix[di+0] = raw[p+2]
			img.Pix[di+1] = raw[p+1]
			img.Pix[di+2] = raw[p+0]
			img.Pix[di+3] = 255
		}
	}
	return img
}

func TestDibToRGBAMatchesReference(t *testing.T) {
	cases := []struct {
		name          string
		w, h, bytesPP int
		topDown       bool
	}{
		{"single 32-bit pixel", 1, 1, 4, false},
		{"single 24-bit pixel", 1, 1, 3, false},
		{"32-bit bottom-up", 3, 2, 4, false},
		{"24-bit bottom-up", 3, 2, 3, false},
		{"32-bit top-down", 5, 4, 4, true},
		{"24-bit top-down", 5, 4, 3, true},
		{"24-bit odd width", 7, 3, 3, false}, // row padding in play
		{"32-bit odd width", 7, 3, 4, false}, // no padding needed
		{"24-bit four wide", 4, 4, 3, false},
		{"32-bit tall", 2, 9, 4, true},
	}
	for _, c := range cases {
		raw := buildDIB(c.w, c.h, c.bytesPP, c.topDown)
		stride := dibStride(c.w, c.bytesPP)
		got := dibToRGBA(raw, 40, c.w, c.h, c.bytesPP, stride, c.topDown)
		want := refDibToRGBA(raw, 40, c.w, c.h, c.bytesPP, stride, c.topDown)
		if got.Bounds() != want.Bounds() {
			t.Fatalf("%s: bounds %v, want %v", c.name, got.Bounds(), want.Bounds())
		}
		if !imagesEqual(got, want) {
			t.Fatalf("%s: pixels differ from the reference implementation", c.name)
		}
	}
}

// Pin the byte mapping without leaning on the reference: BGR in, RGB out,
// opaque alpha, and the bottom-up rows flipped into image order.
func TestDibToRGBAPixelLayout(t *testing.T) {
	const w, h, bytesPP = 3, 4, 4
	stride := dibStride(w, bytesPP)
	for _, topDown := range []bool{false, true} {
		raw := buildDIB(w, h, bytesPP, topDown)
		img := dibToRGBA(raw, 40, w, h, bytesPP, stride, topDown)
		for row := 0; row < h; row++ {
			srcRow := row
			if !topDown {
				srcRow = h - 1 - row
			}
			for col := 0; col < w; col++ {
				p := 40 + srcRow*stride + col*bytesPP
				got := img.RGBAAt(col, row)
				wantR, wantG, wantB := raw[p+2], raw[p+1], raw[p+0]
				if got.R != wantR || got.G != wantG || got.B != wantB || got.A != 255 {
					t.Fatalf("topDown=%v pixel (%d,%d) = %+v, want R=%d G=%d B=%d A=255",
						topDown, col, row, got, wantR, wantG, wantB)
				}
			}
		}
	}
}

// The header offset is the caller's business; the conversion must start there.
func TestDibToRGBAHonoursOffset(t *testing.T) {
	const w, h, bytesPP = 3, 2, 4
	const junk = 24
	stride := dibStride(w, bytesPP)
	body := buildDIB(w, h, bytesPP, false) // 40-byte header + pixel data
	shifted := append(make([]byte, junk), body...)

	got := dibToRGBA(shifted, junk+40, w, h, bytesPP, stride, false)
	want := refDibToRGBA(body, 40, w, h, bytesPP, stride, false)
	if !imagesEqual(got, want) {
		t.Fatal("offset was not honoured: the pixel window is wrong")
	}
}

func benchDibToRGBA(b *testing.B, ref bool, w, h, bytesPP int) {
	raw := buildDIB(w, h, bytesPP, false)
	stride := dibStride(w, bytesPP)
	b.ReportAllocs()
	b.SetBytes(int64(w * h * 4))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ref {
			_ = refDibToRGBA(raw, 40, w, h, bytesPP, stride, false)
		} else {
			_ = dibToRGBA(raw, 40, w, h, bytesPP, stride, false)
		}
	}
}

func BenchmarkDibToRGBARef1920x1080x32(b *testing.B) { benchDibToRGBA(b, true, 1920, 1080, 4) }
func BenchmarkDibToRGBA1920x1080x32(b *testing.B)    { benchDibToRGBA(b, false, 1920, 1080, 4) }
func BenchmarkDibToRGBARef1920x1080x24(b *testing.B) { benchDibToRGBA(b, true, 1920, 1080, 3) }
func BenchmarkDibToRGBA1920x1080x24(b *testing.B)    { benchDibToRGBA(b, false, 1920, 1080, 3) }
