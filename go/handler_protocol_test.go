package fastmcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestHTTPReportsTheVersionAnOlderClientRequested(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(fastmcp.New("notes", withTestStateKey(), quiet()).Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct{ body, header, id, requested string }{
		"handshake":               {`{"jsonrpc":"2.0","id":"old","method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`, "", `"old"`, "2024-11-05"},
		"call":                    {`{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/list","params":{}}`, "2025-06-18", "9007199254740993", "2025-06-18"},
		"notification":            {notificationBodies["notifications/initialized"], "2025-11-25", "null", "2025-11-25"},
		"header takes precedence": {`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`, "2025-06-18", "1", "2025-06-18"},
		"undecodable":             {`{"id":1,`, "2025-11-25", "null", "2025-11-25"},
		"invalid ID":              {`{"jsonrpc":"2.0","id":{"x":1},"method":"tools/list"}`, "2025-11-25", "null", "2025-11-25"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := postBody(t, web.URL, c.body, http.Header{"Mcp-Protocol-Version": {c.header}})
			if got.StatusCode != http.StatusBadRequest || got.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("got %d %q", got.StatusCode, got.body)
			}
			var response struct {
				JSONRPC string
				ID      json.RawMessage
				Error   struct {
					Code    int
					Message string
					Data    mcp.UnsupportedProtocolVersionData
				}
			}
			if err := json.Unmarshal([]byte(got.body), &response); err != nil {
				t.Fatal(err)
			}
			data := response.Error.Data
			if response.JSONRPC != "2.0" || string(response.ID) != c.id || response.Error.Code != mcp.CodeUnsupportedProtocolVersion || response.Error.Message != "Unsupported protocol version" || data.Requested != c.requested || len(data.Supported) != 1 || data.Supported[0] != "2026-07-28" {
				t.Fatalf("got %s", got.body)
			}
		})
	}
}

func TestAnOldVersionDoesNotReplaceAnAcceptError(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(fastmcp.New("notes", withTestStateKey(), quiet()).Handler())
	t.Cleanup(web.Close)
	got := postBody(t, web.URL, listToolsBody, http.Header{"Mcp-Protocol-Version": {"2025-11-25"}, "Accept": {"application/json"}})
	if got.StatusCode != http.StatusBadRequest || !strings.Contains(got.body, "Accept must contain") {
		t.Fatalf("got %d %q", got.StatusCode, got.body)
	}
}
