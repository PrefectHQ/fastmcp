package client

import (
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// eventPollFloor is the shortest wait between polls that drained the
// server's backlog, whatever the server asks, as Python FastMCP's
// min_poll_interval is by default.
const eventPollFloor = time.Second

type pollEventsParams struct {
	mcp.ParamsBase
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
	Cursor    string         `json:"cursor,omitempty"`
}

type pollEventsResult struct {
	mcp.ResultBase
	Events     []*Event `json:"events"`
	Cursor     string   `json:"cursor"`
	Truncated  bool     `json:"truncated"`
	HasMore    bool     `json:"hasMore"`
	NextPollMs int64    `json:"nextPollMs"`
}

// poll delivers the subscription's events with events/poll until the
// subscription ends, and returns the error it ends with, as Python
// FastMCP's poll delivery does. The reader sets the pace: a poll waits for
// the reader to take the last batch.
func (s *EventSubscription) poll() error {
	relisted := false
	for {
		s.mu.Lock()
		params := &pollEventsParams{Name: s.name, Arguments: s.args, Cursor: s.cursor}
		s.mu.Unlock()
		call := &rawCall{header: s.c.eventHeaders(s.name, s.args)}
		res, err := mcp.CallCustomMethod[*pollEventsParams, *pollEventsResult](withRawCall(s.ctx, call), s.c.session, "events/poll", params)
		var refusal *jsonrpc.Error
		if errors.As(err, &refusal) && refusal.Code == codeHeaderMismatch && !relisted {
			relisted = true
			if relistErr := s.relist(err); relistErr != nil {
				return relistErr
			}
			continue
		}
		if err != nil {
			// When the subscription's context has ended, finish drops
			// this error, and any other below.
			return err
		}
		relisted = false
		if !s.deliverBatch(res) {
			return nil
		}
		if res.HasMore {
			continue
		}
		if err := sleep(s.ctx, max(time.Duration(res.NextPollMs)*time.Millisecond, eventPollFloor)); err != nil {
			return err
		}
	}
}

// deliverBatch passes on the events of a poll that the subscription has
// not delivered, and reports whether the subscription is still open. As in
// Python FastMCP, the cursor moves to the batch's cursor with its last
// event, so a reader that stops partway resumes from the batch's start.
func (s *EventSubscription) deliverBatch(res *pollEventsResult) bool {
	s.mu.Lock()
	s.noteGap(res.Truncated)
	s.confirm()
	var fresh []*Event
	batch := map[string]bool{}
	for _, event := range res.Events {
		if !s.seen[event.ID] && !batch[event.ID] {
			batch[event.ID] = true
			fresh = append(fresh, event)
		}
	}
	if len(fresh) == 0 {
		s.cursor = res.Cursor
	}
	s.mu.Unlock()
	for i, event := range fresh {
		s.mu.Lock()
		before := s.cursor
		if i == len(fresh)-1 {
			s.cursor = res.Cursor
		}
		event.Cursor = s.cursor
		s.remember(event.ID)
		s.mu.Unlock()
		select {
		case s.events <- event:
		case <-s.ctx.Done():
			// The reader never gets this event, so resuming must not skip it.
			s.mu.Lock()
			s.cursor = before
			s.mu.Unlock()
			return false
		}
	}
	return true
}
