package redis

import (
	"encoding/json"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

func TestEventCursor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cursor string
		start  string
		gap    bool
	}{
		{"0-0", "0-0", true},
		{"9-9", "9-9", true},
		{"10-1", "10-1", false},
		{"10-11", "10-11", false},
		{"10-12", "10-11", true},
		{"foreign", "0-0", true},
		{"18446744073709551616-0", "0-0", true},
		{"$", "0-0", true},
		{"-1-0", "0-0", true},
	} {
		t.Run(tc.cursor, func(t *testing.T) {
			t.Parallel()
			info := &goredis.XInfoStream{Length: 2, EntriesAdded: 3, FirstEntry: goredis.XMessage{ID: "10-1"}, LastGeneratedID: "10-11"}
			start, gap := readStart(info, tc.cursor, 10)
			if start != tc.start || gap != tc.gap {
				t.Fatal(start, gap)
			}
		})
	}
}

func TestOlderRedisReportsPossibleGapAtLimit(t *testing.T) {
	t.Parallel()
	info := &goredis.XInfoStream{Length: 1, FirstEntry: goredis.XMessage{ID: "10-1"}, LastGeneratedID: "10-1"}
	if _, gap := readStart(info, "0-0", 1); !gap {
		t.Fatal("missed possible trim")
	}
	if _, gap := readStart(info, "0-0", 2); gap {
		t.Fatal("reported impossible trim")
	}
}

func TestPythonEvent(t *testing.T) {
	t.Parallel()
	before := time.Now()
	msg := goredis.XMessage{ID: "12-3", Values: map[string]any{"event": `{"data":{"k":1},"event_id":null,"timestamp":null,"meta":null}`}}
	r, err := decodeEvent(msg)
	if err != nil || r.ID == "" || r.Timestamp.Before(before) || string(r.Data) != `{"k":1}` {
		t.Fatal(r, err)
	}
}

func TestEventMetadataPreservesLargeIdentifiers(t *testing.T) {
	t.Parallel()
	msg := goredis.XMessage{Values: map[string]any{"event": `{"data":{},"meta":{"build":9007199254740993}}`}}
	r, err := decodeEvent(msg)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(r.Meta)
	if err != nil || string(meta) != `{"build":9007199254740993}` {
		t.Fatal(string(meta), err)
	}
}

func TestUnreadableEvent(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"{", `{"data":{}} {}`, `{"data":{}} trailing`, `{"data":null}`, `{"data":[]}`, `{}`} {
		t.Run(v, func(t *testing.T) {
			t.Parallel()
			if _, err := decodeEvent(goredis.XMessage{Values: map[string]any{"event": v}}); err == nil {
				t.Fatal("accepted", v)
			}
		})
	}
}
