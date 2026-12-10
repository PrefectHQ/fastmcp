package auth

import (
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestTokenCacheKeepsEntriesForTheTTLOrUntilTheTokenExpires(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newTokenCache(time.Minute, 0)
		c.set("long", &fastmcp.VerifiedToken{ClientID: "a"})
		c.set("short", &fastmcp.VerifiedToken{ClientID: "b", ExpiresAt: time.Now().Add(10 * time.Second)})
		c.set("past", &fastmcp.VerifiedToken{ClientID: "c", ExpiresAt: time.Now().Add(-time.Second)})

		_, pastHit := c.get("past")
		time.Sleep(30 * time.Second)
		_, shortHit := c.get("short")
		_, longHit := c.get("long")
		time.Sleep(31 * time.Second)
		_, longLater := c.get("long")

		if pastHit || shortHit || !longHit || longLater {
			t.Fatalf("past %v, short %v, long %v then %v", pastHit, shortHit, longHit, longLater)
		}
	})
}

func TestTokenCacheEvictsTheOldestEntryWhenFull(t *testing.T) {
	t.Parallel()
	c := newTokenCache(time.Minute, 2)
	c.set("a", &fastmcp.VerifiedToken{})
	c.set("b", &fastmcp.VerifiedToken{})
	c.set("a", &fastmcp.VerifiedToken{ClientID: "again"})
	c.set("c", &fastmcp.VerifiedToken{})

	_, a := c.get("a")
	_, b := c.get("b")
	_, cc := c.get("c")

	if a || !b || !cc {
		t.Fatalf("a %v, b %v, c %v", a, b, cc)
	}
}

func TestTokenCacheSweepsExpiredEntriesBeforeEvicting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newTokenCache(time.Hour, 2)
		c.set("a", &fastmcp.VerifiedToken{})
		c.set("short", &fastmcp.VerifiedToken{ExpiresAt: time.Now().Add(time.Second)})
		time.Sleep(2 * time.Minute)
		c.set("b", &fastmcp.VerifiedToken{})
		c.set("c", &fastmcp.VerifiedToken{})

		_, a := c.get("a")

		if a || len(c.entries) != 2 {
			t.Fatalf("a %v, %d entries", a, len(c.entries))
		}
	})
}

func TestTokenCacheSweepsAFullCache(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newTokenCache(time.Hour, 2)
		c.set("a", &fastmcp.VerifiedToken{})
		c.set("short", &fastmcp.VerifiedToken{ExpiresAt: time.Now().Add(time.Second)})
		time.Sleep(2 * time.Second)
		c.set("b", &fastmcp.VerifiedToken{})

		_, a := c.get("a")

		if !a || len(c.entries) != 2 {
			t.Fatalf("a %v, %d entries", a, len(c.entries))
		}
	})
}

func TestTokenCacheReturnsCopies(t *testing.T) {
	t.Parallel()
	c := newTokenCache(time.Minute, 0)
	stored := &fastmcp.VerifiedToken{Scopes: []string{"read"}, Claims: map[string]any{"roles": []any{"a"}, "act": map[string]any{"sub": "x"}}}
	c.set("t", stored)
	stored.Scopes[0] = "changed"
	got, _ := c.get("t")
	roles, _ := got.Claims["roles"].([]any)
	roles[0] = "changed"
	act, _ := got.Claims["act"].(map[string]any)
	act["sub"] = "changed"

	again, _ := c.get("t")

	if b, _ := json.Marshal(again); string(b) != `{"Token":"","ClientID":"","Scopes":["read"],"ExpiresAt":"0001-01-01T00:00:00Z","Resource":"","Subject":"","Claims":{"act":{"sub":"x"},"roles":["a"]},"OriginalClientID":""}` {
		t.Fatalf("got %s", b)
	}
}

func TestADisabledTokenCacheCachesNothing(t *testing.T) {
	t.Parallel()
	c := newTokenCache(0, 10)
	c.set("t", &fastmcp.VerifiedToken{})

	if _, ok := c.get("t"); ok || c != nil {
		t.Fatal("cached")
	}
}
