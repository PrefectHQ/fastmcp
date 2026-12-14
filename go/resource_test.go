package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// returns builds a resource handler that returns v and err.
func returns[Out any](v Out, err error) func(context.Context) (Out, error) {
	return func(context.Context) (Out, error) { return v, err }
}

func readContents(t *testing.T, s *fastmcp.Server, uri string) *mcp.ResourceContents {
	t.Helper()
	res, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatal(err)
	}
	return res.Contents[0]
}

func readError(t *testing.T, s *fastmcp.Server, uri string) *jsonrpc.Error {
	t.Helper()
	_, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		t.Fatalf("got %v, want a JSON-RPC error", err)
	}
	return rpcErr
}

func TestResourceReturnsText(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "config://greeting", returns("hello", nil))

	got := readContents(t, s, "config://greeting")

	if got.Text != "hello" || got.MIMEType != "text/plain" || got.URI != "config://greeting" {
		t.Fatalf("got %+v", got)
	}
}

func TestResourceReturnsBlob(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "data://raw", returns([]byte{0, 1, 2}, nil))

	got := readContents(t, s, "data://raw")

	if string(got.Blob) != "\x00\x01\x02" || got.MIMEType != "application/octet-stream" {
		t.Fatalf("got %+v", got)
	}
}

func TestResourceReturnsJSON(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "config://settings", returns(map[string]string{"theme": "dark"}, nil))

	got := readContents(t, s, "config://settings")

	if got.Text != `{"theme":"dark"}` || got.MIMEType != "application/json" {
		t.Fatalf("got %+v", got)
	}
}

func TestResourceMIMETypeOptionReplacesTheDefault(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "note://readme", returns("# Hi", nil), fastmcp.MIMEType("text/markdown"))

	got := readContents(t, s, "note://readme")

	if got.MIMEType != "text/markdown" {
		t.Fatalf("got %+v", got)
	}
}

func TestResourceServesAnApp(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "ui://notes/chart", returns("<!doctype html>", nil), fastmcp.MIMEType(fastmcp.MIMETypeApp))

	got := readContents(t, s, "ui://notes/chart")

	if got.MIMEType != "text/html;profile=mcp-app" {
		t.Fatalf("got %+v", got)
	}
}

func TestResourceMIMETypeDefaults(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		uri  string
		opts []fastmcp.ResourceOption
		want string
	}{
		"ui resource":                       {"ui://notes/chart", nil, "text/html;profile=mcp-app"},
		"ui scheme in capitals":             {"UI://notes/chart", nil, "text/html;profile=mcp-app"},
		"ui resource with type":             {"ui://notes/chart", []fastmcp.ResourceOption{fastmcp.MIMEType("text/html")}, "text/html"},
		"scheme cut short":                  {"ui:", nil, "text/plain"},
		"other resource":                    {"notes://chart", nil, "text/plain"},
		"scheme that merely starts with ui": {"uix://notes/chart", nil, "text/plain"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("r")
			fastmcp.AddResource(s, c.uri, returns("<!doctype html>", nil), c.opts...)

			read := readContents(t, s, c.uri)
			listed, err := connect(t, s).ListResources(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}

			if read.MIMEType != c.want || listed.Resources[0].MIMEType != c.want {
				t.Fatalf("read %q, listed %q, want %q", read.MIMEType, listed.Resources[0].MIMEType, c.want)
			}
		})
	}
}

func TestResourceTemplateServesAnAppByDefault(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResourceTemplate(s, "ui://notes/{id}", func(_ context.Context, p noteParams) (string, error) {
		return "<!doctype html>" + p.ID, nil
	})

	read := readContents(t, s, "ui://notes/7")
	listed, err := connect(t, s).ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if read.MIMEType != "text/html;profile=mcp-app" || listed.ResourceTemplates[0].MIMEType != "text/html;profile=mcp-app" {
		t.Fatalf("read %q, listed %q", read.MIMEType, listed.ResourceTemplates[0].MIMEType)
	}
}

func TestResourceResultPassesThrough(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	raw := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
		{URI: "multi://a", Text: "a"}, {URI: "multi://b", Text: "b"},
	}}
	fastmcp.AddResource(s, "multi://all", returns(raw, nil))

	res, err := connect(t, s).ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "multi://all"})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Contents) != 2 || res.Contents[1].Text != "b" {
		t.Fatalf("got %+v", res.Contents)
	}
}

func TestResourceResultWithRequestStateIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "raw://state", returns(&mcp.ReadResourceResult{RequestState: "unsealed"}, nil))

	got := readError(t, s, "raw://state")

	if got.Code != jsonrpc.CodeInternalError {
		t.Fatalf("got %v", got)
	}
}

func TestResourceThatFailsToMarshalIsAnError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "num://nan", returns(math.NaN(), nil))

	got := readError(t, s, "num://nan")

	if got.Message != "json: unsupported value: NaN" {
		t.Fatalf("got %v", got)
	}
}

func TestResourceIsListedWithItsOptions(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("r")
	fastmcp.AddResource(s, "config://settings", returns(1, nil),
		fastmcp.Title("Settings"), fastmcp.Description("All settings"), fastmcp.Tags("config"))

	res, err := connect(t, s).ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	got := res.Resources[0]
	want := fmt.Sprint(map[string]any{"tags": []any{"config"}})
	if got.Name != "config://settings" || got.Title != "Settings" || got.Description != "All settings" ||
		got.MIMEType != "application/json" || fmt.Sprint(got.Meta["fastmcp"]) != want {
		t.Fatalf("got %+v", got)
	}
}

func TestHiddenAndMissingResourceErrorsIncludeOnlyTheRequestedURI(t *testing.T) {
	t.Parallel()
	const uri = "note://team/alice's"
	hidden := fastmcp.New("hidden", fastmcp.WithMaskErrorDetails())
	fastmcp.AddResource(hidden, uri, returns("secret", nil), fastmcp.Authorize(fastmcp.RequireScopes("admin")))

	for name, s := range map[string]*fastmcp.Server{"hidden": hidden, "missing": fastmcp.New("missing")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := readError(t, s, uri)
			if got.Code != jsonrpc.CodeInvalidParams || got.Message != `Resource not found: "note://team/alice's"` || string(got.Data) != `{"uri":"note://team/alice's"}` {
				t.Fatalf("got %+v, data %s", got, got.Data)
			}
		})
	}
}

func TestResourceErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts        []fastmcp.ServerOption
		err         error
		wantCode    int64
		wantMessage string
	}{
		"not found": {
			err: fmt.Errorf("note 7: %w", fastmcp.ErrNotFound), wantCode: jsonrpc.CodeInvalidParams,
			wantMessage: "Resource not found: 'fail://x'",
		},
		"not found, masked": {
			opts: []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			err:  fastmcp.ErrNotFound, wantCode: jsonrpc.CodeInvalidParams, wantMessage: "Resource not found: 'fail://x'",
		},
		"plain": {
			err: errors.New("disk on fire"), wantCode: jsonrpc.CodeInternalError, wantMessage: "disk on fire",
		},
		"plain, masked": {
			opts: []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			err:  errors.New("disk on fire"), wantCode: jsonrpc.CodeInternalError,
			wantMessage: "Error reading resource 'fail://x'",
		},
		"wrapped JSON-RPC error, masked": {
			opts:     []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			err:      fmt.Errorf("upstream: %w", &jsonrpc.Error{Code: -32001, Message: "password is hunter2"}),
			wantCode: jsonrpc.CodeInternalError, wantMessage: "Error reading resource 'fail://x'",
		},
		"JSON-RPC error marked visible, masked": {
			opts:     []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			err:      fastmcp.Errorf("upstream: %w", &jsonrpc.Error{Code: -32001, Message: "busy"}),
			wantCode: -32001, wantMessage: "upstream: busy",
		},
		"JSON-RPC error, masked": {
			opts:     []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			err:      &jsonrpc.Error{Code: -32001, Message: "custom"},
			wantCode: -32001, wantMessage: "custom",
		},
		"fastmcp error, masked": {
			opts: []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			err:  fastmcp.Errorf("no access"), wantCode: jsonrpc.CodeInternalError, wantMessage: "no access",
		},
		"JSON-RPC error": {
			err:      &jsonrpc.Error{Code: -32001, Message: "custom"},
			wantCode: -32001, wantMessage: "custom",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("r", append(tc.opts, fastmcp.WithLogger(slog.New(slog.DiscardHandler)))...)
			fastmcp.AddResource(s, "fail://x", returns("", tc.err))

			got := readError(t, s, "fail://x")

			if got.Code != tc.wantCode || got.Message != tc.wantMessage {
				t.Fatalf("got %d %q", got.Code, got.Message)
			}
		})
	}
}
