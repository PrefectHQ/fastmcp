package events

import (
	"context"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

const (
	// eventsPerPass caps what one pass delivers to one subscription, so
	// one busy subscription cannot hold a pass open forever.
	eventsPerPass = 100
	// maxRetryBackoff caps the wait between retries of one event.
	maxRetryBackoff = 2 * time.Minute
	// sendersTotal is how many subscriptions this process sends to at
	// once.
	sendersTotal = 64
	// sendersPerPrincipal is how many of one principal's subscriptions
	// this process sends to at once, so that one client's slow receivers
	// take at most this many of the senders, and the others keep
	// delivering.
	sendersPerPrincipal = 4
)

// deliver runs one pass over every live subscription, sending what each
// is owed, and returns once the pass is done. Readers run without the
// request ctx may carry, so a caller's identity and headers never stand
// in for the subscriber's; ctx still cancels the pass.
func (w *Webhooks) deliver(ctx context.Context, x *Extension) error {
	detached, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	var wg sync.WaitGroup
	defer wg.Wait()
	return w.dispatch(detached, x, &wg)
}

// dispatch starts a delivery, in wg, to every live subscription that has
// none in progress, and returns without waiting for them. Each
// subscription has at most one delivery in progress, which reads its
// events from the log as it goes, so nothing queues up for a slow
// receiver, and the sender's next pass is not held up by it.
func (w *Webhooks) dispatch(ctx context.Context, x *Extension, wg *sync.WaitGroup) error {
	for _, reg := range x.registrations() {
		entries, err := w.index(ctx, eventIndex(reg.name))
		if err != nil {
			return err
		}
		for id := range entries {
			if !w.busy.start(id) {
				continue
			}
			wg.Go(func() {
				defer w.busy.finish(id)
				// Once ctx ends, the deliveries holding the slots end
				// soon after, and this one fails as soon as it starts.
				w.slots <- struct{}{}
				defer func() { <-w.slots }()
				if err := w.deliverClaimed(ctx, x, reg, id); err != nil {
					x.logger.Error("events: delivering a webhook subscription failed", "subscription", id, "error", err)
				}
			})
		}
	}
	return nil
}

// senders tracks the deliveries in progress in this process: by
// subscription, and by principal.
type senders struct {
	mu            sync.Mutex
	subscriptions map[string]bool
	principals    map[string]int
}

func newSenders() *senders {
	return &senders{subscriptions: map[string]bool{}, principals: map[string]int{}}
}

// start reports whether subscription id had no delivery in progress, and
// marks it as having one.
func (s *senders) start(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subscriptions[id] {
		return false
	}
	s.subscriptions[id] = true
	return true
}

func (s *senders) finish(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.subscriptions, id)
}

// admit reports whether principal has fewer than sendersPerPrincipal
// deliveries in progress, and counts one more when it has.
func (s *senders) admit(principal string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.principals[principal] >= sendersPerPrincipal {
		return false
	}
	s.principals[principal]++
	return true
}

func (s *senders) leave(principal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.principals[principal]--
	if s.principals[principal] == 0 {
		delete(s.principals, principal)
	}
}

func (w *Webhooks) deliverClaimed(ctx context.Context, x *Extension, reg *registration, id string) error {
	claimed, err := w.claim(ctx, id)
	if !claimed {
		return err
	}
	err = w.deliverOne(ctx, x, reg, id)
	if rerr := w.release(ctx, id); err == nil {
		err = rerr
	}
	return err
}

// occurrencePayload is one event as a webhook delivers it: the event and
// the cursor to resume after it.
type occurrencePayload struct {
	occurrence
	Cursor string `json:"cursor"`
}

