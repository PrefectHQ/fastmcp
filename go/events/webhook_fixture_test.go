package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// The webhook tests serve the receiver over TLS on in-memory pipes, so
// they run inside synctest bubbles, and point every callback host at a
// public address that the dial hook sends to the receiver instead.

// publicAddr is what every callback host resolves to in the tests.
var publicAddr = netip.MustParseAddr("93.184.215.14")

// A pipeListener accepts the server ends of the pipes its dial makes.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(93, 184, 215, 14), Port: 443}
}

// A chanConn is one end of an in-memory connection whose writes are
// buffered, unlike net.Pipe's: both TLS ends send close_notify when they
// close, and over net.Pipe each would block on the other until its
// five-second write deadline.
type chanConn struct {
	in      <-chan []byte
	out     chan<- []byte
	pending []byte
	closed  chan struct{}
	peer    <-chan struct{}
	once    sync.Once
}

func chanPipe() (net.Conn, net.Conn) {
	toB, toA := make(chan []byte, 1024), make(chan []byte, 1024)
	a := &chanConn{in: toA, out: toB, closed: make(chan struct{})}
	b := &chanConn{in: toB, out: toA, closed: make(chan struct{}), peer: a.closed}
	a.peer = b.closed
	return a, b
}

func (c *chanConn) Read(p []byte) (int, error) {
	if len(c.pending) == 0 {
		select {
		case c.pending = <-c.in:
		default:
			select {
			case c.pending = <-c.in:
			case <-c.closed:
				return 0, net.ErrClosed
			case <-c.peer:
				select {
				case c.pending = <-c.in:
				default:
					return 0, io.EOF
				}
			}
		}
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *chanConn) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	case <-c.peer:
		return 0, io.ErrClosedPipe
	case c.out <- bytes.Clone(p):
		return len(p), nil
	}
}

func (c *chanConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *chanConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *chanConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *chanConn) SetDeadline(time.Time) error      { return nil }
func (c *chanConn) SetReadDeadline(time.Time) error  { return nil }
func (c *chanConn) SetWriteDeadline(time.Time) error { return nil }

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := chanPipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		return nil, errors.New("connection refused")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A delivery is one POST the receiver took.
type delivery struct {
	header http.Header
	body   map[string]any
}

// A receiver is a webhook endpoint that checks each POST's signature,
// echoes verification challenges, and answers deliveries with the status
// that answer returns for the nth delivery, 200 when answer is nil.
type receiver struct {
	secret string
	srv    *httptest.Server
	ln     *pipeListener

	mu         sync.Mutex
	deliveries []delivery
	challenges int
	dialed     []string
	answer     func(n int, body map[string]any) int
	// handler, when set, answers every request instead.
	handler http.Handler
	echo    func(challenge string) string
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{secret: NewWebhookSecret(), ln: newPipeListener()}
	r.srv = httptest.NewUnstartedServer(r)
	_ = r.srv.Listener.Close()
	r.srv.Listener = r.ln
	r.srv.StartTLS()
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if r.handler != nil {
		r.handler.ServeHTTP(w, req)
		return
	}
	r.record(w, req)
}

// record answers req as a receiver does: it verifies it, echoes a
// challenge, and records an event.
func (r *receiver) record(w http.ResponseWriter, req *http.Request) {
	data, _ := io.ReadAll(req.Body)
	body, err := VerifyWebhook([]string{r.secret}, req.Header, data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if body["type"] == "verification" {
		r.challenges++
		challenge, _ := body["challenge"].(string)
		if r.echo != nil {
			challenge = r.echo(challenge)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": challenge})
		return
	}
	r.deliveries = append(r.deliveries, delivery{header: req.Header, body: body})
	status := http.StatusOK
	if r.answer != nil {
		status = r.answer(len(r.deliveries), body)
	}
	w.WriteHeader(status)
}

func (r *receiver) got() []delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]delivery(nil), r.deliveries...)
}

// kinds returns the data of each event delivered, and the type of each
// control message, in order.
func (r *receiver) kinds() []string {
	var out []string
	for _, d := range r.got() {
		if kind, ok := d.body["type"].(string); ok {
			out = append(out, kind)
			continue
		}
		data, _ := d.body["data"].(map[string]any)
		repo, _ := data["repo"].(string)
		out = append(out, repo)
	}
	return out
}

