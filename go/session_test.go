package fastmcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/store"
)

type itemArgs struct {
	Item string `json:"item"`
}

// addToCart appends the item to the cart in session and returns how many
// items it holds.
func addToCart(ctx context.Context, session *fastmcp.SessionState, item string) (string, error) {
	cart, _, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
	if err != nil {
		return "", err
	}
	cart = append(cart, item)
	return strconv.Itoa(len(cart)), session.Set(ctx, "cart", cart)
}

// viewCart returns the cart in session as JSON.
func viewCart(ctx context.Context, session *fastmcp.SessionState) (string, error) {
	cart, _, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
	return string(must(json.Marshal(cart))), err
}

// userCartServer is a shop whose cart is each caller's UserSession.
func userCartServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("shop", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, opts...)...)
	fastmcp.AddTool(s, "add_to_cart", func(ctx context.Context, a itemArgs) (string, error) {
		session, err := fastmcp.UserSession(ctx)
		if err != nil {
			return "", err
		}
		return addToCart(ctx, session, a.Item)
	})
	fastmcp.AddTool(s, "view_cart", func(ctx context.Context, _ struct{}) (string, error) {
		session, err := fastmcp.UserSession(ctx)
		if err != nil {
			return "", err
		}
		return viewCart(ctx, session)
	})
	return s
}

// sessionCall calls the tool and returns its first text, after "error: "
// when the result is a tool error, or the JSON-RPC error.
func sessionCall(t *testing.T, cs *mcp.ClientSession, name string, args any) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "rpc error: " + err.Error()
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	if res.IsError {
		return "error: " + text.Text
	}
	return text.Text
}

func TestAUserSessionKeepsStateAcrossCalls(t *testing.T) {
	t.Parallel()
	s := userCartServer()
	alice := connectAs(t, s, "alice")
	sessionCall(t, alice, "add_to_cart", itemArgs{"apple"})

	second := sessionCall(t, alice, "add_to_cart", itemArgs{"banana"})
	view := sessionCall(t, connectAs(t, s, "alice"), "view_cart", struct{}{})

	if second != "2" || view != `["apple","banana"]` {
		t.Fatalf("got %s, then %s", second, view)
	}
}

func TestEachCallerHasItsOwnUserSession(t *testing.T) {
	t.Parallel()
	s := userCartServer()
	sessionCall(t, connectAs(t, s, "alice"), "add_to_cart", itemArgs{"apple"})

	if got := sessionCall(t, connectAs(t, s, "bob"), "view_cart", struct{}{}); got != "null" {
		t.Fatalf("bob sees %s", got)
	}
}

func TestAUserSessionNeedsAnAccessToken(t *testing.T) {
	t.Parallel()
	cases := map[string][]fastmcp.ServerOption{
		"unmasked": nil,
		"masked":   {fastmcp.WithMaskErrorDetails()},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := sessionCall(t, connectAs(t, userCartServer(opts...), ""), "view_cart", struct{}{})

			if got != "error: "+fastmcp.ErrSessionAuth.Error() {
				t.Fatalf("got %s", got)
			}
		})
	}
}

type cartArgs struct {
	SessionID fastmcp.SessionID `json:"session_id"`
	Item      string            `json:"item,omitempty"`
}

// sessionCartServer is a shop whose carts are sessions that
// create_session makes.
func sessionCartServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("shop", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, opts...)...)
	s.AddProvider(fastmcp.SessionProvider())
	fastmcp.AddTool(s, "add_to_cart", func(ctx context.Context, a cartArgs) (string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return "", err
		}
		return addToCart(ctx, session, a.Item)
	})
	fastmcp.AddTool(s, "view_cart", func(ctx context.Context, a cartArgs) (string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return "", err
		}
		return viewCart(ctx, session)
	})
	fastmcp.AddTool(s, "clear_cart", func(ctx context.Context, a cartArgs) (string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return "", err
		}
		return "cleared", session.Clear(ctx)
	})
	fastmcp.AddTool(s, "which_session", func(ctx context.Context, a cartArgs) (string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return "", err
		}
		return string(session.ID()), nil
	})
	return s
}

func create(t *testing.T, cs *mcp.ClientSession) fastmcp.SessionID {
	t.Helper()
	return fastmcp.SessionID(sessionCall(t, cs, "create_session", struct{}{}))
}

