package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestBundledSkill(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	skill, err := c.ReadSkill(t.Context(), "skill://code-review/SKILL.md")
	if err != nil || skill.Name() != "code-review" {
		t.Fatalf("got %v, %v", skill, err)
	}
}

func TestProjectSkills(t *testing.T) {
	t.Parallel()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"alice-token": {ClientID: "demo", Subject: "alice"},
		"bob-token":   {ClientID: "demo", Subject: "bob", Scopes: []string{"releases:write"}},
	}}
	web := httptest.NewServer(newServer().Handler(fastmcp.Auth(verifier)))
	t.Cleanup(web.Close)
	for _, tc := range []struct {
		user, guide string
		count       int
	}{
		{"alice", "on-call engineer", 3},
		{"bob", "docs maintainer", 4},
	} {
		t.Run(tc.user, func(t *testing.T) {
			t.Parallel()
			c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHeader("Authorization", "Bearer "+tc.user+"-token")))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			entries, err := c.ListSkills(t.Context())
			if err != nil || len(entries) != tc.count {
				t.Fatalf("got %v, %v", entries, err)
			}
			skill, err := c.ReadSkill(t.Context(), "skill://issue-triage/SKILL.md")
			if err != nil {
				t.Fatal(err)
			}
			guide, ok := skill.File("routing.md")
			if !ok || !strings.Contains(string(guide), tc.guide) {
				t.Fatalf("got %q", guide)
			}
		})
	}
}