func (r *receiver) setAnswer(answer func(n int, body map[string]any) int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

// webhooksTo returns webhook delivery that resolves every host to
// publicAddr and connects to r, and trusts r's certificate.
func webhooksTo(r *receiver, opts ...WebhookOption) *Webhooks {
	transport, _ := r.srv.Client().Transport.(*http.Transport)
	cfg := transport.TLSClientConfig.Clone()
	// A synctest bubble's clock starts in 2000, before the test
	// certificate was made.
	cfg.Time = func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }
	opts = append([]WebhookOption{WithWebhookTLS(cfg), WithoutSender()}, opts...)
	w := NewWebhooks(opts...)
	w.resolve = func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{publicAddr}, nil }
	w.dial = func(ctx context.Context, _, address string) (net.Conn, error) {
		r.mu.Lock()
		r.dialed = append(r.dialed, address)
		r.mu.Unlock()
		return r.ln.dial(ctx)
	}
	return w
}

type build struct {
	Repo string `json:"repo"`
}

type buildFilter struct {
	Repo string `json:"repo,omitempty"`
}

// tokens are the bearer tokens the test servers accept.
var tokens = map[string]auth.StaticToken{
	"alice": {ClientID: "app", Subject: "alice", Claims: map[string]any{"iss": "https://issuer.example"}, Scopes: []string{"read"}},
	"bob":   {ClientID: "app", Subject: "bob"},
}

// A webhookServer is a server whose events extension delivers the event
// type "build" by webhook.
type webhookServer struct {
	x       *Extension
	builds  *Type[build]
	handler http.Handler
}

func newWebhookServer(w *Webhooks, opts ...Option) *webhookServer {
	x := New(append([]Option{WithWebhooks(w), WithoutSources()}, opts...)...)
	builds := DefineFiltered(x, "build", func(_ context.Context, b build, f buildFilter) (build, bool, error) {
		return b, f.Repo == "" || f.Repo == b.Repo, nil
	})
	s := fastmcp.New("ci", fastmcp.WithExtension(x), fastmcp.WithAuth(&auth.StaticTokenVerifier{Tokens: tokens}))
	return &webhookServer{x: x, builds: builds, handler: s.Handler()}
}

func (s *webhookServer) emit(t *testing.T, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		if err := s.builds.Emit(context.Background(), build{Repo: repo}); err != nil {
			t.Fatal(err)
		}
	}
}

// call sends one JSON-RPC request to h as the holder of token, and
// returns its result or its error.
func call(t *testing.T, h http.Handler, token, method string, params map[string]any) (map[string]any, *jsonrpc.Error) {
	t.Helper()
	withMeta := map[string]any{"_meta": map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "raw", "version": "0"},
	}}
	for k, v := range params {
		withMeta[k] = v
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": withMeta})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", method)
	if name, ok := params["name"].(string); ok {
		req.Header.Set("Mcp-Name", name)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for line := range strings.SplitSeq(body, "\n") {
		if rest, ok := strings.CutPrefix(line, "data: "); ok {
			body = rest
		}
	}
	var resp struct {
		Result map[string]any `json:"result"`
		Error  *jsonrpc.Error `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decoding %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	delete(resp.Result, "_meta")
	return resp.Result, resp.Error
}

// subscribeParams returns the params of an events/subscribe of build to
// r, with extra merged in.
func subscribeTo(r *receiver, extra map[string]any) map[string]any {
	p := map[string]any{"name": "build", "delivery": map[string]any{"mode": "webhook", "url": "https://example.com/hooks", "secret": r.secret}}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// mustSubscribe subscribes as token and fails the test on an error.
func mustSubscribe(t *testing.T, s *webhookServer, token string, params map[string]any) map[string]any {
	t.Helper()
	res, rpcErr := call(t, s.handler, token, "events/subscribe", params)
	if rpcErr != nil {
		t.Fatalf("events/subscribe: %v", rpcErr)
	}
	return res
}

func deliver(t *testing.T, s *webhookServer) {
	t.Helper()
	if err := s.x.DeliverWebhooks(context.Background()); err != nil {
		t.Fatal(err)
	}
}
