package events

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/store"
)

// Webhooks offers webhook delivery, as Python FastMCP's WebhookDelivery
// does: events/subscribe and events/unsubscribe, and signed POSTs of each
// subscription's events, one at a time and in order. Pass one to
// [WithWebhooks].
//
// A client calls events/subscribe with an https callback URL and a
// signing secret, and calls it again before the granted lease runs out.
// Subscriptions require an authenticated client, since a subscription is
// keyed by who asked. Every subscribe, refreshes included, reads the
// event type once as the caller, so a reader that refuses the caller
// refuses the subscribe. Before the first delivery to a URL, the server
// POSTs a signed challenge that the receiver must echo.
//
// Subscriptions, their progress, and the sending turns live in a
// [store.Store], under the collection and keys Python FastMCP uses, so
// replicas that share the store can each answer a refresh and send.
type Webhooks struct {
	store         store.Store
	maxTTL        time.Duration
	minTTL        time.Duration
	interval      time.Duration
	retryWindow   time.Duration
	sender        bool
	allowPrivate  bool
	tls           *tls.Config
	timeout       time.Duration
	maxPerClient  int
	maxPerHost    int
	senderID      string
	wakeUp        chan struct{}
	resolve       func(ctx context.Context, host string) ([]netip.Addr, error)
	dial          func(ctx context.Context, network, address string) (net.Conn, error)
	maxBodyLength int64
	// busy tracks the deliveries in progress, and slots bounds them.
	busy  *senders
	slots chan struct{}
}

// A WebhookOption configures [Webhooks].
type WebhookOption func(*Webhooks)

// WithWebhookStore keeps subscriptions and their progress in s instead of
// in memory, which only one process sees. Replicas of one server share a
// store.
func WithWebhookStore(s store.Store) WebhookOption {
	return func(w *Webhooks) { w.store = s }
}

// WithLeases sets the shortest and the longest lease events/subscribe
// grants: a client's suggested ttlMs is raised to minTTL and lowered to
// maxTTL, and a subscribe without one gets maxTTL. The defaults are one
// minute and one hour. [NewWebhooks] panics when minTTL is not positive
// or exceeds maxTTL.
func WithLeases(minTTL, maxTTL time.Duration) WebhookOption {
	return func(w *Webhooks) { w.minTTL, w.maxTTL = minTTL, maxTTL }
}

// WithSendInterval sets how long the sender waits between passes. An
// emit in the same process starts the next pass at once. The default is
// five seconds, and it is also the first retry's delay.
func WithSendInterval(d time.Duration) WebhookOption {
	return func(w *Webhooks) { w.interval = d }
}

// WithRetryWindow sets how long one event is retried before it is given
// up. The default is ten minutes.
func WithRetryWindow(d time.Duration) WebhookOption {
	return func(w *Webhooks) { w.retryWindow = d }
}

// WithoutSender stops the server running the sender with its lifespan,
// for a host where no process lives long enough to run it; call
// [Extension.DeliverWebhooks] on a schedule instead.
func WithoutSender() WebhookOption {
	return func(w *Webhooks) { w.sender = false }
}

// WithPrivateAddresses lets deliveries reach loopback, private, and other
// non-public addresses. Without it, a callback URL whose host resolves to
// any such address is refused, so a client cannot point the server at
// its own network.
func WithPrivateAddresses() WebhookOption {
	return func(w *Webhooks) { w.allowPrivate = true }
}

// WithWebhookTLS sets the TLS settings of deliveries, for example to
// trust a private certificate authority.
func WithWebhookTLS(config *tls.Config) WebhookOption {
	return func(w *Webhooks) { w.tls = config }
}

// WithWebhookTimeout sets how long one POST may take in all, from
// resolving the host to reading the answer. The default is five seconds.
func WithWebhookTimeout(d time.Duration) WebhookOption {
	return func(w *Webhooks) { w.timeout = d }
}

// WithMaxSubscriptionsPerClient sets how many live subscriptions one
// client may hold; zero or less means no limit. The default is 100. Refreshing a
// subscription does not count again, and unsubscribing or letting one
// lapse frees its place.
func WithMaxSubscriptionsPerClient(n int) WebhookOption {
	return func(w *Webhooks) { w.maxPerClient = n }
}

