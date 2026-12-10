package auth_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// introspectionVector is an introspection response that Python FastMCP's
// IntrospectionTokenVerifier judged, with the request it sent.
type introspectionVector struct {
	Name     string `json:"name"`
	Verifier struct {
		ClientAuthMethod string    `json:"client_auth_method"`
		RequiredScopes   []string  `json:"required_scopes"`
		Audience         oneOrMany `json:"audience"`
	} `json:"verifier"`
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body"`
	Raw     *string         `json:"raw"`
	Request struct {
		Method        string `json:"method"`
		Authorization string `json:"authorization"`
		ContentType   string `json:"content_type"`
		Accept        string `json:"accept"`
		Form          string `json:"form"`
	} `json:"request"`
	Expect *verifiedToken `json:"expect"`
}

// sentRequest is what an introspection endpoint received.
type sentRequest struct {
	Method, Authorization, ContentType, Accept, Form string
}

// introspectionEndpoint answers every request with status and body, and
// records the last request.
func introspectionEndpoint(t *testing.T, status int, body []byte) (string, *sentRequest) {
	t.Helper()
	sent := &sentRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		form, _ := io.ReadAll(r.Body)
		*sent = sentRequest{r.Method, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("Accept"), string(form)}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, sent
}

// goRefusesIntrospection are responses Python accepts that Go refuses on
// purpose: Python writes a list with its repr, and it reads any truthy
// active as active, where RFC 7662 makes active a boolean.
var goRefusesIntrospection = map[string]string{
	"client id list":         "the client ID is a list",
	"scope list with a list": "a scope is a list",
	"active as a string":     "active is not the JSON boolean true",
}

func TestIntrospectionAgreesWithPython(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/introspection_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []introspectionVector `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, c := range vectors.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			body := []byte(c.Body)
			if c.Raw != nil {
				body = []byte(*c.Raw)
			}
			endpoint, sent := introspectionEndpoint(t, c.Status, body)
			v, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
				IntrospectionURL: endpoint,
				ClientID:         "resource-server",
				ClientSecret:     "s3cret:with/odd chars",
				ClientAuthMethod: c.Verifier.ClientAuthMethod,
				RequiredScopes:   c.Verifier.RequiredScopes,
				Audience:         c.Verifier.Audience,
			})
			if err != nil {
				t.Fatal(err)
			}

			got, err := v.VerifyToken(t.Context(), "opaque-token")

			want := sentRequest{c.Request.Method, c.Request.Authorization, c.Request.ContentType, c.Request.Accept, c.Request.Form}
			if *sent != want {
				t.Errorf("sent %+v\nwant %+v", *sent, want)
			}
			if c.Expect == nil || goRefusesIntrospection[c.Name] != "" {
				if !errors.Is(err, fastmcp.ErrInvalidToken) {
					t.Fatalf("got %+v, %v; Python refused the token", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Python accepted the token: %v", err)
			}
			// Python's expires_at of 0 means no expiry, which Go writes as
			// the zero time.
			if c.Expect.ExpiresAt != nil && *c.Expect.ExpiresAt == 0 {
				c.Expect.ExpiresAt = nil
			}
			if a, b := asJSON(t, c.Expect), asJSON(t, asPython(t, got)); !jsonEqual(a, b) {
				t.Errorf("got  %v\nwant %v", b, a)
			}
		})
	}
}
