package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/store"
)

type factArgs struct {
	Fact string `json:"fact"`
}

// newAssistant returns a server whose remember tool keeps facts in each
// user's own session.
func newAssistant() *fastmcp.Server {
	s := fastmcp.New("assistant")
	fastmcp.AddTool(s, "remember", func(ctx context.Context, a factArgs) (string, error) {
		session, err := fastmcp.UserSession(ctx)
		if err != nil {
			return "", err
		}
		facts, _, err := fastmcp.SessionValue[[]string](ctx, session, "facts")
		if err != nil {
			return "", err
		}
		facts = append(facts, a.Fact)
		if err := session.Set(ctx, "facts", facts); err != nil {
			return "", err
		}
		return fmt.Sprintf("Remembered %d facts.", len(facts)), nil
	})
	return s
}

// connectAsUser connects to s over HTTP with the token of alice or bob.
func connectAsUser(s *fastmcp.Server, token string) (*client.Client, func()) {
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"alice-token": {ClientID: "app", Subject: "alice"},
		"bob-token":   {ClientID: "app", Subject: "bob"},
	}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	c, err := client.Connect(context.Background(),
		client.HTTP(web.URL, client.WithHTTPClient(&http.Client{Transport: bearer(token)})))
	if err != nil {
		panic(err)
	}
	return c, func() { _ = c.Close(); web.Close() }
}

// callAndPrint calls the tool and prints its text, or its error.
func callAndPrint(c *client.Client, name string, args any) {
	text, err := client.CallToolAs[string](context.Background(), c, name, args)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(text)
}

func ExampleUserSession() {
	s := newAssistant()
	alice, closeAlice := connectAsUser(s, "alice-token")
	defer closeAlice()
	bob, closeBob := connectAsUser(s, "bob-token")
	defer closeBob()

	callAndPrint(alice, "remember", factArgs{"likes tea"})
	callAndPrint(alice, "remember", factArgs{"lives in Ohio"})
	callAndPrint(bob, "remember", factArgs{"likes coffee"})
	// Output:
	// Remembered 1 facts.
	// Remembered 2 facts.
	// Remembered 1 facts.
}

type cartItem struct {
	SessionID fastmcp.SessionID `json:"session_id"`
	Item      string            `json:"item"`
}

// newShop returns a server whose carts are sessions that its
// create_session tool makes.
func newShop() *fastmcp.Server {
	s := fastmcp.New("shop")
	s.AddProvider(fastmcp.SessionProvider())
	fastmcp.AddTool(s, "add_to_cart", func(ctx context.Context, a cartItem) (string, error) {
		session, err := fastmcp.GetSession(ctx, a.SessionID)
		if err != nil {
			return "", err
		}
		cart, _, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
		if err != nil {
			return "", err
		}
		cart = append(cart, a.Item)
		if err := session.Set(ctx, "cart", cart); err != nil {
			return "", err
		}
		return fmt.Sprintf("%d items in cart.", len(cart)), nil
	})
	return s
}

// createSession calls the create_session tool and returns the new
// session's ID, which it returns as text.
func createSession(c *client.Client) fastmcp.SessionID {
	res, err := c.Session().CallTool(context.Background(), &mcp.CallToolParams{Name: "create_session"})
	if err != nil {
		panic(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	return fastmcp.SessionID(text.Text)
}

func ExampleGetSession() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newShop().InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	id := createSession(c)
	callAndPrint(c, "add_to_cart", cartItem{id, "apple"})
	callAndPrint(c, "add_to_cart", cartItem{id, "pear"})
	callAndPrint(c, "add_to_cart", cartItem{"made-up", "plum"})
	// Output:
	// 1 items in cart.
	// 2 items in cart.
	// Invalid or unknown session.
}

func ExampleSessionProvider() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newShop().InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	id := createSession(c)
	callAndPrint(c, "add_to_cart", cartItem{id, "apple"})
	callAndPrint(c, "end_session", map[string]any{"session_id": id})
	callAndPrint(c, "add_to_cart", cartItem{id, "pear"})
	// Output:
	// 1 items in cart.
	// session ended
	// Invalid or unknown session.
}

func ExampleSessionID() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newShop().InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	tools, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	for _, tool := range tools {
		if tool.Name == "add_to_cart" {
			schema, _ := json.Marshal(tool.InputSchema)
			fmt.Println(string(schema))
		}
	}
	// Output:
	// {"additionalProperties":false,"properties":{"item":{"type":"string"},"session_id":{"description":"Session identifier. Use a tool to create a session, then pass the resulting id here to persist state across calls in the same session.","type":"string"}},"required":["session_id","item"],"type":"object"}
}

