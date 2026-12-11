package fastmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestContextRequestFunctionsAnswerNothingOutsideARequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, serverFound := fastmcp.ServerFrom(ctx)
	_, sessionFound := fastmcp.Session(ctx)
	_, extensionFound := fastmcp.ClientExtension(ctx, "x")

	got := fmt.Sprint(fastmcp.RequestMeta(ctx) == nil, fastmcp.ClientID(ctx) == "", fastmcp.ProtocolVersion(ctx) == "",
		fastmcp.Transport(ctx) == "", serverFound, sessionFound, extensionFound, fastmcp.ClientSupportsExtension(ctx, "x"))

	if got != "true true true true false false false false" {
		t.Fatalf("got %s", got)
	}
}

func TestSendNotificationOutsideARequestReturnsErrNoRequest(t *testing.T) {
	t.Parallel()

	err := fastmcp.SendNotification(t.Context(), "notifications/x", nil)

	if !errors.Is(err, fastmcp.ErrNoRequest) {
		t.Fatalf("got %v", err)
	}
}

func TestTransportNamesHowTheClientConnected(t *testing.T) {
	t.Parallel()
	want := map[string]string{"memory": "memory", "stdio": "stdio", "http": "streamable-http"}
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("transport", quiet())
			fastmcp.AddTool(s, "transport", func(ctx context.Context, _ struct{}) (string, error) {
				return fastmcp.Transport(ctx), nil
			})

			got, err := tr.Connect(t, s).CallTool(t.Context(), "transport", nil)

			if err != nil || textOf(t, got) != want[tr.Name] {
				t.Fatalf("got %v, %v; want %q", got, err, want[tr.Name])
			}
		})
	}
}

// describeRequest returns what the request-reading functions say about the
// request being handled, as JSON.
func describeRequest(ctx context.Context, _ struct{}) (string, error) {
	_, server := fastmcp.ServerFrom(ctx)
	_, session := fastmcp.Session(ctx)
	settings, declared := fastmcp.ClientExtension(ctx, "io.example/ext")
	out, err := json.Marshal(map[string]any{
		"clientID": fastmcp.ClientID(ctx), "version": fastmcp.ProtocolVersion(ctx),
		"traceMeta": fastmcp.RequestMeta(ctx)["trace"], "server": server, "session": session,
		"settings": settings, "declared": declared, "supports": fastmcp.ClientSupportsExtension(ctx, "io.example/ext"),
		"supportsOther": fastmcp.ClientSupportsExtension(ctx, "io.example/other"),
	})
	return string(out), err
}

func TestRequestFunctionsReadTheLiveRequest(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("live", quiet())
	fastmcp.AddTool(s, "describe", describeRequest)
	caps := &mcp.ClientCapabilities{Extensions: map[string]any{"io.example/ext": map[string]any{"mode": "fast"}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, &mcp.ClientOptions{Capabilities: caps}).
		Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "describe", Meta: mcp.Meta{"client_id": "cli-7", "trace": "abc"}})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(textOf(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"clientID": "cli-7", "version": "2026-07-28", "traceMeta": "abc", "server": true, "session": true,
		"settings": map[string]any{"mode": "fast"}, "declared": true, "supports": true, "supportsOther": false,
	}
	if gotJSON, wantJSON := mustJSON(got), mustJSON(want); gotJSON != wantJSON {
		t.Fatalf("got %s\nwant %s", gotJSON, wantJSON)
	}
}

func mustJSON(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(out)
}

func TestAnExtensionDeclaredWithoutSettingsHasEmptySettings(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("bare", quiet())
	fastmcp.AddTool(s, "settings", func(ctx context.Context, _ struct{}) (string, error) {
		settings, declared := fastmcp.ClientExtension(ctx, "io.example/ext")
		return mustJSON([]any{settings, declared}), nil
	})
	caps := &mcp.ClientCapabilities{Extensions: map[string]any{"io.example/ext": nil}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, &mcp.ClientOptions{Capabilities: caps}).
		Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "settings"})

	if got := textOf(t, res); err != nil || got != "[null,true]" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSendNotificationWritesOnTheRequestsStream(t *testing.T) {
	t.Parallel()
	for name, connect := range rawTransports {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("notify", withTestStateKey(), quiet())
			fastmcp.AddTool(s, "notify", func(ctx context.Context, _ struct{}) (string, error) {
				err := fastmcp.SendNotification(ctx, "notifications/example", map[string]int{"n": 1})
				return "sent", err
			})
			c := connect(t, s)

			c.send(t, toolCall(3, "notify", map[string]any{}))
			msgs := c.untilResponse(t, 3)

			if got := messageKinds(t, msgs); !slices.Equal(got, []string{"notifications/example", "response 3"}) || !strings.Contains(msgs[0], `"n":1`) {
				t.Fatalf("messages %q", msgs)
			}
		})
	}
}

//nolint:staticcheck // SA1019: 2026-07-28 deprecates logging, but LoggerNamed still sends it.
func TestLoggerNamedSendsTheLoggerName(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("named", quiet())
	fastmcp.AddTool(s, "log", func(ctx context.Context, _ struct{}) (string, error) {
		fastmcp.LoggerNamed(ctx, "importer").Log(ctx, mcp.LevelNotice, "halfway")
		return "", nil
	})
	logs := make(chan *mcp.LoggingMessageParams, 1)
	opts := &mcp.ClientOptions{LoggingMessageHandler: func(_ context.Context, req *mcp.LoggingMessageRequest) { logs <- req.Params }}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, opts).
		Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	_, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "log", Meta: mcp.Meta{mcp.MetaKeyLogLevel: "debug"}})

	if got := <-logs; err != nil || got.Logger != "importer" || got.Level != "notice" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestADetachedContextHasNoSessionAndTheServersProtocolVersionByDefault(t *testing.T) {
	t.Parallel()
	ctx := fastmcp.Detach(t.Context(), fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})

	_, sessionFound := fastmcp.Session(ctx)

	if sessionFound || fastmcp.ProtocolVersion(ctx) != "2026-07-28" {
		t.Fatalf("got session %v, version %q", sessionFound, fastmcp.ProtocolVersion(ctx))
	}
}

func TestMasksErrorDetailsFollowsTheServerInARequestAndAfterDetach(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		opts []fastmcp.ServerOption
		want string
	}{
		"masking":    {[]fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()}, "true true"},
		"not masked": {nil, "false false"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("mask", append(tt.opts, quiet())...)
			fastmcp.AddTool(s, "mask", func(ctx context.Context, _ struct{}) (string, error) {
				detached := fastmcp.Detach(ctx, fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})
				return fmt.Sprint(fastmcp.MasksErrorDetails(ctx), " ", fastmcp.MasksErrorDetails(detached)), nil
			})

			res, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "mask"})

			if got := textOf(t, res); err != nil || got != tt.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestMasksErrorDetailsIsFalseWithoutAServer(t *testing.T) {
	t.Parallel()
	detached := fastmcp.Detach(t.Context(), fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})

	if fastmcp.MasksErrorDetails(t.Context()) || fastmcp.MasksErrorDetails(detached) {
		t.Fatal("reported masking")
	}
}
