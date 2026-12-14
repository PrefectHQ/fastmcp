package redis

import (
	"context"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// SourcePosition returns the upstream position saved for source, or "".
func (l *EventLog) SourcePosition(ctx context.Context, source string) (string, error) {
	p, err := l.client.Get(ctx, l.name+":events-source:"+source).Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}
	return p, err
}

// SaveSourcePosition records the position from which any replica can resume.
func (l *EventLog) SaveSourcePosition(ctx context.Context, source, position string) error {
	return l.client.Set(ctx, l.name+":events-source:"+source, position, 0).Err()
}

// A lease may expire between GET and SET. Check and renew in one script
// so the previous holder cannot overwrite the next one's lease.
const holdSource = `
local current = redis.call("GET", KEYS[1])
if current and current ~= ARGV[1] then return 0 end
redis.call("SET", KEYS[1], ARGV[1], "PX", ARGV[2])
return 1`

// HoldSource takes or renews the lease for source for at least one millisecond.
// It returns false when a different holder has the lease.
func (l *EventLog) HoldSource(ctx context.Context, source, holder string, ttl time.Duration) (bool, error) {
	keys := []string{l.name + ":events-source-lease:" + source}
	return l.client.Eval(ctx, holdSource, keys, holder, max(ttl.Milliseconds(), 1)).Bool()
}