func (w *Webhooks) deliverOne(ctx context.Context, x *Extension, reg *registration, id string) error {
	sub, err := w.loadSubscription(ctx, id)
	if sub == nil {
		if err == nil {
			err = w.forget(ctx, reg.name, id, "")
		}
		return err
	}
	// A principal at its share waits for a later pass.
	if !w.busy.admit(sub.Principal) {
		return nil
	}
	defer w.busy.leave(sub.Principal)
	progress, err := w.loadProgress(ctx, id)
	if err != nil {
		return err
	}
	if progress == nil {
		progress = &progressRecord{}
	}
	if progress.NextAttemptAt != nil && now().Before(*progress.NextAttemptAt) {
		return nil
	}
	for sent := 0; sent < eventsPerPass; {
		if sent > 0 {
			if sub, err = w.stillLive(ctx, id); sub == nil {
				return err
			}
		}
		read := context.WithValue(ctx, subscriberKey{}, sub.Identity.token())
		batch, err := reg.poll(read, pollRequest{args: sub.Arguments, cursor: progress.Cursor, maxAgeMs: progress.MaxAgeMs, maxEvents: 1, readerCap: eventsPerPass})
		if err != nil {
			if rpcErr, ok := err.(*jsonrpc.Error); ok && terminalCodes[rpcErr.Code] { //nolint:errorlint // readers return the *jsonrpc.Error itself, as wireError expects
				return w.terminate(ctx, x, sub, rpcErr)
			}
			x.logger.Warn("events: reading an event type for a webhook failed", "event", sub.Name, "error", err)
			return nil
		}
		if progress.Cursor == "" {
			// No position yet (its progress was lost): start from now.
			progress.Cursor = batch.cursor
			return w.saveProgress(ctx, id, progress)
		}
		start := progress.Cursor
		if batch.truncated {
			// Reading can take a while: an unsubscribe or an expired
			// lease meanwhile stops the pass before anything is sent.
			if sub, err = w.stillLive(ctx, id); sub == nil {
				return err
			}
			progress.Truncated = true
			// Sent and retried like an event, ahead of the events after it.
			gap := map[string]any{"type": "gap", "cursor": batch.cursor}
			if len(batch.events) > 0 {
				gap["cursor"] = start
			}
			_, failure := w.post(ctx, sub.URL, sub.Secret, controlID("gap", sub.ID, start), sub.ID, gap)
			switch {
			case failure != nil && w.failed(x, progress, "gap-"+start, failure):
				return w.saveProgress(ctx, id, progress)
			case failure == nil && progress.Failing == "gap-"+start:
				progress.LastError = ""
				progress.clearFailure()
			}
		}
		previous := start
		for position, event := range batch.events {
			last := position == len(batch.events)-1
			// Which event this is: its own ID, else a digest of where it
			// was read from and what it says. Events appended after it do
			// not change it, and an event that replaces an evicted one at
			// the same position does not borrow its identity.
			identity := event.ID
			if identity == "" {
				identity = eventDigest(previous, event)
			}
			previous = identity
			// Checked before every POST, the first included: the read or
			// the gap before it may have outlasted the subscription.
			if sub, err = w.stillLive(ctx, id); sub == nil {
				return err
			}
			// In UTC, as Python FastMCP's readers and the other deliveries
			// write it, whatever zone the reader's time.Time is in.
			at := event.Timestamp.UTC()
			if at.IsZero() {
				at = now()
			}
			payload := occurrencePayload{
				occurrence: occurrence{EventID: identity, Name: sub.Name, Timestamp: pythonISO(at), Data: event.Data, Meta: event.Meta},
				Cursor:     start,
			}
			if last {
				payload.Cursor = batch.cursor
			}
			// The same message gets the same ID from every replica and
			// every retry, so receivers can drop repeats. It is scoped to
			// the subscription, since every subscription sees the same
			// event.
			messageID := "msg_" + digest(sub.ID, identity)[:32]
			_, failure := w.post(ctx, sub.URL, sub.Secret, messageID, sub.ID, payload)
			switch {
			case failure != nil && w.failed(x, progress, identity, failure):
				return w.saveProgress(ctx, id, progress)
			case failure == nil:
				delivered := now()
				progress.LastDeliveryAt = &delivered
				// An earlier event of a batch resent ahead of the failing
				// one leaves that one's error and retry window as they are.
				if progress.Failing == "" || progress.Failing == identity {
					progress.LastError = ""
					progress.clearFailure()
				}
			}
			sent++
		}
		progress.Cursor = batch.cursor
		progress.clearFailure()
		if !batch.hasMore {
			// The replay the subscriber asked to age-limit is drained.
			progress.MaxAgeMs = nil
		}
		if err := w.saveProgress(ctx, id, progress); err != nil {
			return err
		}
		if len(batch.events) == 0 && !batch.hasMore {
			return nil
		}
	}
	return nil
}

