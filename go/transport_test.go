package fastmcp_test

import (
	"net/http"
	"testing"
)

// ownTransport returns an HTTP transport for one test alone.
// httptest.Server.Close closes the idle connections of
// http.DefaultTransport, which fails a request of a parallel test that
// was about to reuse one with "http: CloseIdleConnections called".
func ownTransport(t *testing.T) *http.Transport {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

// ownClient returns an HTTP client on its own transport, for one test.
func ownClient(t *testing.T) *http.Client {
	t.Helper()
	return &http.Client{Transport: ownTransport(t)}
}
