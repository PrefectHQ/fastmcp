package tasks_test

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

func TestAnswersWorkForAsLongAsTheTaskIsKept(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"greet", "pair"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := fastmcp.New("slow answers", fastmcp.WithStateTTL(time.Minute), fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
					fastmcp.WithExtension(tasks.New(tasks.TTL(time.Hour), tasks.Tool(tool, tasks.Optional))))
				addGreet(s)
				addPair(s)
				if err := s.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
				c := fastmcptest.Connect(t, s, client.WithElicitationHandler(answer))
				task, err := c.CallToolTask(t.Context(), tool, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = task.Wait(t.Context(), "input_required"); err != nil {
					t.Fatal(err)
				}

				// Thirty minutes is past the server's WithStateTTL and
				// within the task's TTL.
				time.Sleep(30 * time.Minute)
				got, err := task.Result(t.Context())

				if err != nil || got.IsError {
					t.Fatalf("got %+v, %v", got, err)
				}
			})
		})
	}
}

func TestProgressChangesWhenATaskWasLastUpdated(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := fastmcptest.Connect(t, serve(t, tasks.New(tasks.Tool("later", tasks.Optional)), func(s *fastmcp.Server) {
			fastmcp.AddTool(s, "later", func(ctx context.Context, _ none) (string, error) {
				time.Sleep(time.Second)
				fastmcp.Progress(ctx, 1, 2, "half")
				<-ctx.Done()
				return "", ctx.Err()
			})
		}))
		task, err := c.CallToolTask(t.Context(), "later", nil)
		if err != nil {
			t.Fatal(err)
		}
		// The tool reports progress a second after the task starts.
		time.Sleep(2 * time.Second)
		synctest.Wait()

		got, err := task.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		created, _ := time.Parse(time.RFC3339Nano, got.CreatedAt)
		updated, _ := time.Parse(time.RFC3339Nano, got.LastUpdatedAt)
		if got.StatusMessage != "half" || updated.Sub(created) != time.Second {
			t.Fatalf("got %+v", got)
		}
	})
}

// sameUser verifies two tokens of one user of one client.
func sameUser() *auth.StaticTokenVerifier {
	return &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"first":  {ClientID: "app", Subject: "ada"},
		"second": {ClientID: "app", Subject: "ada"},
	}}
}

func TestALegAfterAnAnswerSeesTheAnsweringTokenInItsHeaderToo(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tokens", fastmcp.WithAuth(sameUser()), fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithExtension(tasks.New(tasks.Tool("whoami", tasks.Optional))))
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ none) (string, error) {
		if _, err := fastmcp.Elicit[name](ctx, "who", "Who is there?"); err != nil {
			return "", err
		}
		token, _ := fastmcp.AccessToken(ctx)
		return token.Token + " " + fastmcp.AllHeaders(ctx).Get("Authorization"), nil
	})
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	srv := httptestServer(t, s)
	first, err := client.Connect(t.Context(), client.HTTP(srv.URL, client.WithBearerToken("first")), client.WithElicitationHandler(answer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	task, err := first.CallToolTask(t.Context(), "whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := task.Wait(t.Context(), "input_required")
	if err != nil {
		t.Fatal(err)
	}
	responses := map[string]any{}
	for key := range waiting.InputRequests {
		responses[key] = map[string]any{"action": "accept", "content": map[string]any{"name": "Ada"}}
	}

	if err = update(t.Context(), httpRawClient(t, srv.URL, "Authorization", "Bearer second"), task.ID(), responses); err != nil {
		t.Fatal(err)
	}
	done, err := task.Wait(t.Context(), "")

	if err != nil || done.Result == nil || text(t, done.Result) != "second Bearer second" {
		t.Fatalf("got %+v, %v", done, err)
	}
}

func TestAClientIDWithABarIsNotAnotherClientsUser(t *testing.T) {
	t.Parallel()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"bar":  {ClientID: "x|y"},
		"user": {ClientID: "x", Subject: "y"},
	}}
	s := fastmcp.New("scoped", fastmcp.WithAuth(verifier), fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		fastmcp.WithExtension(tasks.New(tasks.Tool("sum", tasks.Optional))))
	addSum(s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	srv := httptestServer(t, s)
	bar, err := client.Connect(t.Context(), client.HTTP(srv.URL, client.WithBearerToken("bar")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bar.Close() })
	id := finishedSum(t, bar)

	_, err = getTask(t.Context(), httpRawClient(t, srv.URL, "Authorization", "Bearer user"), id)

	if code(err) != -32602 {
		t.Fatalf("got %v", err)
	}
}

// flipper lists "op" taking "a" until flipped, then taking only "b".
type flipper struct {
	fastmcp.BaseProvider
	flipped atomic.Bool
}

func (f *flipper) ListTools(context.Context) ([]*mcp.Tool, error) {
	prop := "a"
	if f.flipped.Load() {
		prop = "b"
	}
	return []*mcp.Tool{{Name: "op", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{prop: map[string]any{"type": "integer"}},
		"required": []any{prop}, "additionalProperties": false,
	}}}, nil
}

func (f *flipper) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "op" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran"}}}, true, nil
}

func TestALegRoutesWithTheListsAsTheyAreWhenItRuns(t *testing.T) {
	t.Parallel()
	for name, mounted := range map[string]bool{"top-level": false, "mounted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			quiet := fastmcp.WithLogger(slog.New(slog.DiscardHandler))
			f, b := &flipper{}, newBlocker()
			ext := tasks.New(tasks.Tool("op", tasks.Required), tasks.Tool("block", tasks.Required), tasks.Concurrency(1))
			inner := fastmcp.New("inner", quiet, fastmcp.WithExtension(ext))
			inner.AddProvider(f)
			b.add(inner)
			top := inner
			if mounted {
				// The parent's extension holds the mounted server's tasks,
				// so its slot is the one the blocker takes.
				top = fastmcp.New("parent", quiet, fastmcp.WithExtension(tasks.New(tasks.Concurrency(1))))
				top.Mount(inner)
			}
			if err := top.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = top.Shutdown(context.Background()) })
			c := fastmcptest.Connect(t, top)
			startBlock(t, c, b)
			task, err := c.CallToolTask(t.Context(), "op", map[string]any{"a": 1})
			if err != nil {
				t.Fatal(err)
			}

			// The schema changes while the task waits for the slot.
			f.flipped.Store(true)
			close(b.release)
			res, err := task.Result(t.Context())

			if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
				t.Fatalf("got %v, %+v", err, res)
			}
		})
	}
}
