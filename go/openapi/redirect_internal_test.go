package openapi

import (
	"errors"
	"net/http"
	"testing"
)

func TestRedirectPolicyOnEquivalentOrigins(t *testing.T) {
	t.Parallel()
	custom := errors.New("client refused redirect")
	clientPolicy := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return custom }}
	for _, tc := range []struct {
		name, target string
		client       *http.Client
		want         error
	}{
		{"default", "https://api.example/pets", nil, http.ErrUseLastResponse},
		{"same scheme and host", "https://API.EXAMPLE/pets", &http.Client{}, nil},
		{"custom policy on same origin", "https://API.EXAMPLE/pets", clientPolicy, custom},
		{"default HTTPS port", "https://api.example:443/pets", clientPolicy, custom},
		{"different port", "https://api.example:444/pets", clientPolicy, http.ErrUseLastResponse},
		{"different scheme", "http://api.example/pets", clientPolicy, http.ErrUseLastResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example", nil)
			if err != nil {
				t.Fatal(err)
			}
			target, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, nil)
			if err != nil {
				t.Fatal(err)
			}
			c := newCaller(config{client: tc.client}, "https://api.example")
			if err = c.client.CheckRedirect(target, []*http.Request{source}); !errors.Is(err, tc.want) {
				t.Errorf("policy = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDefaultRedirectPolicyStopsAtTenthHop(t *testing.T) {
	t.Parallel()
	if err := defaultRedirectPolicy(make([]*http.Request, 10)); err == nil || err.Error() != "stopped after 10 redirects" {
		t.Errorf("tenth redirect error = %v", err)
	}
}
