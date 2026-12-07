//go:build !windows

package server

// decodeANSI is unavailable off Windows: the machine ANSI code page is a Windows
// concept. Callers treat such files as not decodable and report them as skipped.
func decodeANSI([]byte) (string, bool) {
	return "", false
}

// encodeANSI is the counterpart of decodeANSI and is likewise Windows-only, so
// `remote edit --gbk` reports "cannot be represented" off Windows instead of
// writing something the caller did not ask for.
func encodeANSI(string) ([]byte, bool) {
	return nil, false
}
