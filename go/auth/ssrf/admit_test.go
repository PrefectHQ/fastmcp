package ssrf

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"testing"
)

// admissions records the addresses Admit is asked about and how many
// admitted connections are still open.
type admissions struct {
	mu       sync.Mutex
	asked    []netip.Addr
	open     int
	released int
	refuse   error
}

func (a *admissions) admit(addr netip.Addr) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, addr)
	if a.refuse != nil {
		return nil, a.refuse
	}
	a.open++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.open--
		a.released++
	}, nil
}

func TestAdmitIsAskedAboutTheAddressDialedAndReleasedWhenItCloses(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	f, base := relaxed(srv)
	a := &admissions{}
	f.Admit = a.admit
	body, err := f.Fetch(t.Context(), base+"/doc")
	served := netip.MustParseAddrPort(srv.Listener.Addr().String()).Addr()
	if err != nil || string(body) != "ok" {
		t.Fatalf("Fetch = %q, %v", body, err)
	}
	if !slices.Equal(a.asked, []netip.Addr{served}) || a.open != 0 || a.released != 1 {
		t.Errorf("asked %v, open %d, released %d", a.asked, a.open, a.released)
	}
}

// rebinding resolves to the first address on its first lookup and to the
// second on every later one, as an attacker's DNS server can.
func rebinding(first, later netip.Addr) func(context.Context, string) ([]netip.Addr, error) {
	var mu sync.Mutex
	calls := 0
	return func(context.Context, string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return []netip.Addr{first}, nil
		}
		return []netip.Addr{later}, nil
	}
}

func TestAdmitCountsTheAddressDialedNotAnEarlierLookup(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	f, base := relaxed(srv)
	served := netip.MustParseAddrPort(srv.Listener.Addr().String()).Addr()
	victim := netip.MustParseAddr("192.0.2.10")
	f.resolve = rebinding(victim, served)
	// A caller that looked the host up itself to count it would have seen
	// the victim's address; the fetch dials the attacker's.
	earlier, _ := f.resolve(t.Context(), "example.com")
	a := &admissions{}
	f.Admit = a.admit
	if _, err := f.Fetch(t.Context(), base+"/doc"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(earlier, []netip.Addr{victim}) || !slices.Equal(a.asked, []netip.Addr{served}) {
		t.Errorf("earlier lookup %v; Admit asked about %v, want only the dialed %v", earlier, a.asked, served)
	}
}

var errFull = errors.New("too many connections to this address")

func TestAdmitRefusalEndsTheFetchWithoutDialing(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	f, base := relaxed(srv)
	f.resolve = resolveTo(documentation, netip.MustParseAddrPort(srv.Listener.Addr().String()).Addr())
	var dialed []string
	f.dial = func(ctx context.Context, d *net.Dialer, network, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		return d.DialContext(ctx, network, address)
	}
	a := &admissions{refuse: errFull}
	f.Admit = a.admit
	_, err := f.Fetch(t.Context(), base+"/doc")
	if !errors.Is(err, ErrFetch) || !errors.Is(err, errFull) || len(dialed) != 0 || len(a.asked) != 1 {
		t.Errorf("Fetch = %v; dialed %v; asked %v", err, dialed, a.asked)
	}
}

func TestAdmitReleasesAConnectionThatFailed(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	f, base := relaxed(srv)
	served := netip.MustParseAddrPort(srv.Listener.Addr().String()).Addr()
	f.resolve = resolveTo(documentation, served)
	f.dial = refusing(documentation)
	a := &admissions{}
	f.Admit = a.admit
	if _, err := f.Fetch(t.Context(), base+"/doc"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.asked, []netip.Addr{documentation, served}) || a.open != 0 || a.released != 2 {
		t.Errorf("asked %v, open %d, released %d", a.asked, a.open, a.released)
	}
}

func TestAdmitMayReturnNoRelease(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	f, base := relaxed(srv)
	f.Admit = func(netip.Addr) (func(), error) { return nil, nil }
	if _, err := f.Fetch(t.Context(), base+"/doc"); err != nil {
		t.Error(err)
	}
}