// eventDigest identifies an event without an ID by where it was read
// from and what it says, as Python FastMCP does.
func eventDigest(previous string, event Record) string {
	var at any
	if !event.Timestamp.IsZero() {
		at = pythonISO(event.Timestamp.UTC())
	}
	data, _ := decodeJSON(event.Data)
	return digest(previous, at, data)
}

// controlID is a control envelope's webhook-id: the same for every resend
// at one position.
func controlID(kind, subscriptionID, at string) string {
	return "msg_" + kind + "_" + digest(subscriptionID, at)[:24]
}

// stillLive keeps the sending turn and reloads the subscription before
// another POST. It returns nil once the subscription was unsubscribed or
// its lease ran out, so a backlog or a multi-event batch stops now, not
// on the next pass.
func (w *Webhooks) stillLive(ctx context.Context, id string) (*subscriptionRecord, error) {
	if err := w.hold(ctx, id); err != nil {
		return nil, err
	}
	sub, err := w.loadSubscription(ctx, id)
	if sub == nil || !now().Before(sub.RefreshBefore) {
		return nil, err
	}
	return sub, nil
}

// failed records a failed POST of the event identity, and reports
// whether to stop and retry it later rather than give it up.
func (w *Webhooks) failed(x *Extension, progress *progressRecord, identity string, failure *deliveryFailure) bool {
	if progress.Failing != identity {
		progress.clearFailure()
		progress.Failing = identity
	}
	if w.keepRetrying(x, progress, failure) {
		return true
	}
	progress.clearFailure()
	return false
}

func (w *Webhooks) keepRetrying(x *Extension, progress *progressRecord, failure *deliveryFailure) bool {
	at := now()
	progress.LastError = failure.category
	if !failure.retry {
		return false
	}
	if progress.FailedSince == nil {
		progress.FailedSince = &at
	}
	if at.Sub(*progress.FailedSince) > w.retryWindow {
		x.logger.Warn("events: giving up on a webhook delivery", "reason", failure.category)
		return false
	}
	progress.Attempts++
	// interval × 2^(attempts-1), doubled step by step so a long retry
	// window's many attempts cannot overflow it.
	backoff := w.interval
	for i := 1; i < progress.Attempts && backoff < maxRetryBackoff; i++ {
		backoff *= 2
	}
	next := at.Add(min(backoff, maxRetryBackoff))
	progress.NextAttemptAt = &next
	return true
}

// terminate tells the receiver the subscription ended because its reader
// refused it, once, and removes the subscription.
func (w *Webhooks) terminate(ctx context.Context, x *Extension, sub *subscriptionRecord, rpcErr *jsonrpc.Error) error {
	envelope := map[string]any{"type": "terminated", "error": mustJSON(rpcErr)}
	if _, failure := w.post(ctx, sub.URL, sub.Secret, controlID("terminated", sub.ID, ""), sub.ID, envelope); failure != nil {
		x.logger.Warn("events: sending a terminated envelope failed", "reason", failure.category)
	}
	return w.forget(ctx, sub.Name, sub.ID, sub.Principal)
}
