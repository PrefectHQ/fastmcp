//go:build !interop

package oauth_test

import (
	"context"
	"errors"
	"net"
)

// errNoDNS is what a DNS lookup in these tests fails with.
var errNoDNS = errors.New("oauth tests: DNS lookups are refused; serve the host from a loopback test server")

// init refuses every DNS lookup in this module's tests and examples, so
// one that would reach a real host, such as the accounts.example.com the
// examples name, fails at once instead of depending on the network. Names
// in the hosts file, such as localhost, still resolve. The interop tests
// reach Redis and Python by name, so they run without this.
func init() {
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, errNoDNS
		},
	}
}
