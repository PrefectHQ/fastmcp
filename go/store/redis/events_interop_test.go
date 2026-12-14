//go:build interop

package redis_test

import (
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store/redis"
)

func TestPythonEventLog(t *testing.T) {
	t.Parallel()
	opts := redis.EventLogOptions{Name: rand.Text()}
	log := redis.NewEventLog(client(t), opts)
	emit(t, log, "go")
	ctx := t.Context()
	cursor, err := log.Head(ctx, "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if err := log.SaveSourcePosition(ctx, "builds", "42"); err != nil {
		t.Fatal(err)
	}
	if held, holdErr := log.HoldSource(ctx, "builds", "go", 5*time.Minute); holdErr != nil || !held {
		t.Fatal(held, holdErr)
	}
	var last string
	runScript(t, "../../interop/testdata/events_redis_python.py", "exchange", map[string]any{"redis_url": redisURL, "name": opts.Name, "cursor": cursor}, &last)
	p := page(t, log, cursor, 10)
	if p.Truncated || p.Cursor != last || len(p.Entries) != 1 {
		t.Fatal(p)
	}
	r := p.Entries[0].Record
	if r.ID != "python" || !sameJSON(r.Data, `{"n":2}`) || r.Meta["k"] != "v" || r.Meta["build"] != json.Number("9007199254740993") || !r.Timestamp.Equal(time.Date(2026, 12, 11, 3, 59, 34, 123456000, time.UTC)) {
		t.Fatal(r)
	}
	if pos, positionErr := log.SourcePosition(ctx, "builds"); positionErr != nil || pos != "43" {
		t.Fatal(pos, positionErr)
	}
}
