//go:build windows

package server

import (
	"syscall"
	"unsafe"
)

var (
	ansiDLL              = syscall.NewLazyDLL("kernel32.dll")
	ansiProcMultiByteToW = ansiDLL.NewProc("MultiByteToWideChar")
	ansiProcWideCharToM  = ansiDLL.NewProc("WideCharToMultiByte")
)

const (
	cpANSICodePage = 0 // CP_ACP: the machine's ANSI code page (GBK on a Chinese host)
	cpUTF8         = 65001
	// MB_ERR_INVALID_CHARS makes the conversion fail instead of substituting
	// characters, so callers can tell "unreadable" apart from "readable".
	mbErrInvalidChars = 0x00000008
	// WC_ERR_INVALID_CHARS is the same idea in the other direction: refuse to
	// encode a character the code page cannot represent instead of turning it
	// into '?'. Writing '?' into someone's file would be silent data loss.
	wcErrInvalidChars = 0x00000080
)

// encodeANSI converts UTF-8 text into the machine's ANSI code page, in strict
// mode: a string containing characters the code page cannot represent reports
// failure rather than being written out as '?'. This is what lets `remote edit
// --gbk` work on a GBK file byte-for-byte — only the needle and its replacement
// are encoded; the file itself is never decoded or recoded.
func encodeANSI(s string) ([]byte, bool) {
	if s == "" {
		return nil, true
	}
	b := []byte(s)
	ptr := unsafe.Pointer(&b[0])
	wide, _, _ := ansiProcMultiByteToW.Call(cpUTF8, mbErrInvalidChars, uintptr(ptr), uintptr(len(b)), 0, 0)
	if wide == 0 {
		return nil, false
	}
	utf16buf := make([]uint16, wide)
	n, _, _ := ansiProcMultiByteToW.Call(cpUTF8, mbErrInvalidChars, uintptr(ptr), uintptr(len(b)),
		uintptr(unsafe.Pointer(&utf16buf[0])), uintptr(wide))
	if n == 0 {
		return nil, false
	}
	need, _, _ := ansiProcWideCharToM.Call(cpANSICodePage, 0,
		uintptr(unsafe.Pointer(&utf16buf[0])), uintptr(n), 0, 0, 0, 0)
	if need == 0 {
		return nil, false
	}
	out := make([]byte, need)
	// WC_ERR_INVALID_CHARS is not honoured for every code page, so ask for the
	// "was anything unrepresentable?" answer instead: a custom default char plus
	// lpUsedDefaultChar tells us after the fact, which works for CP_ACP too.
	var defaultChar [1]byte = [1]byte{'?'}
	var usedDefault int32
	m, _, _ := ansiProcWideCharToM.Call(cpANSICodePage, 0,
		uintptr(unsafe.Pointer(&utf16buf[0])), uintptr(n),
		uintptr(unsafe.Pointer(&out[0])), uintptr(need),
		uintptr(unsafe.Pointer(&defaultChar[0])), uintptr(unsafe.Pointer(&usedDefault)))
	if m == 0 || usedDefault != 0 {
		return nil, false
	}
	return out, true
}

// decodeANSI converts bytes in the machine's ANSI code page to UTF-8, in strict
// mode: anything that does not decode cleanly reports failure rather than being
// silently replaced, so callers can mark the text as unreadable instead of
// handing mojibake to the caller. Using CP_ACP matches what `cat`/`lines` get
// from PowerShell's ANSICodePage on the same host.
func decodeANSI(b []byte) (string, bool) {
	if len(b) == 0 {
		return "", true
	}
	ptr := unsafe.Pointer(&b[0])
	wide, _, _ := ansiProcMultiByteToW.Call(cpANSICodePage, mbErrInvalidChars, uintptr(ptr), uintptr(len(b)), 0, 0)
	if wide == 0 {
		return "", false
	}
	utf16buf := make([]uint16, wide)
	n, _, _ := ansiProcMultiByteToW.Call(cpANSICodePage, mbErrInvalidChars, uintptr(ptr), uintptr(len(b)),
		uintptr(unsafe.Pointer(&utf16buf[0])), uintptr(wide))
	if n == 0 {
		return "", false
	}
	need, _, _ := ansiProcWideCharToM.Call(cpUTF8, 0, uintptr(unsafe.Pointer(&utf16buf[0])), uintptr(n), 0, 0, 0, 0)
	if need == 0 {
		return "", false
	}
	out := make([]byte, need)
	m, _, _ := ansiProcWideCharToM.Call(cpUTF8, 0, uintptr(unsafe.Pointer(&utf16buf[0])), uintptr(n),
		uintptr(unsafe.Pointer(&out[0])), uintptr(need), 0, 0)
	if m == 0 {
		return "", false
	}
	return string(out), true
}
