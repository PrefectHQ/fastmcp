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

// Of several replicas that receive the same assertion, one records its ID.
func ExampleStore_PutIfAbsent() {
	s := redis.New(goredis.NewClient(&goredis.Options{Addr: "localhost:6379"}))
	recorded, err := s.PutIfAbsent(context.Background(), "jtis", "j1", json.RawMessage(`{}`), 5*time.Minute)
	fmt.Println(recorded, err)
}

func ExampleStore_PutIfPresent() {
	s := redis.New(goredis.NewClient(&goredis.Options{Addr: "localhost:6379"}))
	replaced, err := s.PutIfPresent(context.Background(), "sessions", "a", json.RawMessage(`{"count":1}`), time.Hour)
	fmt.Println(replaced, err)
}
