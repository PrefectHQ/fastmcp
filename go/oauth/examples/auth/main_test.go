package main

import (
	"slices"
	"testing"
)

func TestDiscovery(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"auth0_mcp", "authkit", "aws_oauth", "azure_oauth", "clerk_oauth", "discord_oauth", "github_oauth", "google_oauth", "huggingface_oauth", "keycloak_oauth", "oci_oauth", "propelauth_oauth", "scalekit_oauth", "workos_oauth"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := run(t.Context(), name)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, []string{"http://127.0.0.1:8000/mcp"}) {
				t.Fatalf("resources = %v", got)
			}
		})
	}
}

func TestMounted(t *testing.T) {
	t.Parallel()
	got, err := run(t.Context(), "mounted")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://127.0.0.1:8000/api/mcp/github/mcp", "http://127.0.0.1:8000/api/mcp/google/mcp"}
	if !slices.Equal(got, want) {
		t.Fatalf("resources = %v, want %v", got, want)
	}
}
