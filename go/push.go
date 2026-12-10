package fastmcp

import (
	"time"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// WithPushTimeout bounds how long one notification that a request's
// handler pushes on the request's own stream, such as an event of an
// events/stream subscription, may take: waiting while the stream carries
// other messages, and writing to it over HTTP. A client that stops
// reading then fails the push instead of holding the handler. The default,
// and what a zero or negative d sets, is 10 seconds.
//
// The timeout never extends an HTTP server's WriteTimeout, which still
// bounds the whole response.
func WithPushTimeout(d time.Duration) ServerOption {
	return func(c *serverConfig) { c.pushTimeout = d }
}

// pushTimeout returns the push timeout the server was built with.
func (s *Server) pushTimeout() time.Duration {
	if s.cfg.pushTimeout <= 0 {
		return push.DefaultTimeout
	}
	return s.cfg.pushTimeout
}