// WithMaxVerificationsPerHost sets how many verification challenges the
// server POSTs to one host per minute, so that subscribing again and
// again cannot make it flood a URL that never agreed; zero or less means
// no limit. The default is 30.
func WithMaxVerificationsPerHost(n int) WebhookOption {
	return func(w *Webhooks) { w.maxPerHost = n }
}

// NewWebhooks returns webhook delivery configured by opts.
func NewWebhooks(opts ...WebhookOption) *Webhooks {
	var id [8]byte
	_, _ = rand.Read(id[:])
	w := &Webhooks{
		maxTTL:        time.Hour,
		minTTL:        time.Minute,
		interval:      5 * time.Second,
		retryWindow:   10 * time.Minute,
		sender:        true,
		timeout:       5 * time.Second,
		maxPerClient:  100,
		maxPerHost:    30,
		senderID:      hex.EncodeToString(id[:]),
		wakeUp:        make(chan struct{}, 1),
		maxBodyLength: 64 << 10,
		resolve:       lookupHost,
		dial:          (&net.Dialer{}).DialContext,
		busy:          newSenders(),
		slots:         make(chan struct{}, sendersTotal),
	}
	for _, o := range opts {
		o(w)
	}
	if w.minTTL <= 0 || w.minTTL > w.maxTTL {
		panic("events: the shortest webhook lease must be positive and not exceed the longest")
	}
	if w.store == nil {
		w.store = store.NewMemory()
	}
	return w
}

// WithWebhooks offers webhook delivery through w.
func WithWebhooks(w *Webhooks) Option { return func(x *Extension) { x.webhooks = w } }

func (w *Webhooks) methods(x *Extension) []fastmcp.Method {
	return []fastmcp.Method{
		fastmcp.CustomMethod("events/subscribe", func(ctx context.Context, p *subscribeParams) (*subscribeResult, error) {
			return w.handleSubscribe(ctx, x, p)
		}),
		fastmcp.CustomMethod("events/unsubscribe", func(ctx context.Context, p *unsubscribeParams) (*unsubscribeResult, error) {
			return w.handleUnsubscribe(ctx, x, p)
		}),
	}
}

// wake starts the next sender pass in this process now.
func (w *Webhooks) wake() {
	select {
	case w.wakeUp <- struct{}{}:
	default:
	}
}

// run sends until ctx ends: one pass, then a wait for an emit or the
// interval. A pass starts deliveries and does not wait for them, so a
// slow receiver holds up only its own subscription; run waits for them
// all once ctx ends.
func (w *Webhooks) run(ctx context.Context, x *Extension) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		if err := w.dispatch(ctx, x, &wg); err != nil {
			x.logger.Error("events: a webhook delivery pass failed", "error", err)
		}
		timer := time.NewTimer(w.interval)
		select {
		case <-w.wakeUp:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
		timer.Stop()
	}
}

// DeliverWebhooks sends every webhook subscription the events it is
// owed, once, as Python FastMCP's deliver_webhooks does. The sender runs
// it in a loop with the server; call it on a schedule where
// [WithoutSender] is set. It returns an error when the extension offers
// no webhook delivery or the store fails.
func (x *Extension) DeliverWebhooks(ctx context.Context) error {
	if x.webhooks == nil {
		return errors.New("events: webhook delivery is not configured")
	}
	return x.webhooks.deliver(ctx, x)
}

type subscriberKey struct{}

// Subscriber returns who a reader serves. While the sender delivers a
// webhook subscription, that is the identity the subscriber's latest
// events/subscribe carried: its client ID, scopes, claims, and expiry,
// with an empty Token, since the server does not keep bearer tokens.
// Within a request it is [fastmcp.AccessToken]. It reports false when
// there is neither.
func Subscriber(ctx context.Context) (*fastmcp.VerifiedToken, bool) {
	if token, ok := ctx.Value(subscriberKey{}).(*fastmcp.VerifiedToken); ok {
		return token, true
	}
	return fastmcp.AccessToken(ctx)
}