func ExampleSessionIDDescription() {
	fmt.Println(fastmcp.SessionIDDescription)
	// Output:
	// Session identifier. Use a tool to create a session, then pass the resulting id here to persist state across calls in the same session.
}

// inTool runs fn as the handler of a tool, called once by a client in
// memory, which has no access token, and prints what it returns.
func inTool(s *fastmcp.Server, fn func(ctx context.Context) (string, error)) {
	fastmcp.AddTool(s, "run", func(ctx context.Context, _ struct{}) (string, error) { return fn(ctx) })
	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	callAndPrint(c, "run", nil)
}

// newCart creates a session and returns it.
func newCart(ctx context.Context) *fastmcp.SessionState {
	id, err := fastmcp.CreateSession(ctx)
	if err != nil {
		panic(err)
	}
	session, err := fastmcp.GetSession(ctx, id)
	if err != nil {
		panic(err)
	}
	return session
}

func ExampleCreateSession() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		id, err := fastmcp.CreateSession(ctx)
		if err != nil {
			return "", err
		}
		session, err := fastmcp.GetSession(ctx, id)
		if err != nil {
			return "", err
		}
		return strconv.FormatBool(session.ID() == id), nil
	})
	// Output: true
}

func ExampleEndSession() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		id, err := fastmcp.CreateSession(ctx)
		if err != nil {
			return "", err
		}
		if err := fastmcp.EndSession(ctx, id); err != nil {
			return "", err
		}
		_, resolveErr := fastmcp.GetSession(ctx, id)
		return strconv.FormatBool(errors.Is(resolveErr, fastmcp.ErrInvalidSession)), nil
	})
	// Output: true
}

func ExampleErrInvalidSession() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		_, err := fastmcp.GetSession(ctx, "made-up")
		return err.Error(), nil
	})
	// Output: Invalid or unknown session.
}

func ExampleErrSessionAuth() {
	inTool(fastmcp.New("assistant"), func(ctx context.Context) (string, error) {
		// A client in memory sends no access token.
		_, err := fastmcp.UserSession(ctx)
		return strconv.FormatBool(errors.Is(err, fastmcp.ErrSessionAuth)), nil
	})
	// Output: true
}

func ExampleSessionState() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.Set(ctx, "cart", []string{"apple"}); err != nil {
			return "", err
		}
		cart, found, err := fastmcp.SessionValue[[]string](ctx, session, "cart")
		return fmt.Sprint(cart, found), err
	})
	// Output: [apple] true
}

func ExampleSessionValue() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.Set(ctx, "total", 12.5); err != nil {
			return "", err
		}
		total, _, err := fastmcp.SessionValue[float64](ctx, session, "total")
		return fmt.Sprint(total), err
	})
	// Output: 12.5
}

func ExampleSessionState_ID() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		return strconv.Itoa(len(newCart(ctx).ID())), nil
	})
	// Output: 36
}

func ExampleSessionState_Get() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.Set(ctx, "cart", []string{"apple"}); err != nil {
			return "", err
		}
		raw, found, err := session.Get(ctx, "cart")
		return fmt.Sprintln(string(raw), found), err
	})
	// Output: ["apple"] true
}

func ExampleSessionState_Set() {
	ExampleSessionState_Get()
	// Output: ["apple"] true
}

func ExampleSessionState_Delete() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.Set(ctx, "cart", []string{"apple"}); err != nil {
			return "", err
		}
		if err := session.Delete(ctx, "cart"); err != nil {
			return "", err
		}
		_, found, err := session.Get(ctx, "cart")
		return strconv.FormatBool(found), err
	})
	// Output: false
}

func ExampleSessionState_Clear() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.Set(ctx, "cart", []string{"apple"}); err != nil {
			return "", err
		}
		if err := session.Clear(ctx); err != nil {
			return "", err
		}
		// A cleared session still resolves.
		_, err := fastmcp.GetSession(ctx, session.ID())
		return fmt.Sprint(err), nil
	})
	// Output: <nil>
}

func ExampleSessionState_End() {
	inTool(fastmcp.New("shop"), func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.End(ctx); err != nil {
			return "", err
		}
		_, err := fastmcp.GetSession(ctx, session.ID())
		return err.Error(), nil
	})
	// Output: Invalid or unknown session.
}

func ExampleWithSessionStore() {
	sessions := store.NewMemory()
	s := fastmcp.New("shop", fastmcp.WithSessionStore(sessions))
	inTool(s, func(ctx context.Context) (string, error) {
		session := newCart(ctx)
		if err := session.Set(ctx, "cart", []string{"apple"}); err != nil {
			return "", err
		}
		// Python FastMCP's key: the caller, here "anon" for a caller
		// without a token, and the session's ID.
		raw, _, err := sessions.Get(ctx, "fastmcp_state", "session:anon:"+string(session.ID()))
		var stored struct {
			Value struct {
				State json.RawMessage `json:"state"`
			} `json:"value"`
		}
		_ = json.Unmarshal(raw, &stored)
		return string(stored.Value.State), err
	})
	// Output: {"cart":["apple"]}
}

