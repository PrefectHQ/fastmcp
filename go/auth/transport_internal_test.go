package auth

import (
	"net/http"
	"testing"
)

// roundTripper is a RoundTripper that is not an *http.Transport.
type roundTripper struct{}

func (roundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, http.ErrNotSupported
}

// TestOwnTransportCopiesTheDefault swaps http.DefaultTransport, so it does
// not run in parallel.
func TestOwnTransportCopiesTheDefault(t *testing.T) { //nolint:paralleltest // see above
	if got := ownTransport(); got == http.DefaultTransport {
		t.Fatal("ownTransport shares http.DefaultTransport")
	}
	replaced := roundTripper{}
	saved := http.DefaultTransport
	http.DefaultTransport = replaced
	t.Cleanup(func() { http.DefaultTransport = saved })

	if got := ownTransport(); got != replaced {
		t.Fatalf("ownTransport() = %T, want the replacement", got)
	}
}
