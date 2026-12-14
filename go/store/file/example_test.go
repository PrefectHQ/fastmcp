package file_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/file"
)

func ExampleStore() {
	dir, _ := os.MkdirTemp("", "fastmcp-store")
	s, err := file.New(dir)
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = s.Close(); _ = os.RemoveAll(dir) }()

	ctx := context.Background()
	_ = s.Put(ctx, "mcp-oauth-proxy-clients", "https://claude.ai/oauth/claude-code-client-metadata", json.RawMessage(`{}`), store.NoExpiry)

	// The same names Python FastMCP's file store gives this collection and key.
	matches, _ := filepath.Glob(filepath.Join(dir, "*", "*.json"))
	rel, _ := filepath.Rel(dir, matches[0])
	fmt.Println(filepath.ToSlash(rel))
	// Output: S_mcp_oauth_proxy_clients-4db71f6a/S_https_claude_ai_oauth_claude_code_client_metadata-569ea71e.json
}

func ExampleNew() {
	dir, _ := os.MkdirTemp("", "fastmcp-store")
	defer func() { _ = os.RemoveAll(dir) }()

	s, err := file.New(filepath.Join(dir, "oauth-proxy"))
	fmt.Println(err)
	_ = s.Close()
	// Output: <nil>
}

// tempStore returns a store in a new temporary directory, and a function
// that closes it and removes the directory.
func tempStore() (*file.Store, func()) {
	dir, _ := os.MkdirTemp("", "fastmcp-store")
	s, _ := file.New(dir)
	return s, func() { _ = s.Close(); _ = os.RemoveAll(dir) }
}

func ExampleStore_Close() {
	s, cleanup := tempStore()
	defer cleanup()
	fmt.Println(s.Close())
	// Output: <nil>
}

func ExampleStore_Get() {
	s, cleanup := tempStore()
	defer cleanup()
	ctx := context.Background()
	_ = s.Put(ctx, "tokens", "t1", json.RawMessage(`{"scope": "read"}`), time.Hour)

	value, ok, err := s.Get(ctx, "tokens", "t1")
	fmt.Println(string(value), ok, err)
	// Output: {"scope":"read"} true <nil>
}

func ExampleStore_Put() {
	s, cleanup := tempStore()
	defer cleanup()
	err := s.Put(context.Background(), "tokens", "t1", json.RawMessage(`{"scope": "read"}`), time.Hour)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleStore_Delete() {
	s, cleanup := tempStore()
	defer cleanup()
	ctx := context.Background()
	_ = s.Put(ctx, "codes", "abc", json.RawMessage(`{}`), time.Minute)

	first, _ := s.Delete(ctx, "codes", "abc")
	second, _ := s.Delete(ctx, "codes", "abc")
	fmt.Println(first, second)
	// Output: true false
}

func ExampleStore_PutIfAbsent() {
	s, cleanup := tempStore()
	defer cleanup()
	ctx := context.Background()
	first, _ := s.PutIfAbsent(ctx, "jtis", "j1", json.RawMessage(`{}`), time.Minute)
	second, _ := s.PutIfAbsent(ctx, "jtis", "j1", json.RawMessage(`{}`), time.Minute)
	fmt.Println(first, second)
	// Output: true false
}

func ExampleStore_PutIfPresent() {
	ctx := context.Background()
	s, cleanup := tempStore()
	defer cleanup()
	_ = s.Put(ctx, "sessions", "a", json.RawMessage(`{}`), time.Hour)
	replaced, _ := s.PutIfPresent(ctx, "sessions", "a", json.RawMessage(`{"count":1}`), time.Hour)
	fmt.Println(replaced)
	// Output: true
}

// Cull belongs on a schedule, because expired files otherwise stay on disk
// until something reads them.
func ExampleStore_Cull() {
	s, cleanup := tempStore()
	defer cleanup()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	go func() {
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			if err := s.Cull(ctx); err != nil {
				log.Print(err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}