func ExampleWithSessionTTL() {
	// Sessions that create_session makes last an hour after their last
	// change, not the default day.
	s := fastmcp.New("shop", fastmcp.WithSessionTTL(time.Hour))
	s.AddProvider(fastmcp.SessionProvider())
	inTool(s, func(ctx context.Context) (string, error) {
		return strconv.Itoa(len(newCart(ctx).ID())), nil
	})
	// Output: 36
}

func ExampleWithMaxSessionSize() {
	s := fastmcp.New("shop", fastmcp.WithMaxSessionSize(64))
	inTool(s, func(ctx context.Context) (string, error) {
		err := newCart(ctx).Set(ctx, "note", strings.Repeat("x", 100))
		return "refused: " + strconv.FormatBool(err != nil), nil
	})
	// Output: refused: true
}

func ExampleWithMaxCallerSessions() {
	s := fastmcp.New("shop", fastmcp.WithMaxCallerSessions(1))
	inTool(s, func(ctx context.Context) (string, error) {
		first := newCart(ctx)
		if _, err := fastmcp.CreateSession(ctx); err == nil {
			return "", errors.New("a second session while the first is live")
		}
		// Ending the first frees its place.
		if err := first.End(ctx); err != nil {
			return "", err
		}
		_, err := fastmcp.CreateSession(ctx)
		return "created another", err
	})
	// Output: created another
}

func ExampleWithMaxCallerRules() {
	s := fastmcp.New("app", fastmcp.WithMaxCallerRules(1))
	inTool(s, func(ctx context.Context) (string, error) {
		if err := fastmcp.DisableComponents(ctx, fastmcp.Match{Tags: []string{"beta"}}); err != nil {
			return "", err
		}
		return "hidden", fastmcp.DisableComponents(ctx, fastmcp.Match{Tags: []string{"admin"}})
	})
	// Output: Error calling tool 'run': fastmcp: the caller has 1 visibility rules, the most the server allows (see WithMaxCallerRules)
}

// newPremiumServer returns a server whose premium tool is disabled until
// a caller unlocks it for itself.
func newPremiumServer() *fastmcp.Server {
	s := fastmcp.New("app")
	fastmcp.AddTool(s, "report", status, fastmcp.Tags("premium"))
	fastmcp.AddTool(s, "unlock", func(ctx context.Context, _ struct{}) (string, error) {
		return "unlocked", fastmcp.EnableComponents(ctx, fastmcp.Match{Tags: []string{"premium"}})
	})
	fastmcp.AddTool(s, "lock", func(ctx context.Context, _ struct{}) (string, error) {
		return "locked", fastmcp.ResetVisibility(ctx)
	})
	fastmcp.AddTool(s, "hide_lock", func(ctx context.Context, _ struct{}) (string, error) {
		return "hidden", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"lock"}})
	})
	s.Disable(fastmcp.Match{Tags: []string{"premium"}})
	return s
}

func ExampleEnableComponents() {
	s := newPremiumServer()
	alice, closeAlice := connectAsUser(s, "alice-token")
	defer closeAlice()
	bob, closeBob := connectAsUser(s, "bob-token")
	defer closeBob()

	callAndPrint(alice, "unlock", nil)
	callAndPrint(alice, "report", nil)
	callAndPrint(bob, "report", nil)
	// Output:
	// unlocked
	// OK
	// calling "tools/call": sending "tools/call": unknown tool "report": rejected by transport: Bad Request
}

func ExampleResetVisibility() {
	s := newPremiumServer()
	alice, closeAlice := connectAsUser(s, "alice-token")
	defer closeAlice()

	callAndPrint(alice, "unlock", nil)
	callAndPrint(alice, "lock", nil)
	callAndPrint(alice, "report", nil)
	// Output:
	// unlocked
	// locked
	// calling "tools/call": sending "tools/call": unknown tool "report": rejected by transport: Bad Request
}

func ExampleDisableComponents() {
	s := newPremiumServer()
	alice, closeAlice := connectAsUser(s, "alice-token")
	defer closeAlice()

	callAndPrint(alice, "hide_lock", nil)
	callAndPrint(alice, "lock", nil)
	// Output:
	// hidden
	// calling "tools/call": sending "tools/call": unknown tool "lock": rejected by transport: Bad Request
}
