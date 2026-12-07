package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"remote/internal/proto"
)

// Clipboard read uses the Win32 User32/Kernel32 APIs directly through the stdlib
// syscall package (no cgo, no third-party modules). Screenshot goes through .NET
// Graphics.CopyFromScreen via PowerShell (see handleShot): raw GDI GetDIBits
// proved flaky from a task-launched process even when BitBlt succeeded.

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	pOpenClipboard       = user32.NewProc("OpenClipboard")
	pCloseClipboard      = user32.NewProc("CloseClipboard")
	pGetClipboardData    = user32.NewProc("GetClipboardData")
	pIsClipboardFormatAv = user32.NewProc("IsClipboardFormatAvailable")

	pGlobalLock   = kernel32.NewProc("GlobalLock")
	pGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	pGlobalSize   = kernel32.NewProc("GlobalSize")

	pDragQueryFile = shell32.NewProc("DragQueryFileW")
)

const (
	cfUnicodeText = 13
	cfHDrop       = 15
	cfDIB         = 8
)

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

func (s *Server) registerShot(mux *http.ServeMux) {
	mux.HandleFunc("/shot", s.guard(s.handleShot))
	mux.HandleFunc("/clip", s.guard(s.handleClip))
	mux.HandleFunc("/clip/image", s.guard(s.handleClipImage))
}

// encodePNG renders img as PNG. PNG is lossless at every level, so fast buys
// encoding time with output size — the right trade for an interactive capture.
func encodePNG(img image.Image, fast bool) ([]byte, error) {
	level := png.DefaultCompression
	if fast {
		level = png.BestSpeed
	}
	var b bytes.Buffer
	b.Grow(pngBufferHint(img))
	if err := (&png.Encoder{CompressionLevel: level}).Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// pngBufferHint pre-sizes the encode buffer from the image dimensions. A quarter
// of the raw pixel count is a conservative floor for compressed RGBA output, and
// it saves the repeated doublings an empty buffer would do for a screenshot.
func pngBufferHint(img image.Image) int {
	r := img.Bounds()
	hint := r.Dx() * r.Dy() / 4
	if hint < 0 {
		return 0
	}
	return hint
}

func writePNG(w http.ResponseWriter, img image.Image, fast bool) {
	data, err := encodePNG(img, fast)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	sum := sha256.Sum256(data)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Rmt-Sha256", hex.EncodeToString(sum[:]))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleShot(w http.ResponseWriter, r *http.Request, _ []byte) {
	primary := r.URL.Query().Get("screen") == "primary"
	// Capture via .NET Graphics.CopyFromScreen (run in the interactive session by
	// execScript). It wraps BitBlt + correct DIB handling, sidestepping the raw
	// GDI GetDIBits quirk while needing the same desktop access BitBlt already has.
	pngBytes, err := s.captureScreenPwsh(primary)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, "capture failed: "+err.Error())
		return
	}
	sum := sha256.Sum256(pngBytes)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Rmt-Sha256", hex.EncodeToString(sum[:]))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
	s.audit.logf("shot src=%s primary=%v bytes=%d", clientIP(r), primary, len(pngBytes))
}

// captureScreenPwsh screenshots the desktop via .NET and returns PNG bytes.
func (s *Server) captureScreenPwsh(primary bool) ([]byte, error) {
	tmp := filepath.Join(s.cfg.JobDir, "shot-"+randHex(8)+".png")
	defer os.Remove(tmp)
	bounds := "[System.Windows.Forms.SystemInformation]::VirtualScreen"
	if primary {
		bounds = "[System.Windows.Forms.Screen]::PrimaryScreen.Bounds"
	}
	script := psPrelude +
		"Add-Type -AssemblyName System.Windows.Forms,System.Drawing\r\n" +
		"$b=" + bounds + "\r\n" +
		"$bmp=New-Object System.Drawing.Bitmap($b.Width,$b.Height)\r\n" +
		"$g=[System.Drawing.Graphics]::FromImage($bmp)\r\n" +
		"$g.CopyFromScreen($b.X,$b.Y,0,0,$b.Size)\r\n" +
		"$bmp.Save('" + psEscapeSingle(tmp) + "',[System.Drawing.Imaging.ImageFormat]::Png)\r\n" +
		"$g.Dispose();$bmp.Dispose()\r\n"
	res, err := s.execScript("\ufeff"+script, 30*time.Second, syncRunCap)
	if err != nil {
		return nil, err
	}
	if res.exitCode != 0 {
		return nil, fmt.Errorf("pwsh capture exit=%d: %s", res.exitCode, strings.TrimSpace(string(res.stderr)))
	}
	data, err := os.ReadFile(tmp)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("capture produced no file (%v)", err)
	}
	return data, nil
}

