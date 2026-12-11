package authtest_test

import (
	"net/http"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

func TestIdPAnswers404ForOtherPaths(t *testing.T) {
	t.Parallel()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, idp.URL+"/other", nil)
	if err != nil {
		t.Fatal(err)
	}

	// A client of its own, because httptest.Server.Close in a parallel
	// test closes the idle connections of http.DefaultTransport.
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound || idp.Requests(idp.URL+"/other") != 1 {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestIdPAcceptsClientCredentialsEitherWay(t *testing.T) {
	t.Parallel()
	for _, method := range []string{auth.ClientSecretBasic, auth.ClientSecretPost} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			idp := authtest.New()
			t.Cleanup(idp.Close)
			idp.RequireClient("mcp-server", "s3cret")
			idp.Activate("opaque-1", map[string]any{"active": true, "sub": "alice"})
			v, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
				IntrospectionURL: idp.IntrospectionURL(), ClientID: "mcp-server", ClientSecret: "s3cret", ClientAuthMethod: method,
			})
			if err != nil {
				t.Fatal(err)
			}

			got, err := v.VerifyToken(t.Context(), "opaque-1")

			if err != nil || got.Subject != "alice" {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
