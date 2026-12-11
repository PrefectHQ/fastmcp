package authtest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestSlowHoldsARequestUntilItEnds serves a request whose context has
// already ended, as the server's would once a client gave up. A test that
// sends a real request with a short timeout may give up before the IDP
// reads it, so it cannot show that the IDP held it.
func TestSlowHoldsARequestUntilItEnds(t *testing.T) {
	t.Parallel()
	idp := New()
	t.Cleanup(idp.Close)
	idp.SetFault(Slow)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, jwksPath, nil)
	rec := httptest.NewRecorder()

	idp.serve(rec, req)

	if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" || idp.Requests(idp.URL+jwksPath) != 1 {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}
