package ssrf

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// dialer returns the dialer every connection of a fetch goes through. With
// check set it refuses, at connect time, any address the address check
// refuses: the addresses were checked when they were resolved, and this
// second check keeps a later change to the dial path from reaching one that
// was not.
func (f *Fetcher) dialer(check bool) *net.Dialer {
	d := &net.Dialer{Timeout: f.timeout()}
	if check {
		d.Control = f.control
	}
	return d
}

func (f *Fetcher) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !f.allowed(ap.Addr()) {
		return unsafeURL("Dialed address is not allowed: " + address)
	}
	return nil
}

// dialAddr dials one validated address. The transport asks for the URL's
// host and port, which are ignored: DNS was already answered and checked.
func (f *Fetcher) dialAddr(addr netip.AddrPort, conns *openConns) func(context.Context, string, string) (net.Conn, error) {
	d := f.dialer(true)
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		release := func() {}
		if f.Admit != nil {
			r, err := f.Admit(addr.Addr())
			if err != nil {
				return nil, fetchFailed("Connection to "+addr.String()+" not admitted: "+err.Error(), err)
			}
			if r != nil {
				release = r
			}
		}
		c, err := f.connect(ctx, d, network, addr.String())
		if err != nil {
			release()
			return nil, err
		}
		admitted := &admittedConn{Conn: deadlineConn{Conn: c, timeout: f.timeout()}, release: sync.OnceFunc(release)}
		conns.add(admitted)
		return admitted, nil
	}
}

// openConns are the connections a fetch opened, which it closes when it
// returns.
type openConns struct {
	mu    sync.Mutex
	conns []net.Conn
}

func (o *openConns) add(c net.Conn) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.conns = append(o.conns, c)
}

func (o *openConns) closeAll() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.conns {
		// The transport may have closed it already, which is harmless.
		_ = c.Close()
	}
}

// admittedConn runs its Admit release once, when it closes.
type admittedConn struct {
	net.Conn
	release func()
}

func (c *admittedConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}

// dialProxy dials the proxy a proxy-trust fetch goes through, without the
// address check: the proxy is usually inside the network on purpose.
func (f *Fetcher) dialProxy(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := f.connect(ctx, f.dialer(false), network, address)
	if err != nil {
		return nil, err
	}
	return deadlineConn{Conn: c, timeout: f.timeout()}, nil
}

// connect dials address with d.
func (f *Fetcher) connect(ctx context.Context, d *net.Dialer, network, address string) (net.Conn, error) {
	if f.dial != nil {
		return f.dial(ctx, d, network, address)
	}
	return d.DialContext(ctx, network, address)
}

// deadlineConn gives each read and write its own deadline, which is how
// httpx applies Python's per-operation timeout: a server that sends a byte
// at a time stays within it, and one that goes silent does not.
type deadlineConn struct {
	net.Conn
	timeout time.Duration
}

func (c deadlineConn) Read(p []byte) (int, error) {
	// A failure to set the deadline means the connection is closed, and
	// the read reports that.
	_ = c.SetReadDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(p)
}

func (c deadlineConn) Write(p []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(c.timeout))
	return c.Conn.Write(p)
}
