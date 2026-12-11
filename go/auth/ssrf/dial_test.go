package ssrf

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// TestDialRefusesAnAddressTheCheckRefuses dials a listening loopback address
// directly, the way the transport would if the resolver step were skipped,
// and checks that no connection reaches the listener.
func TestDialRefusesAnAddressTheCheckRefuses(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var f Fetcher
	addr := netip.MustParseAddrPort(ln.Addr().String())
	conn, err := f.dialAddr(addr, &openConns{})(t.Context(), "tcp", "example.com:443")
	if !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("dial error = %v, want ErrUnsafeURL", err)
	}
	if conn != nil {
		t.Errorf("dial returned a connection")
	}

	tl, ok := ln.(*net.TCPListener)
	if !ok {
		t.Fatalf("listener is a %T", ln)
	}
	if err := tl.SetDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	if c, err := ln.Accept(); err == nil {
		_ = c.Close()
		t.Error("the refused dial connected to the listener")
	}
}

func TestDialRefusesAnAddressItCannotParse(t *testing.T) {
	t.Parallel()
	var f Fetcher
	if err := f.control("tcp", "not-an-address", nil); !errors.Is(err, ErrUnsafeURL) {
		t.Errorf("control error = %v, want ErrUnsafeURL", err)
	}
}

// TestFetchRefusesAtTheDialWhenTheCheckChanges passes the address check once,
// when the host resolves, and refuses it after, so the only thing that can
// stop the fetch is the check at connect time.
func TestFetchRefusesAtTheDialWhenTheCheckChanges(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	srv := tlsServer(t, func(http.ResponseWriter, *http.Request) { reached.Store(true) })
	f, base := relaxed(srv)
	var calls atomic.Int32
	f.allow = func(netip.Addr) bool { return calls.Add(1) == 1 }
	_, err := f.Fetch(t.Context(), base+"/doc")
	if !errors.Is(err, ErrUnsafeURL) || errors.Is(err, ErrFetch) {
		t.Errorf("Fetch error = %v, want ErrUnsafeURL alone", err)
	}
	if reached.Load() {
		t.Error("the request reached the server")
	}
	if calls.Load() != 2 {
		t.Errorf("address check ran %d times, want 2", calls.Load())
	}
}
