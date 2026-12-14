package fastmcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

const (
	secretBearer = "Bearer s3cret-bearer"
	secretCookie = "session=s3cret-cookie"
	secretToken  = "s3cret-token"
)

func snapshotWithCredentials() fastmcp.RequestSnapshot {
	return fastmcp.RequestSnapshot{
		ID:     "7",
		Method: "tools/call",
		Meta:   map[string]any{"trace": "abc"},
		Header: http.Header{
			"Authorization":             {secretBearer},
			"cookie":                    {secretCookie},
			"Proxy-Authorization":       {"Basic s3cret-proxy"},
			"Ocp-Apim-Subscription-Key": {"s3cret-subscription"},
			"X-Functions-Key":           {"s3cret-functions"},
			"DPoP":                      {"s3cret-proof"},
			"x-api_key":                 {"s3cret-api", "s3cret-second"},
			"X_SUBSCRIPTION_KEY":        {"s3cret-mixed"},
			"x-functions_key":           {"s3cret-underscore"},
			"X-Trace":                   {"trace-1"},
		},
		AccessToken: &fastmcp.VerifiedToken{
			Token: secretToken, ClientID: "client-1", Scopes: []string{"read"}, Subject: "ada",
			ExpiresAt: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC),
		},
	}
}

// loggedAs returns what a slog handler writes for the snapshot.
func loggedAs(handler func(*bytes.Buffer) slog.Handler, value any) string {
	var out bytes.Buffer
	slog.New(handler(&out)).Info("snapshot", "snap", value)
	return out.String()
}

func TestPrintingASnapshotLeavesOutItsCredentials(t *testing.T) {
	t.Parallel()
	snap := snapshotWithCredentials()
	text := func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) }
	jsonHandler := func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) }

	for name, got := range map[string]string{
		"String":            snap.String(),
		"%v":                fmt.Sprintf("%v", snap),
		"%+v":               fmt.Sprintf("%+v", snap),
		"%#v":               fmt.Sprintf("%#v", snap),
		"%s":                fmt.Sprintf("%s", snap), //nolint:gosimple // the verb is what the test covers
		"%d":                fmt.Sprintf("%d", snap),
		"%v pointer":        fmt.Sprintf("%v", &snap),
		"%+v inside":        fmt.Sprintf("%+v", struct{ Snapshot fastmcp.RequestSnapshot }{snap}),
		"slog text":         loggedAs(text, snap),
		"slog json":         loggedAs(jsonHandler, snap),
		"slog text pointer": loggedAs(text, &snap),
		"slog json pointer": loggedAs(jsonHandler, &snap),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(got, "s3cret") {
				t.Fatalf("output contains credentials: %s", got)
			}
			if !strings.Contains(got, "trace-1") || !strings.Contains(got, "client-1") {
				t.Fatalf("output lost the harmless fields: %s", got)
			}
		})
	}
}

