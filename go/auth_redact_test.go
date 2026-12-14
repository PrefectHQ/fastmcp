package fastmcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestPrintingNestedClaimsRedactsCredentialsOnlyInTheOutput(t *testing.T) {
	t.Parallel()
	claims := map[string]any{
		"refresh_token": "s3cret-refresh", "name": "Alice", "count": json.Number("42"), "active": true,
	}
	items := []any{"prefix " + secretToken, claims}
	token := fastmcp.VerifiedToken{Token: secretToken, Claims: map[string]any{"items": items}}
	snapshot := fastmcp.RequestSnapshot{AccessToken: &token}

	for name, got := range map[string]string{
		"token": token.String(), "snapshot": fmt.Sprintf("%#v", snapshot),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(got, "s3cret") || !strings.Contains(got, "Alice") || !strings.Contains(got, "42") || !strings.Contains(got, "active:true") {
				t.Fatalf("unexpected output %s", got)
			}
			if claims["refresh_token"] != "s3cret-refresh" || items[0] != "prefix "+secretToken {
				t.Fatal("printing modified the original claims")
			}
		})
	}
}

func TestPrintingClaimsWithoutABearerTokenKeepsOrdinaryValues(t *testing.T) {
	t.Parallel()
	token := fastmcp.VerifiedToken{Claims: map[string]any{"name": "Alice", "custom": []string{"s3cret-custom"}}}

	got := token.String()

	if !strings.Contains(got, "Alice") || strings.Contains(got, "s3cret") {
		t.Fatalf("unexpected output %s", got)
	}
}

func TestPrintingCyclicClaimsStopsAtTheLimit(t *testing.T) {
	t.Parallel()
	items := make([]any, 2)
	items[0], items[1] = items, items
	token := fastmcp.VerifiedToken{Claims: map[string]any{"items": items}}

	got := token.String()

	if !strings.Contains(got, "items:[") || !strings.Contains(got, "[<redacted>") {
		t.Fatalf("unexpected output %s", got)
	}
}

func TestPrintingCyclicClaimObjectsStopsAtTheLimit(t *testing.T) {
	t.Parallel()
	claims := map[string]any{}
	claims["nested"] = claims
	token := fastmcp.VerifiedToken{Claims: claims}

	got := token.String()

	if !strings.Contains(got, "nested:<redacted>") {
		t.Fatalf("unexpected output %s", got)
	}
}

func TestPrintingClaimsRedactsBearerTokensInNamesAndNumbers(t *testing.T) {
	t.Parallel()
	for name, claims := range map[string]map[string]any{
		"key":    {"prefix " + secretToken: "s3cret-value"},
		"number": {"n": json.Number(secretToken)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := fastmcp.VerifiedToken{Token: secretToken, Claims: claims}

			got := token.String()

			if strings.Contains(got, "s3cret") {
				t.Fatalf("unexpected output %s", got)
			}
		})
	}
}

func TestPrintingStoredSnapshotRedactsScalarClaimsContainingTheBearerToken(t *testing.T) {
	t.Parallel()
	for bearer, value := range map[string]any{
		"65291": json.Number("65291"),
		"true":  true,
	} {
		t.Run(bearer, func(t *testing.T) {
			t.Parallel()
			original := fastmcp.RequestSnapshot{AccessToken: &fastmcp.VerifiedToken{
				Token: bearer, Claims: map[string]any{"copy": value, "count": json.Number("42")},
			}}
			data, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			var stored fastmcp.RequestSnapshot
			if err := json.Unmarshal(data, &stored); err != nil {
				t.Fatal(err)
			}

			got := stored.String()

			if strings.Contains(got, bearer) || !strings.Contains(got, "copy:<redacted>") || !strings.Contains(got, "count:42") {
				t.Fatalf("unexpected output %s", got)
			}
		})
	}
}
