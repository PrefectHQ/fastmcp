package store_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

var (
	noon = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	one  = noon.Add(time.Hour)
)

func TestEntryMarshalsToPythonsDocument(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		entry store.Entry
		want  string
	}{
		{
			"every field",
			store.Entry{Collection: "c", Key: "k", Value: json.RawMessage(`{"a":1}`), CreatedAt: noon, ExpiresAt: one.Add(123456 * time.Microsecond)},
			`{"collection":"c","created_at":"2026-12-10T12:00:00.000000+00:00","expires_at":"2026-12-10T13:00:00.123456+00:00","key":"k","value":{"a":1},"version":1}`,
		},
		{
			"no expiry, collection, or key",
			store.Entry{Value: json.RawMessage(`{}`), CreatedAt: noon.In(time.FixedZone("EST", -5*3600))},
			`{"created_at":"2026-12-10T12:00:00.000000+00:00","value":{},"version":1}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(c.entry)
			if err != nil || string(got) != c.want {
				t.Errorf("got %s, %v\nwant %s", got, err, c.want)
			}
		})
	}
}

func TestEntryReadsPythonsDocuments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		doc  string
		want store.Entry
	}{
		{
			"with microseconds",
			`{"collection": "c", "created_at": "2026-12-10T12:00:00.000001+00:00", "expires_at": "2026-12-10T13:00:00+00:00", "key": "k", "value": {"a": 1}, "version": 1}`,
			store.Entry{Collection: "c", Key: "k", Value: json.RawMessage(`{"a": 1}`), CreatedAt: noon.Add(time.Microsecond), ExpiresAt: one},
		},
		{
			"value as a string",
			`{"value": "{\"a\": 1}", "version": 1}`,
			store.Entry{Value: json.RawMessage(`{"a": 1}`)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var got store.Entry
			err := json.Unmarshal([]byte(c.doc), &got)
			if err != nil || got.Collection != c.want.Collection || got.Key != c.want.Key || string(got.Value) != string(c.want.Value) ||
				!got.CreatedAt.Equal(c.want.CreatedAt) || !got.ExpiresAt.Equal(c.want.ExpiresAt) {
				t.Errorf("got %+v, %v\nwant %+v", got, err, c.want)
			}
		})
	}
}

func TestEntryRejectsMalformedDocuments(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"not JSON":             `{`,
		"an array":             `[1]`,
		"no value":             `{"version": 1}`,
		"an array value":       `{"value": [1]}`,
		"a string not object":  `{"value": "[1]"}`,
		"a bad created_at":     `{"value": {}, "created_at": "yesterday"}`,
		"a bad expires_at":     `{"value": {}, "expires_at": "2026-12-10"}`,
		"a value that is null": `{"value": null}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var e store.Entry
			if err := json.Unmarshal([]byte(doc), &e); err == nil {
				t.Errorf("read %s as %+v", doc, e)
			}
		})
	}
}

func TestEntryExpiresAtExpiresAt(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		entry   store.Entry
		at      time.Time
		expired bool
	}{
		{"before", store.Entry{ExpiresAt: one}, noon, false},
		{"at", store.Entry{ExpiresAt: one}, one, true},
		{"after", store.Entry{ExpiresAt: one}, one.Add(time.Second), true},
		{"never", store.Entry{}, one, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.entry.Expired(c.at); got != c.expired {
				t.Errorf("Expired = %v, want %v", got, c.expired)
			}
		})
	}
}

func TestNewEntryChecksItsArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
		ttl   time.Duration
		want  error
	}{
		{"an array", `[]`, store.NoExpiry, store.ErrInvalidValue},
		{"a zero ttl", `{}`, 0, store.ErrInvalidTTL},
		{"a negative ttl", `{}`, -1, store.ErrInvalidTTL},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := store.NewEntry(json.RawMessage(c.value), c.ttl); !errors.Is(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestNewEntryCompactsTheValueAndSetsItsTimes(t *testing.T) {
	t.Parallel()
	before := time.Now()
	e, err := store.NewEntry(json.RawMessage(" {\"a\": [1, 2]} "), time.Minute)
	if err != nil || string(e.Value) != `{"a":[1,2]}` || e.CreatedAt.Before(before) || e.ExpiresAt.Sub(e.CreatedAt) != time.Minute {
		t.Errorf("got %+v, %v", e, err)
	}
}

func TestNewEntryWithNoExpiryLeavesExpiresAtZero(t *testing.T) {
	t.Parallel()
	e, err := store.NewEntry(json.RawMessage(`{}`), store.NoExpiry)
	if err != nil || !e.ExpiresAt.IsZero() {
		t.Errorf("got %+v, %v", e, err)
	}
}
