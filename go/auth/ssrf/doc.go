// Package ssrf fetches URLs that a client or a token names, such as a JWKS
// URI, a client ID metadata document, or a webhook target, while refusing
// addresses inside the server's own network. It ports the ssrf module of
// FastMCP's Python auth package and refuses what it refuses, and also the
// deprecated IPv6 site-local range, fec0::/10, which Python allows.
//
// A [Fetcher] accepts only https URLs. It resolves the host, refuses the
// fetch if any address it gets back fails [IsAllowed], and then connects only
// to those addresses, checking each again as it connects, so a second DNS
// answer cannot move the connection to a private address. It follows no
// redirects, caps the response size, and bounds each operation and the whole
// fetch with timeouts.
//
// Where a trusted outbound proxy is the only way out of the network, setting
// FASTMCP_SSRF_TRUST_PROXY to true skips the DNS and address checks and sends
// every fetch through the proxy named by HTTPS_PROXY or ALL_PROXY. NO_PROXY
// is ignored in that mode, and a fetch with no proxy configured is refused,
// because sending it direct would leave it with no protection at all. The
// protection then depends on what the proxy refuses.
//
// Every error wraps [ErrUnsafeURL] when the URL or its addresses were
// refused, or [ErrFetch] when an allowed fetch failed.
package ssrf
