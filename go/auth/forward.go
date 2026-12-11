package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// authorizationServerMetadataPath is where a RemoteAuthProvider serves
	// the forwarded RFC 8414 metadata, as Python FastMCP's providers do.
	authorizationServerMetadataPath = "/.well-known/oauth-authorization-server"
	// forwardedMetadataTTL is how long a forwarded document is served
	// without fetching it again, so that unauthenticated requests to a
	// public route do not each become a request to the authorization
	// server.
	forwardedMetadataTTL = 5 * time.Minute
	// forwardedMetadataRetry is how long after a failed fetch no request
	// fetches again.
	forwardedMetadataRetry = 5 * time.Second
	// forwardedMetadataTimeout limits the fetch of each URL, as httpx's
	// default does in Python, so a refresh, which can outlive every request
	// that waits for it, ends within this much per URL.
	forwardedMetadataTimeout = 5 * time.Second
)

// metadataForwarder serves the authorization server's metadata from a
// cache that one fetch at a time refreshes, with the rules of Python
// FastMCP's RemoteAuthProvider: the first URL that answers 2xx with JSON
// wins, and after a failed refresh the last document is served, or else
// 500.
type metadataForwarder struct {
	urls   []string
	name   string
	logger *slog.Logger
	fetch  func(ctx context.Context, url string) ([]byte, error)

	// mu guards the fields below. It is not held across a fetch, so a
	// request served from the cache never waits for one.
	mu sync.Mutex
	// refreshing is closed when the refresh in flight ends, and nil when
	// none is. A burst of requests on an empty cache waits for this one
	// rather than each fetching the document.
	refreshing chan struct{}
	document   []byte
	expiresAt  time.Time
	retryAt    time.Time
}

func newMetadataForwarder(opts RemoteAuthOptions) *metadataForwarder {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport:     ownTransport(),
			Timeout:       forwardedMetadataTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	name := opts.AuthorizationServerName
	if name == "" {
		name = "authorization server"
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &metadataForwarder{
		urls:   opts.AuthorizationServerMetadataURLs,
		name:   name,
		logger: logger,
		fetch:  func(ctx context.Context, url string) ([]byte, error) { return get(ctx, client, url) },
	}
}

// ServeHTTP answers a GET or HEAD with the metadata, and any other method
// with 405, as Starlette does for a GET route.
func (f *metadataForwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		plainText(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	document, ok := f.current(r.Context())
	status := http.StatusOK
	if !ok {
		// The body leaves out why, which the log has: the route is public,
		// and the error can name the upstream's URL and internal addresses.
		status = http.StatusInternalServerError
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]string{
			"error":             "server_error",
			"error_description": "Failed to fetch " + f.name + " metadata",
		})
		document = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(document)))
	w.WriteHeader(status)
	_, _ = w.Write(document)
}

// current returns the cached document, refreshing it when it has expired
// and the last failure is more than forwardedMetadataRetry ago. After a
// failed refresh it returns the last document, if there is one.
//
// The refresh runs in its own goroutine, detached from every request and
// bounded by forwardedMetadataTimeout for each URL, and each request waits
// for it only until its own context ends. A client that hangs up gets its
// answer at once, but the refresh goes on: cancelling it would fail it and
// start the retry window, in which every client gets 500.
func (f *metadataForwarder) current(ctx context.Context) ([]byte, bool) {
	if document, ok := f.cached(); ok {
		return document, true
	}
	f.mu.Lock()
	done := f.refreshing
	if done == nil && !time.Now().Before(f.retryAt) {
		done = make(chan struct{})
		f.refreshing = done
		go f.refresh(context.WithoutCancel(ctx), done)
	}
	f.mu.Unlock()
	if done != nil {
		select {
		case <-ctx.Done():
		case <-done:
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.document, f.document != nil
}

// refresh fetches the first URL that answers with JSON and caches its
// document, or starts the retry window when none does. It clears the
// refresh in flight before it closes done, so a request that wakes on done
// never waits for a refresh that has ended.
func (f *metadataForwarder) refresh(ctx context.Context, done chan struct{}) {
	var document []byte
	for _, url := range f.urls {
		var err error
		if document, err = f.fetchJSON(ctx, url); err == nil {
			break
		}
		f.logger.Warn("auth: fetching the authorization server metadata failed", "url", url, "error", err)
	}
	f.mu.Lock()
	if document != nil {
		f.document, f.expiresAt = document, time.Now().Add(forwardedMetadataTTL)
	} else {
		f.retryAt = time.Now().Add(forwardedMetadataRetry)
	}
	f.refreshing = nil
	f.mu.Unlock()
	close(done)
}

// cached returns the document while it is less than forwardedMetadataTTL
// old.
func (f *metadataForwarder) cached() ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.document, f.document != nil && time.Now().Before(f.expiresAt)
}

// fetchJSON fetches url and returns its body as compact JSON, the form
// Starlette's JSONResponse writes the document Python decoded.
func (f *metadataForwarder) fetchJSON(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, forwardedMetadataTimeout)
	defer cancel()
	body, err := f.fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	var value any
	if err := decodeJSON(body, &value); err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	// decodeJSON accepted the body, so it compacts.
	_ = json.Compact(&compact, body)
	return compact.Bytes(), nil
}