var uuid4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestCreateSessionReturnsDistinctUUIDs(t *testing.T) {
	t.Parallel()
	cs := connectAs(t, sessionCartServer(), "alice")

	first, second := create(t, cs), create(t, cs)

	if !uuid4.MatchString(string(first)) || first == second {
		t.Fatalf("got %s and %s", first, second)
	}
}

func TestASessionKeepsStateAcrossCalls(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"alice", ""} {
		t.Run(token, func(t *testing.T) {
			t.Parallel()
			s := sessionCartServer()
			id := create(t, connectAs(t, s, token))
			sessionCall(t, connectAs(t, s, token), "add_to_cart", cartArgs{id, "apple"})
			sessionCall(t, connectAs(t, s, token), "add_to_cart", cartArgs{id, "banana"})

			view := sessionCall(t, connectAs(t, s, token), "view_cart", cartArgs{SessionID: id})
			which := sessionCall(t, connectAs(t, s, token), "which_session", cartArgs{SessionID: id})

			if view != `["apple","banana"]` || which != string(id) {
				t.Fatalf("got %s and %s", view, which)
			}
		})
	}
}

func TestSessionsAreSeparate(t *testing.T) {
	t.Parallel()
	cs := connectAs(t, sessionCartServer(), "alice")
	first, second := create(t, cs), create(t, cs)
	sessionCall(t, cs, "add_to_cart", cartArgs{first, "apple"})

	if got := sessionCall(t, cs, "view_cart", cartArgs{SessionID: second}); got != "null" {
		t.Fatalf("the second session holds %s", got)
	}
}

// TestAnotherCallersSessionAnswersAsAnUnknownOne checks that a session
// ID another caller created gets the answer an ID nobody created gets.
func TestAnotherCallersSessionAnswersAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"view_cart", "end_session"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			s := sessionCartServer()
			alices := create(t, connectAs(t, s, "alice"))
			bob := connectAs(t, s, "bob")

			foreign := sessionCall(t, bob, tool, cartArgs{SessionID: alices})
			unknown := sessionCall(t, bob, tool, cartArgs{SessionID: "never-created"})
			still := sessionCall(t, connectAs(t, s, "alice"), "view_cart", cartArgs{SessionID: alices})

			if foreign != unknown || foreign != "error: Invalid or unknown session." || still != "null" {
				t.Fatalf("foreign: %s\nunknown: %s\nalice: %s", foreign, unknown, still)
			}
		})
	}
}

func TestAnInvalidSessionIsSeenWhenErrorsAreMasked(t *testing.T) {
	t.Parallel()
	cs := connectAs(t, sessionCartServer(fastmcp.WithMaskErrorDetails()), "alice")

	if got := sessionCall(t, cs, "view_cart", cartArgs{SessionID: "never-created"}); got != "error: Invalid or unknown session." {
		t.Fatalf("got %s", got)
	}
}

func TestEndingASessionInvalidatesIt(t *testing.T) {
	t.Parallel()
	cs := connectAs(t, sessionCartServer(), "alice")
	id := create(t, cs)
	sessionCall(t, cs, "add_to_cart", cartArgs{id, "apple"})

	ended := sessionCall(t, cs, "end_session", cartArgs{SessionID: id})
	after := sessionCall(t, cs, "view_cart", cartArgs{SessionID: id})

	if ended != "session ended" || after != "error: Invalid or unknown session." {
		t.Fatalf("got %s, then %s", ended, after)
	}
}

func TestClearingASessionKeepsIt(t *testing.T) {
	t.Parallel()
	cs := connectAs(t, sessionCartServer(), "alice")
	id := create(t, cs)
	sessionCall(t, cs, "add_to_cart", cartArgs{id, "apple"})
	sessionCall(t, cs, "clear_cart", cartArgs{SessionID: id})

	if got := sessionCall(t, cs, "view_cart", cartArgs{SessionID: id}); got != "null" {
		t.Fatalf("got %s", got)
	}
}

func TestWithoutTheProviderNoSessionResolves(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("shop", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "view_cart", func(ctx context.Context, a cartArgs) (string, error) {
		_, err := fastmcp.GetSession(ctx, a.SessionID)
		return "found", err
	})

	if got := sessionCall(t, connectAs(t, s, ""), "view_cart", cartArgs{SessionID: "made-up"}); got != "error: Invalid or unknown session." {
		t.Fatalf("got %s", got)
	}
}

