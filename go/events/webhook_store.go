package events

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// collection is where webhook delivery keeps its records, under the keys
// Python FastMCP uses: sub-<id>, progress-<id>, index-<event>,
// client-<digest>, verified-<digest>, verifying-<digest>, and
// sending-<id>.
const collection = "fastmcp-events-webhooks"

const (
	// indexAttempts is how many times a subscription is added to an index
	// that racing writers keep dropping it from.
	indexAttempts = 5
	// indexJitter spreads the re-checks of racing index writers apart.
	indexJitter = 10 * time.Millisecond
)

// A subscriptionRecord is what a client asked for, written only by
// events/subscribe: Python FastMCP's _Subscription.
type subscriptionRecord struct {
	ID        string `json:"id"`
	Principal string `json:"principal"`
	// Identity is the subscriber's access token as of its latest
	// subscribe, without the bearer token: readers see it during
	// delivery.
	Identity      identity        `json:"identity"`
	URL           string          `json:"url"`
	Name          string          `json:"name"`
	Arguments     json.RawMessage `json:"arguments"`
	Secret        string          `json:"secret"`
	RefreshBefore time.Time       `json:"refresh_before"`
}

// An identity is an access token as Python's AccessToken.model_dump
// writes it, without the token.
type identity struct {
	ClientID         string         `json:"client_id"`
	Scopes           []string       `json:"scopes"`
	ExpiresAt        *int64         `json:"expires_at"`
	Resource         *string        `json:"resource"`
	Subject          *string        `json:"subject"`
	Claims           map[string]any `json:"claims"`
	OriginalClientID *string        `json:"original_client_id"`
}

func identityOf(t *fastmcp.VerifiedToken) identity {
	id := identity{ClientID: t.ClientID, Scopes: t.Scopes, Claims: t.Claims}
	if id.Scopes == nil {
		id.Scopes = []string{}
	}
	// Python's AccessToken requires a claims object.
	if id.Claims == nil {
		id.Claims = map[string]any{}
	}
	if !t.ExpiresAt.IsZero() {
		at := t.ExpiresAt.Unix()
		id.ExpiresAt = &at
	}
	id.Resource = nonEmpty(t.Resource)
	id.Subject = nonEmpty(t.Subject)
	id.OriginalClientID = nonEmpty(t.OriginalClientID)
	return id
}

