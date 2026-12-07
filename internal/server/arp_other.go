//go:build !windows

package server

import "errors"

// readARPTables has no implementation off Windows. MAC binding is a
// Windows-side capability in this tool, so a non-Windows server fails closed:
// strict mode refuses every MAC-bound login instead of skipping the check.
func readARPTables() (map[string]string, error) {
	return nil, errors.New("ARP table lookup is only available on Windows")
}