func inputProperty(t *testing.T, cs *mcp.ClientSession, tool, property string) map[string]any {
	t.Helper()
	res := must(cs.ListTools(t.Context(), nil))
	for _, tl := range res.Tools {
		if tl.Name == tool {
			schema := must(json.Marshal(tl.InputSchema))
			var parsed struct {
				Properties map[string]map[string]any `json:"properties"`
				Required   []string                  `json:"required"`
			}
			_ = json.Unmarshal(schema, &parsed)
			prop := parsed.Properties[property]
			prop["required"] = parsed.Required
			return prop
		}
	}
	t.Fatalf("no tool %s", tool)
	return nil
}

type describedArgs struct {
	SessionID fastmcp.SessionID `json:"session_id" jsonschema:"The handle for this workflow."`
}

type contractArgs struct {
	SessionID fastmcp.SessionID `json:"session_id" jsonschema:"Session identifier. Use a tool to create a session, then pass the resulting id here to persist state across calls in the same session."`
}

func TestASessionIDArgumentDescribesHowToGetOne(t *testing.T) {
	t.Parallel()
	s := sessionCartServer()
	fastmcp.AddTool(s, "described", func(context.Context, describedArgs) (string, error) { return "", nil })
	fastmcp.AddTool(s, "contract", func(context.Context, contractArgs) (string, error) { return "", nil })
	cs := connectAs(t, s, "")
	cases := map[string]string{
		"view_cart":   fastmcp.SessionIDDescription,
		"end_session": fastmcp.SessionIDDescription,
		"described":   "The handle for this workflow.\n\n" + fastmcp.SessionIDDescription,
		"contract":    fastmcp.SessionIDDescription,
	}
	for tool, want := range cases {
		prop := inputProperty(t, cs, tool, "session_id")
		if prop["description"] != want || prop["type"] != "string" || !slicesContain(prop["required"], "session_id") {
			t.Errorf("%s: %v", tool, prop)
		}
	}
}

func slicesContain(list any, s string) bool {
	strs, _ := list.([]string)
	for _, v := range strs {
		if v == s {
			return true
		}
	}
	return false
}

func TestTheSessionProviderListsItsTools(t *testing.T) {
	t.Parallel()
	got := listed(t, connectAs(t, sessionCartServer(), ""))
	want := []string{"add_to_cart", "clear_cart", "create_session", "end_session", "view_cart", "which_session"}

	for _, name := range want {
		if !slicesContain(got, "tool "+name) {
			t.Errorf("%s is not listed in %q", name, got)
		}
	}
}

func TestTheSessionProviderAdvertisesWrappedStringResults(t *testing.T) {
	t.Parallel()
	tool := listedTool(t, connect(t, sessionCartServer()), "create_session")

	want := `{"properties":{"result":{"type":"string"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true}`
	if got := wireJSON(t, tool.OutputSchema); got != want {
		t.Fatalf("output schema %s", got)
	}
}

// pythonSessionKey is the key Python FastMCP stores the session id of
// the scopeTokens caller token under.
func pythonSessionKey(token, id string) string {
	principal := `["client","https://idp.example.com","user-` + token + `"]`
	sum := sha256.Sum256([]byte(principal))
	return "session:" + hex.EncodeToString(sum[:]) + ":" + id
}

func TestSessionsAreStoredAsPythonStoresThem(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	s := sessionCartServer(fastmcp.WithSessionStore(mem))
	cs := connectAs(t, s, "alice")
	id := create(t, cs)
	sessionCall(t, cs, "add_to_cart", cartArgs{id, "apple"})

	raw, ok, err := mem.Get(t.Context(), "fastmcp_state", pythonSessionKey("alice", string(id)))
	var stored struct {
		Value struct {
			Created float64             `json:"_created"`
			State   map[string][]string `json:"state"`
		} `json:"value"`
	}
	_ = json.Unmarshal(raw, &stored)

	if !ok || err != nil || stored.Value.Created == 0 || stored.Value.State["cart"][0] != "apple" {
		t.Fatalf("got %s, %v, %v", raw, ok, err)
	}
}

func TestAUserSessionIsStoredAsPythonStoresIt(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	sessionCall(t, connectAs(t, userCartServer(fastmcp.WithSessionStore(mem)), "alice"), "add_to_cart", itemArgs{"apple"})

	raw, _, _ := mem.Get(t.Context(), "fastmcp_state", pythonSessionKey("alice", "_user"))

	if string(raw) != `{"value":{"state":{"cart":["apple"]}}}` {
		t.Fatalf("got %s", raw)
	}
}