// handleClip reports what is on the clipboard: text, a file list, or an image.
func (s *Server) handleClip(w http.ResponseWriter, r *http.Request, _ []byte) {
	if avail(cfUnicodeText) {
		if t, ok := readClipText(); ok {
			writeJSON(w, http.StatusOK, map[string]any{"kind": "text", "text": t})
			return
		}
	}
	if avail(cfHDrop) {
		if files, ok := readClipFiles(); ok {
			writeJSON(w, http.StatusOK, map[string]any{"kind": "files", "files": files})
			return
		}
	}
	if avail(cfDIB) {
		writeJSON(w, http.StatusOK, map[string]any{"kind": "image", "hint": "GET /clip/image for PNG"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "empty"})
}

func (s *Server) handleClipImage(w http.ResponseWriter, r *http.Request, _ []byte) {
	img, ok := readClipImage()
	if !ok {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "no image on clipboard")
		return
	}
	s.audit.logf("clip-image src=%s %dx%d", clientIP(r), img.Rect.Dx(), img.Rect.Dy())
	// ?fast=1 opts into the quicker compression level; the default keeps the
	// smaller output this endpoint has always returned.
	writePNG(w, img, r.URL.Query().Get("fast") == "1")
}

func avail(fmtId uintptr) bool {
	r, _, _ := pIsClipboardFormatAv.Call(fmtId)
	return r != 0
}

func openClip() bool {
	r, _, _ := pOpenClipboard.Call(0)
	return r != 0
}

func readClipText() (string, bool) {
	if !openClip() {
		return "", false
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", false
	}
	ptr, _, _ := pGlobalLock.Call(h)
	if ptr == 0 {
		return "", false
	}
	defer pGlobalUnlock.Call(h)
	return utf16PtrToString(ptr), true
}

func readClipFiles() ([]string, bool) {
	if !openClip() {
		return nil, false
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfHDrop)
	if h == 0 {
		return nil, false
	}
	count, _, _ := pDragQueryFile.Call(h, 0xFFFFFFFF, 0, 0)
	var files []string
	buf := make([]uint16, 260)
	for i := uintptr(0); i < count; i++ {
		n, _, _ := pDragQueryFile.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 {
			files = append(files, syscall.UTF16ToString(buf[:n]))
		}
	}
	return files, len(files) > 0
}

// readClipImage converts a CF_DIB clipboard payload to an RGBA image. Handles
// the common 24- and 32-bit bottom-up DIBs produced by the Snipping Tool.
func readClipImage() (*image.RGBA, bool) {
	if !openClip() {
		return nil, false
	}
	defer pCloseClipboard.Call()
	h, _, _ := pGetClipboardData.Call(cfDIB)
	if h == 0 {
		return nil, false
	}
	size, _, _ := pGlobalSize.Call(h)
	ptr, _, _ := pGlobalLock.Call(h)
	if ptr == 0 || size < 40 {
		return nil, false
	}
	defer pGlobalUnlock.Call(h)

	raw := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), int(size))
	bi := (*bitmapInfoHeader)(unsafe.Pointer(ptr))
	w := int(bi.Width)
	hgt := int(bi.Height)
	topDown := false
	if hgt < 0 {
		hgt = -hgt
		topDown = true
	}
	if w <= 0 || hgt <= 0 || (bi.BitCount != 24 && bi.BitCount != 32) {
		return nil, false
	}

	// Pixel data follows the header plus any color masks/palette. For BI_RGB
	// 24/32-bit there is no palette; masks appear only for BI_BITFIELDS.
	offset := int(bi.Size)
	if bi.Compression == 3 { // BI_BITFIELDS: 3 DWORD masks
		offset += 12
	}
	bytesPP := int(bi.BitCount) / 8
	stride := ((w*bytesPP + 3) / 4) * 4
	if offset+stride*hgt > len(raw) {
		return nil, false
	}

	return dibToRGBA(raw, offset, w, hgt, bytesPP, stride, topDown), true
}

// dibToRGBA converts the pixel area of a BI_RGB DIB into an RGBA image. The
// source is BGR(A) with rows padded to a 4-byte boundary, and the alpha byte of
// a 32-bit source is ignored so the result is always opaque. DIB rows run bottom
// to top unless the header carried a negative height, which comes in as topDown.
//
// Both rows are sliced to exactly the bytes one iteration touches, which lets
// the bounds checks fall out of the inner loop — the loop used to call
// PixOffset per pixel and recompute the source offset per column.
func dibToRGBA(raw []byte, off, w, h, bytesPP, stride int, topDown bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for row := 0; row < h; row++ {
		srcRow := row
		if !topDown {
			srcRow = h - 1 - row
		}
		base := off + srcRow*stride
		src := raw[base : base+w*bytesPP]
		dst := img.Pix[row*img.Stride : row*img.Stride+w*4]
		for i := 0; i < w; i++ {
			dst[0] = src[2] // R
			dst[1] = src[1] // G
			dst[2] = src[0] // B
			dst[3] = 255
			src = src[bytesPP:]
			dst = dst[4:]
		}
	}
	return img
}

func utf16PtrToString(ptr uintptr) string {
	var u []uint16
	for i := 0; ; i++ {
		c := *(*uint16)(unsafe.Pointer(ptr + uintptr(i*2)))
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return string(utf16.Decode(u))
}
