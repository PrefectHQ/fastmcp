package events

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"

	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
)

// A deliveryFailure is a POST that failed, in one of the categories
// SEP-3415 names: connection_refused, tls_error, timeout, http_4xx, or
// http_5xx.
type deliveryFailure struct {
	category string
	// retry is false for an answer that says not to send the event again.
	retry bool
}

func failed(category string) *deliveryFailure {
	return &deliveryFailure{category: category, retry: true}
}

// post sends one signed JSON body to the address the URL's host resolves
// to now, and returns the start of the answer. The whole attempt, from
// resolving the host to reading the answer, gets the webhook timeout, so
// a receiver that trickles its answer cannot hold the sender pass, and
// every other subscription, indefinitely.
func (w *Webhooks) post(ctx context.Context, rawURL, secret, messageID, subscriptionID string, payload any) ([]byte, *deliveryFailure) {
	ctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	answer, failure := w.postOnce(ctx, rawURL, secret, messageID, subscriptionID, payload)
	if failure != nil && ctx.Err() != nil {
		return nil, failed("timeout")
	}
	return answer, failure
}

func (w *Webhooks) postOnce(ctx context.Context, rawURL, secret, messageID, subscriptionID string, payload any) ([]byte, *deliveryFailure) {
	// The URL and secret were checked when the subscription was made.
	u, _ := url.Parse(rawURL)
	key, _ := secretBytes(secret)
	u.User = nil
	addr, failure := w.pinnedAddress(ctx, u.Hostname())
	if failure != nil {
		return nil, failure
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
	data := bytes.TrimSuffix(body.Bytes(), []byte("\n"))
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(data))
	req.Header = signedHeaders(key, messageID, subscriptionID, data, now())
	dial := w.dial
	pinned := net.JoinHostPort(addr.String(), port)
	client := &http.Client{
		Transport: &http.Transport{
			// No proxy from the environment: the connection goes to the
			// address that was checked, and only there.
			Proxy: nil,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dial(ctx, network, pinned)
			},
			TLSClientConfig:   w.tls.Clone(),
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, connectFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, w.maxBodyLength))
	if err != nil {
		return nil, failed("connection_refused")
	}
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return answer, nil
	case code >= 400 && code < 500:
		// 410 and 413 say "do not send this again"; the event is given up.
		return nil, &deliveryFailure{category: "http_4xx", retry: code != http.StatusGone && code != http.StatusRequestEntityTooLarge}
	default:
		return nil, &deliveryFailure{category: "http_5xx", retry: true}
	}
}

// connectFailure returns the category of a request that got no answer.
func connectFailure(err error) *deliveryFailure {
	var verify *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	if errors.As(err, &verify) || errors.As(err, &record) || errors.As(err, &alert) {
		return failed("tls_error")
	}
	return failed("connection_refused")
}

// pinnedAddress resolves host once and checks where it points, against
// DNS rebinding: unless private addresses are allowed, every address must
// be public. A refusal is reported like an unreachable host, so the error
// says nothing about the server's own network.
func (w *Webhooks) pinnedAddress(ctx context.Context, host string) (netip.Addr, *deliveryFailure) {
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		addrs, _ = w.resolve(ctx, host)
	}
	if len(addrs) == 0 {
		return netip.Addr{}, failed("connection_refused")
	}
	for _, a := range addrs {
		if !w.allowPrivate && !ssrf.IsAllowed(a) {
			return netip.Addr{}, failed("connection_refused")
		}
	}
	return addrs[0].Unmap(), nil
}

// lookupHost resolves host with the system resolver.
func lookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}
