package auth_test

import (
	"encoding/json"
	"os"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// multiSpec is a source of a MultiAuth in the vectors.
type multiSpec struct {
	ID  string `json:"id"`
	JWT *struct {
		PublicKey string    `json:"public_key"`
		JWKS      string    `json:"jwks"`
		Issuer    oneOrMany `json:"issuer"`
	} `json:"jwt"`
	Introspection string           `json:"introspection"`
	RemoteJWT     *json.RawMessage `json:"remote"`
	Multi         []multiSpec      `json:"multi"`
}

type multiVector struct {
	Name    string      `json:"name"`
	Sources []multiSpec `json:"sources"`
	Token   string      `json:"token"`
	Expect  struct {
		SourceIDs        []string `json:"source_ids"`
		ClientID         string   `json:"client_id"`
		OriginalClientID string   `json:"original_client_id"`
	} `json:"expect"`
}

// buildSource builds a source as the Python script builds it.
func buildSource(t *testing.T, spec multiSpec, keys map[string]string) fastmcp.AuthProvider {
	t.Helper()
	var (
		p   fastmcp.AuthProvider
		err error
	)
	switch {
	case spec.JWT != nil:
		p, err = auth.NewJWTVerifier(auth.JWTOptions{PublicKey: keys[spec.JWT.PublicKey], JWKSURI: spec.JWT.JWKS, Issuer: spec.JWT.Issuer})
	case spec.Introspection != "":
		p, err = auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{IntrospectionURL: spec.Introspection, ClientID: "c", ClientSecret: "s"})
	case spec.RemoteJWT != nil:
		var inner multiSpec
		if jsonErr := json.Unmarshal([]byte(`{"jwt":`+string(*spec.RemoteJWT)+`}`), &inner); jsonErr != nil {
			t.Fatal(jsonErr)
		}
		p, err = auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
			TokenVerifier:        buildSource(t, inner, keys),
			AuthorizationServers: []string{"https://auth.example.com"},
			BaseURL:              "https://api.example.com",
		})
	default:
		p = buildMulti(t, spec.Multi, keys)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func buildMulti(t *testing.T, specs []multiSpec, keys map[string]string) *auth.MultiAuth {
	t.Helper()
	var sources []auth.Source
	for _, spec := range specs {
		sources = append(sources, auth.Source{ID: spec.ID, Verifier: buildSource(t, spec, keys)})
	}
	m, err := auth.NewMultiAuth(auth.MultiAuthOptions{Verifiers: sources})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMultiAuthAgreesWithPython(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/jwt_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Keys  map[string]string `json:"keys"`
		Multi []multiVector     `json:"multi"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, c := range vectors.Multi {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			var ids []string
			for _, spec := range c.Sources {
				ids = append(ids, auth.SourceID(buildSource(t, spec, vectors.Keys)))
			}
			if c.Sources[0].ID != "" {
				ids = []string{c.Sources[0].ID}
			}
			if !jsonEqual(ids, c.Expect.SourceIDs) {
				t.Errorf("source IDs %v, want %v", ids, c.Expect.SourceIDs)
			}
			if c.Token == "" {
				return
			}
			got, err := buildMulti(t, c.Sources, vectors.Keys).VerifyToken(t.Context(), c.Token)
			if err != nil {
				t.Fatal(err)
			}
			if got.ClientID != c.Expect.ClientID || got.OriginalClientID != c.Expect.OriginalClientID {
				t.Errorf("got %q (%q), want %q (%q)", got.ClientID, got.OriginalClientID, c.Expect.ClientID, c.Expect.OriginalClientID)
			}
		})
	}
}
