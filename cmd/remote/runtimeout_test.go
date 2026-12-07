package main

import (
	"testing"
	"time"
)

// Without --timeout the server applies its own default, which the client does
// not know and the operator can change in config.json. A client deadline of its
// own would drop the response of any run that goes past it while the server
// keeps running it, so it sets none and lets the server end the run.
func TestRunHTTPTimeout(t *testing.T) {
	if got := runHTTPTimeout(0); got != 0 {
		t.Errorf("runHTTPTimeout(0) = %v, want 0 (no client deadline)", got)
	}
	if got := runHTTPTimeout(600); got != 630*time.Second {
		t.Errorf("runHTTPTimeout(600) = %v, want 10m30s", got)
	}
}
