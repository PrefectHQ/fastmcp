//go:build interop

package interop_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/store/file"
)

// sessionsScript is Python FastMCP's side of the sessions test. It acts as
// the caller aliceToken stands for, on a server whose session store is a
// file tree that the Go server shares.
const sessionsScript = "testdata/sessions_python.py"

// aliceToken is the caller sessionsScript acts as: client "app", issuer
// "https://a.example", subject "alice".
var aliceToken = auth.StaticToken{ClientID: "app", Subject: "alice", Claims: map[string]any{"iss": "https://a.example"}}

type cartArgs struct {
	SessionID fastmcp.SessionID `json:"session_id"`
	Item      string            `json:"item,omitempty"`
}

type factArgs struct {
	Fact string `json:"fact"`
}

// sessionsServer is the Go twin of the server in sessionsScript, keeping
// its sessions in the file tree at dir.
func sessionsServer(t *testing.T, dir string) *fastmcp.Server {
	t.Helper()
	st, err := file.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := fastmcp.New("shop", fastmcp.WithSessionStore(st))
	s.AddProvider(fastmcp.SessionProvider())
	fastmcp.AddTool(s, "add_to_cart", func(ctx context.Context, a cartArgs) ([]string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return nil, err
		}
		cart, _, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
		cart = append(cart, a.Item)
		return cart, cmpErr(err, session.Set(ctx, "cart", cart))
	})
	fastmcp.AddTool(s, "view_cart", func(ctx context.Context, a cartArgs) ([]string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return nil, err
		}
		cart, _, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
		return cart, err
	})
	fastmcp.AddTool(s, "remember", func(ctx context.Context, a factArgs) ([]string, error) {
		session, err := fastmcp.UserSession(ctx)
		if err != nil {
			return nil, err
		}
		facts, _, err := fastmcp.SessionValue[[]string](ctx, session, "facts")
		facts = append(facts, a.Fact)
		return facts, cmpErr(err, session.Set(ctx, "facts", facts))
	})
	fastmcp.AddTool(s, "facts", func(ctx context.Context, _ struct{}) ([]string, error) {
		session, err := fastmcp.UserSession(ctx)
		if err != nil {
			return nil, err
		}
		facts, _, err := fastmcp.SessionValue[[]string](ctx, session, "facts")
		return facts, err
	})
	fastmcp.AddTool(s, "relock", func(ctx context.Context, _ struct{}) (string, error) {
		if err := fastmcp.ResetVisibility(ctx); err != nil {
			return "", err
		}
		return "unlocked by name", fastmcp.EnableComponents(ctx, fastmcp.Match{Names: []string{"premium"}})
	})
	fastmcp.AddTool(s, "premium", func(context.Context, struct{}) (string, error) { return "premium", nil }, fastmcp.Tags("premium"))
	s.Disable(fastmcp.Match{Tags: []string{"premium"}})
	return s
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

type bearerToken string

func (b bearerToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// connectAsAlice serves s over HTTP and connects as aliceToken's caller.
func connectAsAlice(t *testing.T, s *fastmcp.Server) *client.Client {
	t.Helper()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"alice-token": aliceToken}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(&http.Client{Transport: bearerToken("alice-token")})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func call[T any](t *testing.T, c *client.Client, name string, args any) T {
	t.Helper()
	v, err := client.CallToolAs[T](t.Context(), c, name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

// pythonSessions runs sessionsScript and decodes the JSON it prints.
func pythonSessions(t *testing.T, out any, args ...string) {
	t.Helper()
	// G204: every argument is a constant of this test, a directory it
	// made, or a session ID a server made.
	cmd := exec.CommandContext(timeout(t), "uv", append([]string{"run", "--quiet", "--script", sessionsScript}, args...)...) //nolint:gosec // see above
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stdout, out); err != nil {
		t.Fatalf("%v in %q", err, stdout)
	}
}

type pythonView struct {
	Cart    []string `json:"cart"`
	Facts   []string `json:"facts"`
	Premium string   `json:"premium"`
	Listed  bool     `json:"listed"`
}

// TestGoAndPythonShareSessionsThroughAStore has Python FastMCP write a
// session, a user session, and a visibility rule into a file tree, a Go
// server read and add to them, and Python read what Go wrote.
func TestGoAndPythonShareSessionsThroughAStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var written struct {
		SessionID fastmcp.SessionID `json:"session_id"`
	}
	pythonSessions(t, &written, "write", dir)
	c := connectAsAlice(t, sessionsServer(t, dir))
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	goView := pythonView{
		Cart:    call[[]string](t, c, "add_to_cart", cartArgs{written.SessionID, "pear"}),
		Facts:   call[[]string](t, c, "remember", factArgs{"coffee"}),
		Premium: call[string](t, c, "premium", nil),
		Listed:  slices.ContainsFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == "premium" }),
	}
	goSession := fastmcp.SessionID(call[string](t, c, "create_session", nil))
	call[[]string](t, c, "add_to_cart", cartArgs{goSession, "plum"})
	call[string](t, c, "relock", nil)
	var pythonSees, pythonSeesGos pythonView
	pythonSessions(t, &pythonSees, "read", dir, string(written.SessionID))
	pythonSessions(t, &pythonSeesGos, "read", dir, string(goSession))

	want := []pythonView{
		{Cart: []string{"apple", "pear"}, Facts: []string{"tea", "coffee"}, Premium: "premium", Listed: true},
		{Cart: []string{"apple", "pear"}, Facts: []string{"tea", "coffee"}, Premium: "premium", Listed: true},
		{Cart: []string{"plum"}, Facts: []string{"tea", "coffee"}, Premium: "premium", Listed: true},
	}
	if got := []pythonView{goView, pythonSees, pythonSeesGos}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
