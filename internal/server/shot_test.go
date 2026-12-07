package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"net/http/httptest"
	"testing"
)

// testImage builds a small image with a gradient and a noise band: smooth areas
// would compress identically at any level, so a level change would be invisible.
func testImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(12345)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// A cheap LCG keeps the pixels incompressible without pulling in a
			// random source, so the test stays deterministic.
			seed = seed*1664525 + 1013904223
			img.Set(x, y, color.RGBA{
				R: uint8(seed >> 24),
				G: uint8(y * 5),
				B: uint8(x ^ y),
				A: 255,
			})
		}
	}
	return img
}

func imagesEqual(a, b image.Image) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	ba := a.Bounds()
	for y := ba.Min.Y; y < ba.Max.Y; y++ {
		for x := ba.Min.X; x < ba.Max.X; x++ {
			r1, g1, b1, a1 := a.At(x, y).RGBA()
			r2, g2, b2, a2 := b.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				return false
			}
		}
	}
	return true
}

// PNG is lossless, so a faster compression level must not change a single pixel
// — only the time it took and the number of bytes produced.
func TestEncodePNGIsLosslessInBothModes(t *testing.T) {
	img := testImage(64, 48)
	sizes := map[bool]int{}
	for _, fast := range []bool{false, true} {
		data, err := encodePNG(img, fast)
		if err != nil {
			t.Fatalf("fast=%v: encodePNG: %v", fast, err)
		}
		sizes[fast] = len(data)
		if !bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) {
			t.Fatalf("fast=%v: output is not a PNG", fast)
		}
		got, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("fast=%v: decode: %v", fast, err)
		}
		if !imagesEqual(img, got) {
			t.Errorf("fast=%v: decoded pixels differ from the source image", fast)
		}
	}
	// The fast level must actually reach the encoder. Incompressible pixels are
	// where the levels differ most, so equal sizes would mean the flag is ignored.
	if sizes[true] <= sizes[false] {
		t.Errorf("fast mode produced %d bytes, the default produced %d: the level flag looks unused",
			sizes[true], sizes[false])
	}
}

// writePNG must keep advertising the digest of exactly the bytes it wrote, in
// both modes — the client verifies its download against that header.
func TestWritePNGHashMatchesBody(t *testing.T) {
	img := testImage(40, 30)
	for _, fast := range []bool{false, true} {
		rec := httptest.NewRecorder()
		writePNG(rec, img, fast)
		if rec.Code != 200 {
			t.Fatalf("fast=%v: status %d", fast, rec.Code)
		}
		body := rec.Body.Bytes()
		sum := sha256.Sum256(body)
		if got := rec.Header().Get("X-Rmt-Sha256"); got != hex.EncodeToString(sum[:]) {
			t.Errorf("fast=%v: X-Rmt-Sha256 = %q does not match the body", fast, got)
		}
		if _, err := png.Decode(bytes.NewReader(body)); err != nil {
			t.Errorf("fast=%v: body is not decodable PNG: %v", fast, err)
		}
	}
}

// screenshotLikeImage approximates a desktop capture: a flat region, a gradient
// panel and a text-sized band. Flat content is where the compression levels
// differ most, so this is the honest stand-in for the clipboard payload.
func screenshotLikeImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var c color.RGBA
			switch {
			case y < h/2:
				c = color.RGBA{R: 32, G: 48, B: 72, A: 255}
			case y < h*3/4:
				c = color.RGBA{R: uint8(x * 255 / w), G: 120, B: 200, A: 255}
			default:
				if (x/8+y/12)%2 == 0 {
					c = color.RGBA{R: 230, G: 230, B: 230, A: 255}
				} else {
					c = color.RGBA{R: 24, G: 24, B: 28, A: 255}
				}
			}
			img.Set(x, y, c)
		}
	}
	return img
}

// The clipboard path is a screenshot-sized payload; the benchmarks are what size
// the speed/size trade-off the flag exposes. Both content shapes are reported,
// because a photograph-like image compresses badly at every level and so flatters
// the fast mode far less than a desktop capture does.
func benchEncodePNG(b *testing.B, fast bool, img image.Image) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		data, err := encodePNG(img, fast)
		if err != nil {
			b.Fatal(err)
		}
		b.SetBytes(int64(len(data)))
	}
}

func BenchmarkEncodePNGScreenshotDefault(b *testing.B) {
	benchEncodePNG(b, false, screenshotLikeImage(1920, 1080))
}
func BenchmarkEncodePNGScreenshotFast(b *testing.B) {
	benchEncodePNG(b, true, screenshotLikeImage(1920, 1080))
}
func BenchmarkEncodePNGNoiseDefault(b *testing.B) { benchEncodePNG(b, false, testImage(1920, 1080)) }
func BenchmarkEncodePNGNoiseFast(b *testing.B)    { benchEncodePNG(b, true, testImage(1920, 1080)) }

// benchEncodePNGBuffer is the control for the buffer hint: hint 0 lets the buffer
// grow on its own. A flat capture compresses to a few KB, so the question is
// whether pre-sizing at a quarter of the raw pixels wastes more than it saves.
func benchEncodePNGBuffer(b *testing.B, img image.Image, hint int) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var buf bytes.Buffer
		if hint > 0 {
			buf.Grow(hint)
		}
		if err := (&png.Encoder{CompressionLevel: png.DefaultCompression}).Encode(&buf, img); err != nil {
			b.Fatal(err)
		}
		b.SetBytes(int64(buf.Len()))
	}
}

func BenchmarkEncodePNGBufferGrowScreenshot(b *testing.B) {
	img := screenshotLikeImage(1920, 1080)
	benchEncodePNGBuffer(b, img, pngBufferHint(img))
}
func BenchmarkEncodePNGBufferNoneScreenshot(b *testing.B) {
	benchEncodePNGBuffer(b, screenshotLikeImage(1920, 1080), 0)
}
