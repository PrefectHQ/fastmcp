package redis_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/store/redis"
)

// These examples need a Redis server, so they compile but do not run.

func ExampleNew() {
	opts, err := goredis.ParseURL("redis://localhost:6379/0")
	if err != nil {
		log.Fatal(err)
	}
	client := goredis.NewClient(opts)
	defer func() { _ = client.Close() }()

	s := redis.New(client)
	_ = s.Put(context.Background(), "mcp-oauth-proxy-clients", "app", json.RawMessage(`{}`), store.NoExpiry)
}

func ExampleStore() {
	client := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = client.Close() }()
	s := redis.New(client)

	// Python FastMCP's RedisStore reads this from the key "codes::abc".
	_ = s.Put(context.Background(), "codes", "abc", json.RawMessage(`{"client_id": "app"}`), 5*time.Minute)
}

func ExampleStore_Get() {
	s := redis.New(goredis.NewClient(&goredis.Options{Addr: "localhost:6379"}))
	value, ok, err := s.Get(context.Background(), "codes", "abc")
	fmt.Println(string(value), ok, err)
}

func ExampleStore_Put() {
	s := redis.New(goredis.NewClient(&goredis.Options{Addr: "localhost:6379"}))
	err := s.Put(context.Background(), "codes", "abc", json.RawMessage(`{"client_id": "app"}`), 5*time.Minute)
	fmt.Println(err)
}

// Of several replicas that redeem the same code, one sees true.
func ExampleStore_Delete() {
	s := redis.New(goredis.NewClient(&goredis.Options{Addr: "localhost:6379"}))
	redeemed, err := s.Delete(context.Background(), "codes", "abc")
	fmt.Println(redeemed, err)
}