func TestPrintingAVerifiedTokenLeavesOutTheBearerToken(t *testing.T) {
	t.Parallel()
	token := snapshotWithCredentials().AccessToken
	text := func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) }
	jsonHandler := func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) }

	for name, got := range map[string]string{
		"%v":        fmt.Sprintf("%v", token),
		"%+v":       fmt.Sprintf("%+v", *token),
		"%#v":       fmt.Sprintf("%#v", token),
		"%d":        fmt.Sprintf("%d", token),
		"slog text": loggedAs(text, token),
		"slog json": loggedAs(jsonHandler, token),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(got, secretToken) || !strings.Contains(got, "client-1") {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestAnEmptySnapshotPrints(t *testing.T) {
	t.Parallel()

	got := fmt.Sprint(fastmcp.RequestSnapshot{})

	if !strings.HasPrefix(got, "RequestSnapshot{") {
		t.Fatalf("got %s", got)
	}
}

func TestASnapshotStillMarshalsItsCredentialsToJSON(t *testing.T) {
	t.Parallel()
	snap := snapshotWithCredentials()

	data, err := json.Marshal(snap)
	var back fastmcp.RequestSnapshot
	decodeErr := json.Unmarshal(data, &back)

	if err != nil || decodeErr != nil || back.AccessToken.Token != secretToken || back.Header.Get("Authorization") != secretBearer ||
		!reflect.DeepEqual(back.Header, snap.Header) || back.Method != "tools/call" || back.Meta["trace"] != "abc" {
		t.Fatalf("got %+v, %v, %v", back, err, decodeErr)
	}
}

func TestASnapshotKeepsTheRequestsMethodMetaAndToken(t *testing.T) {
	t.Parallel()
	call := capturedAsk(t)

	snap := call.snap

	if snap.Method != "tools/call" || snap.Meta[mcp.MetaKeyProtocolVersion] != "2026-07-28" {
		t.Fatalf("got method %q, meta %v", snap.Method, snap.Meta)
	}
}

func TestADetachedContextServesTheSnapshotsMetaAndToken(t *testing.T) {
	t.Parallel()
	snap := snapshotWithCredentials()
	snap.Meta = map[string]any{"client_id": "cli-9", mcp.MetaKeyProtocolVersion: "2026-07-28"}

	ctx := fastmcp.Detach(t.Context(), snap, fastmcp.RequestSink{})
	token, tokenFound := fastmcp.AccessToken(ctx)
	again, _ := fastmcp.Snapshot(ctx)

	if fastmcp.ClientID(ctx) != "cli-9" || fastmcp.ProtocolVersion(ctx) != "2026-07-28" || !tokenFound || token.Token != secretToken ||
		!jsonEqual(t, again, snap) {
		t.Fatalf("got client %q, token %v, snapshot %v", fastmcp.ClientID(ctx), token, again)
	}
}

func TestASnapshotOfADetachedContextWithoutATokenHasNone(t *testing.T) {
	t.Parallel()
	ctx := fastmcp.Detach(t.Context(), fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})

	snap, ok := fastmcp.Snapshot(ctx)

	if !ok || snap.AccessToken != nil {
		t.Fatalf("got %+v, %v", snap, ok)
	}
}

func TestALiveSnapshotCarriesTheTokenAndTheRequestsDetails(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("snap", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "snap", func(ctx context.Context, _ struct{}) (string, error) {
		snap, _ := fastmcp.Snapshot(ctx)
		return fmt.Sprint(snap.Method, " ", snap.AccessToken.Subject, " ", snap.Header.Get("Authorization") != ""), nil
	})
	srv := httptest.NewServer(s.Handler(fastmcp.Auth(notesTokens())))
	t.Cleanup(srv.Close)
	cs, err := connectWithToken(t, srv.URL, "good")
	if err != nil {
		t.Fatal(err)
	}

	res := callTool(t, cs, "snap", map[string]any{})

	if text, _ := res.Content[0].(*mcp.TextContent); text.Text != "tools/call user-1 true" {
		t.Fatalf("got %+v", res.Content)
	}
}

func TestPrintingASnapshotRedactsEveryCredentialLookingHeader(t *testing.T) {
	t.Parallel()
	snap := fastmcp.RequestSnapshot{Header: http.Header{
		"X-Api-Key": {"s3cret-key"}, "X-Auth-Token": {"s3cret-tok"}, "X-Client-Secret": {"s3cret-sec"},
		"Set-Cookie": {"s3cret-set"}, "X-Trace": {"trace-1"},
	}}

	got := fmt.Sprintf("%v", snap)

	for _, secret := range []string{"s3cret-key", "s3cret-tok", "s3cret-sec", "s3cret-set"} {
		if strings.Contains(got, secret) {
			t.Fatalf("output has %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "trace-1") {
		t.Fatalf("lost the harmless header: %s", got)
	}
}

func TestPrintingATokenLeavesOutClaimsThatHoldTheBearerToken(t *testing.T) {
	t.Parallel()
	token := &fastmcp.VerifiedToken{Token: secretToken, ClientID: "c", Claims: map[string]any{
		"token": secretToken, "note": "copy " + secretToken, "access_token": "other-secret", "sub": "ada",
	}}

	got := fmt.Sprintf("%v %+v", token, *token)

	if strings.Contains(got, secretToken) || strings.Contains(got, "other-secret") || !strings.Contains(got, "ada") {
		t.Fatalf("got %s", got)
	}
}
