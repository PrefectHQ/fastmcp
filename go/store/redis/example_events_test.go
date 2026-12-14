package redis_test

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/events"
	"github.com/prefectlabs/fastmcp-go/store/redis"
)

func ExampleNewEventLog() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()

	shared := redis.NewEventLog(c, redis.EventLogOptions{})
	x := events.New(events.WithLog(shared))
	fmt.Println(x.Identifier())
	// Output: io.modelcontextprotocol/events
}

func ExampleEventLogOptions() {
	opts := redis.EventLogOptions{Name: "deployments", MaxEvents: 500}
	fmt.Println(opts.Name, opts.MaxEvents)
	// Output: deployments 500
}

func ExampleEventLog() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	var log events.Log = redis.NewEventLog(c, redis.EventLogOptions{})
	fmt.Printf("%T\n", log)
	// Output: *redis.EventLog
}

// These examples need a Redis server.
func ExampleEventLog_Head() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	cursor, err := log.Head(context.Background(), "deploy")
	fmt.Println(cursor, err)
}

func ExampleEventLog_Append() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	err := log.Append(context.Background(), "deploy", events.Record{ID: "42", Timestamp: time.Now(), Data: json.RawMessage(`{"service":"api"}`)})
	fmt.Println(err)
}

func ExampleEventLog_Read() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	page, err := log.Read(context.Background(), "deploy", "0-0", 10)
	fmt.Println(page.Cursor, page.More, page.Truncated, err)
}

func ExampleEventLog_Wait() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	fmt.Println(log.Wait(ctx, "deploy", ""))
}

func ExampleEventLog_SourcePosition() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	fmt.Println(log.SourcePosition(context.Background(), "builds"))
}

func ExampleEventLog_SaveSourcePosition() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	fmt.Println(log.SaveSourcePosition(context.Background(), "builds", "42"))
}

func ExampleEventLog_HoldSource() {
	c := goredis.NewClient(&goredis.Options{Addr: "localhost:6379"})
	defer func() { _ = c.Close() }()
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	fmt.Println(log.HoldSource(context.Background(), "builds", "replica-a", time.Minute))
}
