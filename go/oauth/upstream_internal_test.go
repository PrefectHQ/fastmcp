package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// upstreamRequest is what a fake upstream token endpoint received.
type upstreamRequest struct {
	header http.Header
	form   url.Values
}

// fakeUpstream answers every request with status and body, and returns
// the requests it received.
func fakeUpstream(t *testing.T, status int, body string) (string, *[]upstreamRequest) {
	t.Helper()
	var requests []upstreamRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests = append(requests, upstreamRequest{header: r.Header.Clone(), form: r.PostForm})
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &requests
}

func testUpstreamClient(method, secret string) *upstreamClient {
	return &upstreamClient{
		clientID: "upstream-client", clientSecret: secret, method: method,
		http: http.DefaultClient,
		now:  func() time.Time { return time.Unix(1000, 0) },
	}
}

func TestUpstreamClientAuthenticatesAsConfigured(t *testing.T) {
	t.Parallel()
	cases := []struct {
		method, secret     string
		authorization      string
		formID, formSecret string
	}{
		// authlib sends the ID and secret unescaped, encoded as Latin-1.
		{authMethodBasic, "s:é%", "Basic dXBzdHJlYW0tY2xpZW50OnM66SU=", "", ""},
		{authMethodPost, "secret", "", "upstream-client", "secret"},
		{authMethodNone, "", "", "upstream-client", ""},
	}
	for _, c := range cases {
		t.Run(c.method, func(t *testing.T) {
			t.Parallel()
			target, requests := fakeUpstream(t, http.StatusOK, `{"access_token": "at"}`)
			client := testUpstreamClient(c.method, c.secret)
			if _, err := client.fetchToken(context.Background(), target, url.Values{"code": {"c"}, "scope": {""}}); err != nil {
				t.Fatal(err)
			}
			got := (*requests)[0]
			if got.header.Get("Authorization") != c.authorization || got.form.Get("client_id") != c.formID || got.form.Get("client_secret") != c.formSecret {
				t.Errorf("request = %v %v", got.header, got.form)
			}
			if got.header.Get("Accept") != "application/json" || got.form.Has("scope") || got.form.Get("grant_type") != "authorization_code" {
				t.Errorf("request = %v %v, want JSON, no empty scope, and the code grant", got.header, got.form)
			}
		})
	}
}

func TestUpstreamClientRefusesBasicCredentialsOutsideLatin1(t *testing.T) {
	t.Parallel()
	client := testUpstreamClient(authMethodBasic, "секрет")
	if _, err := client.fetchToken(context.Background(), "http://127.0.0.1:1/token", url.Values{}); err == nil {
		t.Error("fetchToken sent credentials Latin-1 cannot encode")
	}
}

func TestUpstreamClientReadsTokenResponses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    int
		body      string
		expiresAt any
	}{
		{"expires_in", 200, `{"access_token": "at", "expires_in": 60}`, int64(1060)},
		{"expires_in as a string", 200, `{"access_token": "at", "expires_in": "60"}`, int64(1060)},
		{"expires_in with a fraction", 200, `{"access_token": "at", "expires_in": 60.5}`, int64(1060)},
		{"expires_at", 200, `{"access_token": "at", "expires_at": 5000}`, int64(5000)},
		{"neither", 200, `{"access_token": "at"}`, nil},
		{"zero expires_in", 200, `{"access_token": "at", "expires_in": 0}`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target, _ := fakeUpstream(t, c.status, c.body)
			token, err := testUpstreamClient(authMethodNone, "").fetchToken(context.Background(), target, url.Values{})
			if err != nil {
				t.Fatal(err)
			}
			if token["expires_at"] != c.expiresAt {
				t.Errorf("expires_at = %#v, want %#v", token["expires_at"], c.expiresAt)
			}
		})
	}
}

func TestUpstreamClientReportsFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    int
		body      string
		errorCode string
	}{
		{"server error", 502, `{"error": "temporarily_unavailable"}`, ""},
		{"OAuth error", 400, `{"error": "invalid_grant", "error_description": "used"}`, "invalid_grant"},
		{"OAuth error with 200", 200, `{"error": "access_denied"}`, "access_denied"},
		{"client error without an OAuth error", 403, `{}`, ""},
		{"not JSON", 200, `<html>`, ""},
		{"no access token", 200, `{"token_type": "Bearer"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target, _ := fakeUpstream(t, c.status, c.body)
			_, err := testUpstreamClient(authMethodNone, "").fetchToken(context.Background(), target, url.Values{})
			var retrieveErr *oauth2.RetrieveError
			switch {
			case c.errorCode != "" && (!errors.As(err, &retrieveErr) || retrieveErr.ErrorCode != c.errorCode):
				t.Errorf("err = %v, want the provider's %s", err, c.errorCode)
			case c.errorCode == "" && !errors.Is(err, errUpstream):
				t.Errorf("err = %v, want errUpstream", err)
			}
		})
	}
}

func TestUpstreamClientReportsTransportFailures(t *testing.T) {
	t.Parallel()
	client := testUpstreamClient(authMethodNone, "")
	cases := []string{"http://127.0.0.1:0/token", "http://[::1/token"}
	for _, target := range cases {
		if _, err := client.fetchToken(context.Background(), target, url.Values{}); !errors.Is(err, errUpstream) {
			t.Errorf("fetchToken(%q) = %v, want errUpstream", target, err)
		}
	}
}

func TestUpstreamClientReportsAFailedRead(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "{")
	}))
	t.Cleanup(srv.Close)
	_, err := testUpstreamClient(authMethodNone, "").fetchToken(context.Background(), srv.URL, url.Values{})
	if !errors.Is(err, errUpstream) {
		t.Errorf("err = %v, want errUpstream", err)
	}
}

func TestUpstreamRefreshKeepsTheRefreshTokenThatWasNotRotated(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body, want string
	}{
		{"not rotated", `{"access_token": "at"}`, "old"},
		{"rotated", `{"access_token": "at", "refresh_token": "new"}`, "new"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target, requests := fakeUpstream(t, http.StatusOK, c.body)
			token, err := testUpstreamClient(authMethodNone, "").refreshToken(context.Background(), target, "old", url.Values{"scope": {"read"}})
			if err != nil {
				t.Fatal(err)
			}
			if token["refresh_token"] != c.want || (*requests)[0].form.Get("scope") != "read" || (*requests)[0].form.Get("refresh_token") != "old" {
				t.Errorf("token = %v, request = %v", token, (*requests)[0].form)
			}
		})
	}
}

func TestUpstreamRefreshReportsFailures(t *testing.T) {
	t.Parallel()
	target, _ := fakeUpstream(t, http.StatusBadRequest, `{"error": "invalid_grant"}`)
	if _, err := testUpstreamClient(authMethodNone, "").refreshToken(context.Background(), target, "", url.Values{}); upstreamErrorCode(err) != "invalid_grant" {
		t.Errorf("err = %v, want invalid_grant", err)
	}
}

func TestUpstreamRevokeAuthenticates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		secret, authorization, formID string
	}{
		{"secret", "Basic dXBzdHJlYW0tY2xpZW50OnNlY3JldA==", ""},
		{"", "", "upstream-client"},
	}
	for _, c := range cases {
		target, requests := fakeUpstream(t, http.StatusOK, "")
		if err := testUpstreamClient(authMethodBasic, c.secret).revoke(context.Background(), target, "tok"); err != nil {
			t.Fatal(err)
		}
		got := (*requests)[0]
		if got.header.Get("Authorization") != c.authorization || got.form.Get("client_id") != c.formID || got.form.Get("token") != "tok" {
			t.Errorf("revoke request = %v %v", got.header, got.form)
		}
	}
}

func TestIntFieldReadsNumbersAsPythonsIntDoes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value any
		want  int64
		ok    bool
	}{
		{"integer", json.Number("7"), 7, true},
		{"fraction", json.Number("7.9"), 7, true},
		{"not a number", json.Number("x"), 0, false},
		{"float", 7.9, 7, true},
		{"string", " 7 ", 7, true},
		{"bad string", "seven", 0, false},
		{"missing", nil, 0, false},
	}
	for _, c := range cases {
		got, ok := intField(map[string]any{"n": c.value}, "n")
		if got != c.want || ok != c.ok {
			t.Errorf("%s: intField = %d %v, want %d %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestParseScopesReadsWhatProvidersSend(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value any
		want  []string
	}{
		{"spaces", "read  write", []string{"read", "write"}},
		{"commas", "read,write", []string{"read", "write"}},
		{"JSON array", ` ["read", " write ", ""]`, []string{"read", "write"}},
		{"bad JSON array", "[read", []string{"[read"}},
		{"list", []any{"read", 7.0, " "}, []string{"read", "7"}},
		{"empty", "", []string{}},
		{"neither", 7.0, nil},
	}
	for _, c := range cases {
		got := parseScopes(c.value)
		if len(got) != len(c.want) || (c.want == nil) != (got == nil) {
			t.Errorf("%s: parseScopes = %#v, want %#v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: parseScopes = %#v, want %#v", c.name, got, c.want)
			}
		}
	}
}
