package client

import (
	"errors"
	"net/http"
	"testing"
)

// A refused token has to be told apart from other failures, or the CLI cannot
// log in again for it; the text the user sees stays "unauthorized".
func TestStatusErrorNamesRefusedTokens(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusUnauthorized, Status: "401 Unauthorized"}
	err := statusError(resp, []byte(`{"error":"unauthorized","code":"unauthorized"}`))
	if !errors.Is(err, ErrUnauthorized) || err.Error() != "unauthorized" {
		t.Errorf("refused token: %v", err)
	}
	if err := statusError(resp, []byte(`{"error":"token expired","code":"token_expired"}`)); !errors.Is(err, ErrTokenExpired) {
		t.Errorf("expired token: %v", err)
	}
	other := &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found"}
	if err := statusError(other, []byte(`{"error":"no such job","code":"bad_request"}`)); errors.Is(err, ErrUnauthorized) || err.Error() != "no such job" {
		t.Errorf("other error: %v", err)
	}
}
