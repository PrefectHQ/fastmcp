package redis_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/prefectlabs/fastmcp-go/events"
	"github.com/prefectlabs/fastmcp-go/store/redis"
)

func emit(t *testing.T, log events.Log, id string) {
	t.Helper()
	if err := log.Append(t.Context(), "deploy", events.Record{ID: id, Data: json.RawMessage(`{"n":1}`), Timestamp: time.Now().UTC(), Meta: map[string]any{"k": "v"}}); err != nil {
		t.Fatal(err)
	}
}

func page(t *testing.T, log events.Log, cursor string, count int) events.LogRead {
	t.Helper()
	got, err := log.Read(t.Context(), "deploy", cursor, count)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEventLog(t *testing.T) {
	t.Parallel()
	opts := redis.EventLogOptions{Name: rand.Text(), MaxEvents: 2}
	a, b := redis.NewEventLog(client(t), opts), redis.NewEventLog(client(t), opts)
	head, err := a.Head(t.Context(), "deploy")
	if err != nil || head != "0-0" {
		t.Fatalf("head = %q, %v", head, err)
	}
	if p := page(t, b, "1-1", 1); !p.Truncated || p.Cursor != head || len(p.Entries) != 0 {
		t.Fatal(p)
	}
	emit(t, a, "1")
	emit(t, a, "2")
	first := page(t, b, head, 1)
	if first.Truncated || !first.More || first.Start != head || len(first.Entries) != 1 || first.Entries[0].Record.ID != "1" || first.Cursor != first.Entries[0].Cursor {
		t.Fatal(first)
	}
	last, err := b.Head(t.Context(), "deploy")
	if err != nil {
		t.Fatal(err)
	}
	second := page(t, b, first.Cursor, 1)
	if second.Truncated || second.More || second.Cursor != last || len(second.Entries) != 1 || second.Entries[0].Record.ID != "2" {
		t.Fatal(second)
	}
	if p := page(t, b, "18446744073709551614-0", 1); !p.Truncated || p.Cursor != last || p.Start != last {
		t.Fatal(p)
	}
	emit(t, a, "3")
	if p := page(t, b, head, 10); !p.Truncated || len(p.Entries) != 2 || p.Entries[0].Record.ID != "2" {
		t.Fatal(p)
	}
	if p := page(t, b, "foreign", 1); !p.Truncated || p.Start != head || !p.More {
		t.Fatal(p)
	}
}

func TestEventSources(t *testing.T) {
	t.Parallel()
	c := client(t)
	opts := redis.EventLogOptions{Name: rand.Text()}
	a, b := redis.NewEventLog(c, opts), redis.NewEventLog(client(t), opts)
	ctx := t.Context()
	if p, err := a.SourcePosition(ctx, "s"); err != nil || p != "" {
		t.Fatal(p, err)
	}
	if err := a.SaveSourcePosition(ctx, "s", "next"); err != nil {
		t.Fatal(err)
	}
	if p, err := b.SourcePosition(ctx, "s"); err != nil || p != "next" {
		t.Fatal(p, err)
	}
	if ok, err := a.HoldSource(ctx, "s", "a", time.Minute); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := b.HoldSource(ctx, "s", "b", time.Minute); err != nil || ok {
		t.Fatal(ok, err)
	}
	if ok, err := a.HoldSource(ctx, "s", "a", time.Hour); err != nil || !ok {
		t.Fatal(ok, err)
	}
	key := opts.Name + ":events-source-lease:s"
	if ttl, err := c.TTL(ctx, key).Result(); err != nil || ttl < 30*time.Minute {
		t.Fatal(ttl, err)
	}
	if err := c.Expire(ctx, key, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.HoldSource(ctx, "s", "b", 0); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

func TestEventWait(t *testing.T) {
	t.Parallel()
	log := redis.NewEventLog(client(t), redis.EventLogOptions{Name: rand.Text()})
	emit(t, log, "1")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := log.Wait(ctx, "deploy", "foreign"); err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithTimeout(ctx, 250*time.Millisecond)
	defer stop()
	if err := log.Wait(deadline, "deploy", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestMalformedRecord(t *testing.T) {
	t.Parallel()
	c := client(t)
	opts := redis.EventLogOptions{Name: rand.Text()}
	log := redis.NewEventLog(c, opts)
	if err := c.XAdd(t.Context(), &goredis.XAddArgs{Stream: opts.Name + ":events:deploy", Values: map[string]any{"event": "{"}}).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Read(t.Context(), "deploy", "0-0", 1); err == nil {
		t.Fatal("accepted corrupt event")
	}
}

// A pipe lets a test cancel a wait after Redis has received XREAD or
// interrupt a read between XREAD and XINFO without racing a real server.
func eventPipe(t *testing.T) (*redis.EventLog, func(string, string)) {
	t.Helper()
	peer, conn := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	c := goredis.NewClient(&goredis.Options{
		Dialer:   func(context.Context, string, string) (net.Conn, error) { return conn, nil },
		Protocol: 2, DisableIdentity: true, MaxRetries: -1,
	})
	t.Cleanup(func() { _ = c.Close() })
	if err := peer.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(peer)
	exchange := func(last, reply string) {
		t.Helper()
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == last+"\r\n" {
				break
			}
		}
		if reply != "" {
			if _, err := io.WriteString(peer, reply+"\r\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	return redis.NewEventLog(c, redis.EventLogOptions{}), exchange
}

func TestEventWaitCanceled(t *testing.T) {
	t.Parallel()
	log, exchange := eventPipe(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- log.Wait(ctx, "deploy", "0-0") }()
	exchange("2", "-ERR unknown command 'hello'")
	exchange("0-0", "")
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not return after cancellation")
	}
}

func TestEventReadNeedsTrimHistory(t *testing.T) {
	t.Parallel()
	log, exchange := eventPipe(t)
	done := make(chan error, 1)
	go func() {
		_, err := log.Read(t.Context(), "deploy", "0-0", 1)
		done <- err
	}()
	exchange("2", "-ERR unknown command 'hello'")
	exchange("0-0", "*-1")
	exchange("fastmcp-events:events:deploy", "-ERR trim history unavailable")
	select {
	case err := <-done:
		if !goredis.HasErrorPrefix(err, "trim history unavailable") {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not return after XINFO failed")
	}
}

func TestEventErrors(t *testing.T) {
	t.Parallel()
	c := goredis.NewClient(&goredis.Options{})
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	log := redis.NewEventLog(c, redis.EventLogOptions{})
	ctx := t.Context()
	if _, err := log.Head(ctx, "deploy"); err == nil {
		t.Fatal("read head from closed client")
	}
	if _, err := log.Read(ctx, "deploy", "0-0", 1); err == nil {
		t.Fatal("read from closed client")
	}
	if err := log.Append(ctx, "deploy", events.Record{Data: json.RawMessage("{")}); err == nil {
		t.Fatal("accepted invalid event")
	}
}

func TestNegativeRetention(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("accepted negative retention")
		}
	}()
	redis.NewEventLog(nil, redis.EventLogOptions{MaxEvents: -1})
}
