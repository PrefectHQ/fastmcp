package providers_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

// opaqueReply is how an opaqueAPI answers one path.
type opaqueReply struct {
	status int
	body   string
}

// opaqueSeen is a request an opaqueAPI received.
type opaqueSeen struct {
	path, authorization, userAgent string
	form                           url.Values
	basicID, basicSecret           string
}

// opaqueAPI stands in for a provider's userinfo-style API: it answers
// each path as a test says, 404 for any other, and records the requests.
type opaqueAPI struct {
	*httptest.Server
	mu      sync.Mutex
	replies map[string]opaqueReply
	seen    []opaqueSeen
}

func newOpaqueAPI(t *testing.T, replies map[string]opaqueReply) *opaqueAPI {
	t.Helper()
	a := &opaqueAPI{replies: replies}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id, secret, _ := r.BasicAuth()
		a.mu.Lock()
		a.seen = append(a.seen, opaqueSeen{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("User-Agent"), r.PostForm, id, secret})
		reply, ok := a.replies[r.URL.Path]
		a.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(reply.status)
		_, _ = w.Write([]byte(reply.body))
	}))
	t.Cleanup(a.Close)
	return a
}

// requests returns the requests received at path.
func (a *opaqueAPI) requests(path string) []opaqueSeen {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []opaqueSeen
	for _, s := range a.seen {
		if s.path == path {
			out = append(out, s)
		}
	}
	return out
}

// client returns a client that sends every request to the same path on
// a, standing in for a provider's fixed https URLs.
func (a *opaqueAPI) client() *http.Client {
	return &http.Client{Transport: opaqueRewrite(a.rewrite)}
}

// rewrite moves u to the same path on a.
func (a *opaqueAPI) rewrite(u *url.URL) {
	target, _ := url.Parse(a.URL)
	u.Scheme, u.Host = target.Scheme, target.Host
}

// opaqueRewrite is a transport that changes each request's URL first.
type opaqueRewrite func(*url.URL)

func (rewrite opaqueRewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	rewrite(out.URL)
	out.Host = ""
	return http.DefaultTransport.RoundTrip(out)
}

const workosUserinfo = "/oauth2/userinfo"
