package fastmcp

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var testSecret = []byte(strings.Repeat("s", 32))

func deleteCall(args string) binding {
	return binding{Method: "tools/call", Name: "delete_note", Args: json.RawMessage(args)}
}

// tamper flips one bit of the sealed bytes.
func tamper(token string) string {
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	raw[len(raw)/2] ^= 1
	return base64.RawURLEncoding.EncodeToString(raw)
}

// sealRaw seals bytes that are not an envelope, as only a holder of the key
// could.
func sealRaw(s *Server, plain string) string {
	sealed := s.sealer.aead.Seal(nil, nil, []byte(plain), nil) //nolint:gosec // G407: the AEAD draws a random nonce
	return base64.RawURLEncoding.EncodeToString(sealed)
}

func TestUnsealRejects(t *testing.T) {
	t.Parallel()
	notes := New("notes", WithStateKey(testSecret))
	cases := map[string]struct {
		sealer *Server
		token  func(*Server) string
		call   binding
	}{
		"expired": {
			New("notes", WithStateKey(testSecret), WithStateTTL(-time.Second)),
			func(s *Server) string { return s.seal(deleteCall(`{"id":"7"}`), nil, nil) },
			deleteCall(`{"id":"7"}`),
		},
		"wrong method": {
			notes,
			func(s *Server) string { return s.seal(deleteCall(`{"id":"7"}`), nil, nil) },
			binding{Method: "prompts/get", Name: "delete_note", Args: json.RawMessage(`{"id":"7"}`)},
		},
		"wrong name": {
			notes,
			func(s *Server) string { return s.seal(deleteCall(`{"id":"7"}`), nil, nil) },
			binding{Method: "tools/call", Name: "search_notes", Args: json.RawMessage(`{"id":"7"}`)},
		},
		"changed arguments": {
			notes,
			func(s *Server) string { return s.seal(deleteCall(`{"id":"7"}`), nil, nil) },
			deleteCall(`{"id":"8"}`),
		},
		"wrong audience": {
			New("other", WithStateKey(testSecret)),
			func(s *Server) string { return s.seal(deleteCall(`{"id":"7"}`), nil, nil) },
			deleteCall(`{"id":"7"}`),
		},
		"other key": {
			New("notes"),
			func(s *Server) string { return s.seal(deleteCall(`{"id":"7"}`), nil, nil) },
			deleteCall(`{"id":"7"}`),
		},
		"tampered": {
			notes,
			func(s *Server) string { return tamper(s.seal(deleteCall(`{"id":"7"}`), nil, nil)) },
			deleteCall(`{"id":"7"}`),
		},
		"not base64": {
			notes,
			func(*Server) string { return "not base64!" },
			deleteCall(`{"id":"7"}`),
		},
		"not an envelope": {
			notes,
			func(s *Server) string { return sealRaw(s, "not json") },
			deleteCall(`{"id":"7"}`),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := tc.token(tc.sealer)

			_, _, err := begin(t.Context(), notes, &mcp.CallToolRequest{}, tc.call, nil, token)

			rpcErr, ok := err.(*jsonrpc.Error) //nolint:errorlint // begin returns the error unwrapped
			if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "Invalid or expired requestState" {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestUnsealAccepts(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		sealer   *Server
		sealed   binding
		unsealed binding
	}{
		"same call": {
			New("notes", WithStateKey(testSecret)),
			deleteCall(`{"id":"7","force":true}`),
			deleteCall(`{"id":"7","force":true}`),
		},
		"reordered keys": {
			New("notes", WithStateKey(testSecret)),
			deleteCall(`{"id":"7","force":true}`),
			deleteCall(`{ "force": true, "id": "7" }`),
		},
		"decoded arguments": {
			New("notes", WithStateKey(testSecret)),
			deleteCall(`{"id":"7","force":true}`),
			binding{Method: "tools/call", Name: "delete_note", Args: map[string]any{"force": true, "id": "7"}},
		},
		"secret from the environment": {
			New("notes", WithEnv(func(key string) string { return map[string]string{stateKeyEnv: string(testSecret)}[key] })),
			deleteCall(`{"id":"7"}`),
			deleteCall(`{"id":"7"}`),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			unsealer := New("notes", WithStateKey(testSecret))
			token := tc.sealer.seal(tc.sealed, nil, nil)

			_, _, err := begin(t.Context(), unsealer, &mcp.CallToolRequest{}, tc.unsealed, nil, token)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestArgsDigestKeepsLargeIntegersExact(t *testing.T) {
	t.Parallel()
	a := argsDigest(json.RawMessage(`{"n":9007199254740993}`))
	b := argsDigest(json.RawMessage(`{"n":9007199254740992}`))

	if a == b {
		t.Fatal("two integers above 2^53 hashed the same")
	}
}

func TestSealCarriesAnswersAndValues(t *testing.T) {
	t.Parallel()
	s := New("notes")
	call := deleteCall(`{}`)
	answers := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}}
	values := map[string]json.RawMessage{"step": json.RawMessage(`2`)}

	_, r, err := begin(t.Context(), s, &mcp.CallToolRequest{}, call, nil, s.seal(call, answers, values))
	if err != nil {
		t.Fatal(err)
	}

	got, ok := r.answer("confirm")
	step, _ := r.getState("step")
	if !ok || got.Action != "accept" || got.Content["yes"] != true || string(step) != "2" {
		t.Fatalf("got %+v, %v, step %s", got, ok, step)
	}
}

func TestRandomStateKey(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts []ServerOption
		want bool
	}{
		"no secret":   {nil, true},
		"option":      {[]ServerOption{WithStateKey(testSecret)}, false},
		"environment": {[]ServerOption{WithEnv(func(key string) string { return map[string]string{stateKeyEnv: string(testSecret)}[key] })}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := New("s", tc.opts...).randomStateKey(); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}
