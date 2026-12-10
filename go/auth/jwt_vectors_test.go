package auth_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// jwtVectors are tokens that Python FastMCP's JWTVerifier verified, written
// by interop/testdata/jwt_vectors.py, with Python's verdict on each.
type jwtVectors struct {
	Keys map[string]string          `json:"keys"`
	JWKS map[string]json.RawMessage `json:"jwks"`
	// JWKSRaw are key set bodies that are not JSON.
	JWKSRaw map[string]string `json:"jwks_raw"`
	Cases   []jwtVector       `json:"cases"`
}

type jwtVector struct {
	Name     string `json:"name"`
	Verifier struct {
		Algorithm      string    `json:"algorithm"`
		PublicKey      string    `json:"public_key"`
		JWKS           string    `json:"jwks"`
		Issuer         oneOrMany `json:"issuer"`
		Audience       oneOrMany `json:"audience"`
		RequiredScopes []string  `json:"required_scopes"`
	} `json:"verifier"`
	Token  string         `json:"token"`
	Expect *verifiedToken `json:"expect"`
}

// verifiedToken is the AccessToken Python returned, as JSON.
type verifiedToken struct {
	ClientID  string         `json:"client_id"`
	Scopes    []string       `json:"scopes"`
	ExpiresAt *int64         `json:"expires_at"`
	Subject   *string        `json:"subject"`
	Resource  *string        `json:"resource"`
	Claims    map[string]any `json:"claims"`
}

// oneOrMany reads Python's str | list[str] options.
type oneOrMany []string

func (o *oneOrMany) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*o = oneOrMany{one}
		return nil
	}
	return json.Unmarshal(data, (*[]string)(o))
}

func loadJWTVectors(t *testing.T) jwtVectors {
	t.Helper()
	data, err := os.ReadFile("testdata/jwt_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors jwtVectors
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

// serveJWKS serves a key set and returns its URL.
func serveJWKS(t *testing.T, body []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// asPython returns what Go verified in the shape Python's AccessToken has,
// so the two compare as JSON.
func asPython(t *testing.T, token *fastmcp.VerifiedToken) verifiedToken {
	t.Helper()
	out := verifiedToken{ClientID: token.ClientID, Scopes: token.Scopes, Claims: token.Claims}
	if !token.ExpiresAt.IsZero() {
		exp := token.ExpiresAt.Unix()
		out.ExpiresAt = &exp
	}
	// Python's subject is None when sub is missing or null, and may be "".
	if _, ok := token.Claims["sub"].(string); ok {
		out.Subject = &token.Subject
	}
	if token.Resource != "" {
		out.Resource = &token.Resource
	}
	return out
}

func asJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// goRefuses are tokens Python accepts that Go refuses on purpose.
var goRefuses = map[string]string{
	// Python writes the list with its repr, ['a'], which Go does not
	// reproduce; no issuer sends a client ID that is not a string.
	"client id list":   "the client ID is a list",
	"client id object": "the client ID is an object",
}

func TestJWTVerifierAgreesWithPython(t *testing.T) {
	t.Parallel()
	vectors := loadJWTVectors(t)
	for _, c := range vectors.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			opts := auth.JWTOptions{
				Algorithm:      c.Verifier.Algorithm,
				PublicKey:      vectors.Keys[c.Verifier.PublicKey],
				Issuer:         c.Verifier.Issuer,
				Audience:       c.Verifier.Audience,
				RequiredScopes: c.Verifier.RequiredScopes,
			}
			if c.Verifier.JWKS != "" {
				body := []byte(vectors.JWKS[c.Verifier.JWKS])
				if raw, ok := vectors.JWKSRaw[c.Verifier.JWKS]; ok {
					body = []byte(raw)
				}
				opts.JWKSURI = serveJWKS(t, body)
			}
			v, err := auth.NewJWTVerifier(opts)
			if c.Verifier.Algorithm == "Ed448" {
				// Go's standard library has no Ed448, so the verifier
				// refuses the configuration rather than every token.
				if err == nil {
					t.Fatal("Ed448 was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := v.VerifyToken(t.Context(), c.Token)
			if c.Expect == nil || goRefuses[c.Name] != "" {
				if !errors.Is(err, fastmcp.ErrInvalidToken) {
					t.Fatalf("got %+v, %v; Python refused the token", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Python accepted the token: %v", err)
			}
			if got.Token != c.Token {
				t.Errorf("Token = %q", got.Token)
			}
			if want, have := asJSON(t, c.Expect), asJSON(t, asPython(t, got)); !jsonEqual(want, have) {
				t.Errorf("got  %v\nwant %v", have, want)
			}
		})
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