func (id identity) token() *fastmcp.VerifiedToken {
	t := &fastmcp.VerifiedToken{ClientID: id.ClientID, Scopes: id.Scopes, Claims: id.Claims}
	if id.ExpiresAt != nil {
		t.ExpiresAt = time.Unix(*id.ExpiresAt, 0)
	}
	t.Resource = deref(id.Resource)
	t.Subject = deref(id.Subject)
	t.OriginalClientID = deref(id.OriginalClientID)
	return t
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// A progressRecord is how far delivery got, written by the sender:
// Python FastMCP's _Progress.
type progressRecord struct {
	Cursor         string     `json:"cursor,omitempty"`
	MaxAgeMs       *int64     `json:"max_age_ms,omitempty"`
	LastDeliveryAt *time.Time `json:"last_delivery_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	FailedSince    *time.Time `json:"failed_since,omitempty"`
	Attempts       int        `json:"attempts"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
	// Failing is the event that FailedSince and Attempts count, so
	// replaying an earlier event of its batch does not restart its retry
	// window.
	Failing string `json:"failing,omitempty"`
	// Truncated reports a gap met since the last refresh, which reports
	// it to the client.
	Truncated bool `json:"truncated"`
}

func (p *progressRecord) clearFailure() {
	p.Failing = ""
	p.FailedSince = nil
	p.Attempts = 0
	p.NextAttemptAt = nil
}

// now returns the current time as the store keeps it: in UTC, to the
// microsecond, which is what Python's datetime holds.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// timestamp returns t as Python's datetime.timestamp() does.
func timestamp(t time.Time) float64 { return float64(t.UnixMicro()) / 1e6 }

// get decodes the record under key into v, and reports whether there was
// one.
func (w *Webhooks) get(ctx context.Context, key string, v any) (bool, error) {
	raw, ok, err := w.store.Get(ctx, collection, key)
	if err != nil || !ok {
		return false, err
	}
	return true, json.Unmarshal(raw, v)
}

func (w *Webhooks) put(ctx context.Context, key string, v any, ttl time.Duration) error {
	return w.store.Put(ctx, collection, key, mustJSON(v), ttl)
}

func (w *Webhooks) remove(ctx context.Context, key string) error {
	_, err := w.store.Delete(ctx, collection, key)
	return err
}

// subscriptionKey and progressKey name a subscription's records.
func subscriptionKey(id string) string { return "sub-" + id }

func progressKey(id string) string { return "progress-" + id }

func eventIndex(name string) string { return "index-" + name }

func clientIndex(principal string) string { return "client-" + digest(principal)[:32] }

func (w *Webhooks) loadSubscription(ctx context.Context, id string) (*subscriptionRecord, error) {
	var sub subscriptionRecord
	ok, err := w.get(ctx, subscriptionKey(id), &sub)
	if !ok {
		return nil, err
	}
	return &sub, err
}

func (w *Webhooks) loadProgress(ctx context.Context, id string) (*progressRecord, error) {
	var p progressRecord
	ok, err := w.get(ctx, progressKey(id), &p)
	if !ok {
		return nil, err
	}
	return &p, err
}

// saveProgress keeps progress for the longest lease rather than this
// one: a refresh can extend the lease while a sender holding the old one
// is still saving. Progress that outlives its subscription is never read.
func (w *Webhooks) saveProgress(ctx context.Context, id string, p *progressRecord) error {
	return w.put(ctx, progressKey(id), p, w.maxTTL)
}

// keepProgress makes a refreshed subscription's progress last as long as
// its lease, and reports whether it recorded a gap, which it clears to
// report to the client once. The sender owns the progress and may have
// moved it on since the refresh read it, so it is read again and written
// back as it is. A record that is gone is not recreated: the
// subscription was removed meanwhile.
func (w *Webhooks) keepProgress(ctx context.Context, id string) (bool, error) {
	p, err := w.loadProgress(ctx, id)
	if p == nil {
		return false, err
	}
	truncated := p.Truncated
	p.Truncated = false
	return truncated, w.saveProgress(ctx, id, p)
}

// index returns the live subscription IDs under key, with when each
// lapses. The store cannot list keys, so each event type and each client
// keeps an index.
func (w *Webhooks) index(ctx context.Context, key string) (map[string]float64, error) {
	var stored map[string]float64
	if _, err := w.get(ctx, key, &stored); err != nil {
		return nil, err
	}
	live := map[string]float64{}
	cutoff := timestamp(now())
	for id, until := range stored {
		if until > cutoff {
			live[id] = until
		}
	}
	return live, nil
}

// addToIndex adds id to the index under key until the time until. The
// store has no compare-and-swap, so a subscribe or unsubscribe racing
// this one can write the index back without the entry, and the
// subscription would go unsent until its next refresh, by which time its
// events may have left retention. So it checks again after waiting
// longer than the racing write takes, and adds the entry back if it is
// gone.
func (w *Webhooks) addToIndex(ctx context.Context, x *Extension, key, id string, until float64) error {
	for range indexAttempts {
		started := time.Now()
		entries, err := w.index(ctx, key)
		if err != nil {
			return err
		}
		entries[id] = until
		if err = w.put(ctx, key, entries, w.maxTTL); err != nil {
			return err
		}
		took := time.Since(started)
		if !sleep(ctx, 2*took+rand.N(indexJitter)) { //nolint:gosec // G404: jitter needs no cryptographic randomness
			return ctx.Err()
		}
		entries, err = w.index(ctx, key)
		if err != nil {
			return err
		}
		if _, ok := entries[id]; ok {
			return nil
		}
	}
	x.logger.Warn("events: could not add a webhook subscription to an index", "subscription", id, "index", key)
	return nil
}

func (w *Webhooks) removeFromIndex(ctx context.Context, key, id string) error {
	entries, err := w.index(ctx, key)
	if err != nil {
		return err
	}
	if _, ok := entries[id]; !ok {
		return nil
	}
	delete(entries, id)
	return w.put(ctx, key, entries, w.maxTTL)
}

// forget removes a subscription, its progress, and its index entries.
// The client index is left alone when principal is empty: an expired
// subscription's entry lapses by itself.
func (w *Webhooks) forget(ctx context.Context, name, id, principal string) error {
	keys := []string{eventIndex(name)}
	if principal != "" {
		keys = append(keys, clientIndex(principal))
	}
	err := w.remove(ctx, subscriptionKey(id))
	if err == nil {
		err = w.remove(ctx, progressKey(id))
	}
	for _, key := range keys {
		if err == nil {
			err = w.removeFromIndex(ctx, key, id)
		}
	}
	return err
}

// claim takes the subscription's sending turn unless another sender
// holds it. The store has no compare-and-swap, so two senders racing for
// the same turn can both win; their deliveries carry the same webhook-id
// and the receiver drops the copy. Reading the claim back after writing
// it makes that window small.
func (w *Webhooks) claim(ctx context.Context, id string) (bool, error) {
	if held, err := w.heldBy(ctx, id); err != nil || held != "" && held != w.senderID {
		return false, err
	}
	if err := w.hold(ctx, id); err != nil {
		return false, err
	}
	held, err := w.heldBy(ctx, id)
	return held == w.senderID, err
}

type claimRecord struct {
	By string `json:"by"`
}

func (w *Webhooks) heldBy(ctx context.Context, id string) (string, error) {
	var c claimRecord
	_, err := w.get(ctx, "sending-"+id, &c)
	return c.By, err
}

// hold keeps the sending turn for longer than one POST and its retry
// wait, so a sender that dies mid-pass hands the subscription on within
// seconds.
func (w *Webhooks) hold(ctx context.Context, id string) error {
	return w.put(ctx, "sending-"+id, claimRecord{By: w.senderID}, 3*w.timeout+w.interval)
}

func (w *Webhooks) release(ctx context.Context, id string) error {
	held, err := w.heldBy(ctx, id)
	if err != nil || held != w.senderID {
		return err
	}
	return w.remove(ctx, "sending-"+id)
}
