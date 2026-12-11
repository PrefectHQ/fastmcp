package events

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type subscribeParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Delivery  *webhookTarget  `json:"delivery"`
	Cursor    string          `json:"cursor,omitempty"`
	MaxAgeMs  *int64          `json:"maxAgeMs,omitempty"`
	TTLMs     *int64          `json:"ttlMs,omitempty"`
}

type webhookTarget struct {
	Mode   string `json:"mode,omitempty"`
	URL    string `json:"url"`
	Secret string `json:"secret"`
}

type subscribeResult struct {
	mcp.ResultBase
	ID             string          `json:"id"`
	RefreshBefore  string          `json:"refreshBefore"`
	Cursor         *string         `json:"cursor,omitempty"`
	Truncated      bool            `json:"truncated"`
	DeliveryStatus *deliveryStatus `json:"deliveryStatus,omitempty"`
	ResultType     string          `json:"resultType"`
}

type deliveryStatus struct {
	Active         bool   `json:"active"`
	LastDeliveryAt string `json:"lastDeliveryAt,omitempty"`
	LastError      string `json:"lastError,omitempty"`
	FailedSince    string `json:"failedSince,omitempty"`
}

type unsubscribeParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Delivery  *struct {
		URL string `json:"url"`
	} `json:"delivery"`
}

type unsubscribeResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

// handleSubscribe answers events/subscribe: it creates or refreshes one
// webhook subscription.
func (w *Webhooks) handleSubscribe(ctx context.Context, x *Extension, p *subscribeParams) (*subscribeResult, error) {
	switch {
	case p.Delivery == nil:
		return nil, invalidArguments("delivery is required")
	case p.Delivery.Mode != "" && p.Delivery.Mode != "webhook":
		return nil, invalidArguments(`delivery.mode must be "webhook"`)
	case p.TTLMs != nil && *p.TTLMs < 0:
		return nil, invalidArguments("ttlMs must not be negative")
	}
	if err := checkLimits(p.MaxAgeMs, nil, nil); err != nil {
		return nil, err
	}
	args, err := argumentsObject(p.Arguments)
	if err != nil {
		return nil, err
	}
	reg, err := x.subscription(ctx, p.Name, p.Arguments)
	if err != nil {
		return nil, err
	}
	res, err := w.subscribe(ctx, x, reg, p, args)
	if err != nil {
		return nil, x.wireError(ctx, p.Name, err)
	}
	return res, nil
}

// handleUnsubscribe answers events/unsubscribe: it removes one webhook
// subscription now, without waiting for its lease.
func (w *Webhooks) handleUnsubscribe(ctx context.Context, x *Extension, p *unsubscribeParams) (*unsubscribeResult, error) {
	if p.Delivery == nil {
		return nil, invalidArguments("delivery is required")
	}
	args, err := argumentsObject(p.Arguments)
	if err != nil {
		return nil, err
	}
	reg, err := x.subscription(ctx, p.Name, p.Arguments)
	if err != nil {
		return nil, err
	}
	who, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	id := subscriptionID(who, p.Delivery.URL, reg.name, args)
	sub, err := w.loadSubscription(ctx, id)
	if err == nil && sub == nil {
		return nil, &jsonrpc.Error{Code: CodeNotFound, Message: "No such subscription", Data: mustJSON(map[string]any{"kind": "subscription"})}
	}
	if err == nil {
		err = w.forget(ctx, reg.name, id, who)
	}
	if err != nil {
		return nil, x.wireError(ctx, p.Name, err)
	}
	return &unsubscribeResult{ResultType: "complete"}, nil
}

// argumentsObject decodes a request's arguments, which must be absent,
// null, or an object, for the subscription's ID.
func argumentsObject(raw json.RawMessage) (map[string]any, error) {
	// The SDK decoded the params, so raw is valid JSON or empty.
	v, _ := decodeJSON(raw)
	if v == nil {
		return map[string]any{}, nil
	}
	args, ok := v.(map[string]any)
	if !ok {
		return nil, invalidArguments("arguments must be an object")
	}
	return args, nil
}

// caller returns the principal of the request in ctx, or the -32024
// error when the client is not authenticated.
func caller(ctx context.Context) (string, error) {
	token, ok := fastmcp.AccessToken(ctx)
	if !ok {
		return "", &jsonrpc.Error{Code: CodeForbidden, Message: "Webhook delivery requires an authenticated client"}
	}
	return principal(token), nil
}

// subscriptionID names the subscription of who to the event type name
// with args at url, as Python FastMCP names it.
func subscriptionID(who, url, name string, args map[string]any) string {
	return "sub_" + digest(who, url, name, args)[:24]
}

// checkTarget refuses a callback URL that is not https with a host, and
// a secret that is not a whsec_ secret.
func checkTarget(target *webhookTarget) error {
	u, err := url.Parse(target.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return invalidArguments("delivery.url must be an https URL")
	}
	if _, problem := secretBytes(target.Secret); problem != "" {
		return invalidArguments("delivery.secret: " + problem)
	}
	return nil
}

// grant returns the lease for a suggested ttlMs: the longest without
// one, since a lease without expiry is never granted, which SEP-3415
// allows.
func (w *Webhooks) grant(ttlMs *int64) time.Duration {
	if ttlMs == nil {
		return w.maxTTL
	}
	return min(max(millis(*ttlMs), w.minTTL), w.maxTTL)
}

func (w *Webhooks) subscribe(ctx context.Context, x *Extension, reg *registration, p *subscribeParams, args map[string]any) (*subscribeResult, error) {
	who, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	if err = checkTarget(p.Delivery); err != nil {
		return nil, err
	}
	if _, err = reg.arguments(p.Arguments); err != nil {
		return nil, err
	}
	id := subscriptionID(who, p.Delivery.URL, reg.name, args)
	existing, err := w.loadSubscription(ctx, id)
	if err != nil {
		return nil, err
	}
	reserved := existing == nil && w.maxPerClient > 0
	if reserved {
		if err = w.reserve(ctx, x, clientIndex(who), id); err != nil {
			return nil, err
		}
	}
	res, err := w.subscribeReserved(ctx, x, reg, p, who, id, existing != nil)
	if err != nil && reserved {
		// The place is given back even when the request was cancelled.
		_ = w.removeFromIndex(context.WithoutCancel(ctx), clientIndex(who), id)
	}
	return res, err
}

// reserve takes a place among the client's subscriptions before anything
// slow. It is written first and counted after, so concurrent subscribes
// see each other: when they overflow the limit together, each may
// refuse, which errs on the side of the limit.
func (w *Webhooks) reserve(ctx context.Context, x *Extension, key, id string) error {
	if err := w.addToIndex(ctx, x, key, id, timestamp(now().Add(w.maxTTL))); err != nil {
		return err
	}
	entries, err := w.index(ctx, key)
	if err != nil {
		return err
	}
	if len(entries) <= w.maxPerClient {
		return nil
	}
	if err := w.removeFromIndex(ctx, key, id); err != nil {
		return err
	}
	return &jsonrpc.Error{
		Code:    CodeResourceExhausted,
		Message: "Too many webhook subscriptions for this client",
		Data:    mustJSON(map[string]any{"limit": "subscriptions", "max": w.maxPerClient}),
	}
}

func (w *Webhooks) subscribeReserved(ctx context.Context, x *Extension, reg *registration, p *subscribeParams, who, id string, existed bool) (*subscribeResult, error) {
	var progress *progressRecord
	var err error
	if existed {
		progress, err = w.loadProgress(ctx, id)
		if err != nil {
			return nil, err
		}
	}
	created, truncated := progress == nil, false
	if created {
		// New, or lost to a restart of a memory store: start where the
		// client says, which is how a lapsed subscription recovers.
		progress, truncated, err = w.start(ctx, reg, p)
	} else {
		err = w.recheck(ctx, reg, p.Arguments, progress, id, who)
	}
	if err == nil {
		err = w.verifyEndpoint(ctx, who, id, p.Delivery)
	}
	if err != nil {
		return nil, err
	}
	token, _ := fastmcp.AccessToken(ctx)
	grant := w.grant(p.TTLMs)
	sub := subscriptionRecord{
		ID:            id,
		Principal:     who,
		Identity:      identityOf(token),
		URL:           p.Delivery.URL,
		Name:          reg.name,
		Arguments:     mustJSON(nonNilArgs(p.Arguments)),
		Secret:        p.Delivery.Secret,
		RefreshBefore: now().Add(grant),
	}
	if err = w.put(ctx, subscriptionKey(id), sub, grant); err != nil {
		return nil, err
	}
	if created {
		err = w.saveProgress(ctx, id, progress)
	} else {
		truncated, err = w.keepProgress(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	until := timestamp(sub.RefreshBefore)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, key := range []string{eventIndex(reg.name), clientIndex(who)} {
		wg.Go(func() { errs[i] = w.addToIndex(ctx, x, key, id, until) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	res := &subscribeResult{ID: id, RefreshBefore: pythonISO(sub.RefreshBefore), Cursor: optional(progress.Cursor), Truncated: truncated, ResultType: "complete"}
	if existed {
		res.DeliveryStatus = &deliveryStatus{Active: true, LastError: progress.LastError, LastDeliveryAt: optionalISO(progress.LastDeliveryAt), FailedSince: optionalISO(progress.FailedSince)}
	}
	return res, nil
}

// nonNilArgs returns raw, or an empty object for absent or null
// arguments, as the subscription keeps them.
func nonNilArgs(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage("{}")
	}
	return raw
}

func optionalISO(t *time.Time) string {
	if t == nil {
		return ""
	}
	return pythonISO(*t)
}

// start returns where a new subscription starts delivering, and whether
// that skips events.
func (w *Webhooks) start(ctx context.Context, reg *registration, p *subscribeParams) (*progressRecord, bool, error) {
	if p.Cursor == "" {
		batch, err := reg.poll(ctx, pollRequest{args: p.Arguments})
		if err != nil {
			return nil, false, err
		}
		if batch.cursor == "" {
			// The sender resumes from a saved position on every pass, so
			// an event type with no replay has nothing to send from.
			return nil, false, &jsonrpc.Error{Code: CodeUnsupported, Message: "'" + reg.name + "' keeps no cursor, so it cannot be delivered by webhook; poll or push it instead"}
		}
		return &progressRecord{Cursor: batch.cursor}, false, nil
	}
	batch, err := reg.poll(ctx, pollRequest{args: p.Arguments, cursor: p.Cursor, maxAgeMs: p.MaxAgeMs, maxEvents: 1, readerCap: eventsPerPass})
	if err != nil {
		return nil, false, err
	}
	if batch.truncated && len(batch.events) == 0 {
		return &progressRecord{Cursor: batch.cursor}, true, nil
	}
	// Events are waiting after the cursor: the sender replays them.
	return &progressRecord{Cursor: p.Cursor, MaxAgeMs: p.MaxAgeMs}, batch.truncated, nil
}

// recheck reads once as the caller, so a refresh after access is revoked
// fails. Nothing is sent and the progress is left as it is. A refusal
// ends the subscription, as it would on the sender's next read.
func (w *Webhooks) recheck(ctx context.Context, reg *registration, args json.RawMessage, progress *progressRecord, id, who string) error {
	_, err := reg.poll(ctx, pollRequest{args: args, cursor: progress.Cursor, maxAgeMs: progress.MaxAgeMs, maxEvents: 1, readerCap: eventsPerPass})
	if rpcErr, ok := err.(*jsonrpc.Error); ok && terminalCodes[rpcErr.Code] { //nolint:errorlint // readers return the *jsonrpc.Error itself, as wireError expects
		if ferr := w.forget(ctx, reg.name, id, who); ferr != nil {
			return ferr
		}
	}
	return err
}

// verifyEndpoint confirms the receiver wants deliveries before the first
// one. The receiver echoes a one-time challenge, signed like a delivery,
// so no one can point a subscription at a URL that did not agree to it.
// A confirmation covers one client's subscriptions to one URL for the
// longest lease, renewed by every subscribe.
func (w *Webhooks) verifyEndpoint(ctx context.Context, who, id string, target *webhookTarget) error {
	key := "verified-" + digest(who, target.URL)[:32]
	verified := map[string]any{"verified": true}
	var seen map[string]any
	if ok, err := w.get(ctx, key, &seen); err != nil || ok {
		if err == nil {
			err = w.put(ctx, key, verified, w.maxTTL)
		}
		return err
	}
	u, _ := url.Parse(target.URL)
	if err := w.countVerification(ctx, strings.ToLower(u.Hostname())); err != nil {
		return err
	}
	challenge := randomText(24, base64.RawURLEncoding.EncodeToString)
	messageID := "msg_verification_" + randomText(12, hex.EncodeToString)
	answer, failure := w.post(ctx, target.URL, target.Secret, messageID, id, map[string]any{"type": "verification", "challenge": challenge})
	if failure != nil {
		return &jsonrpc.Error{
			Code:    CodeCallbackEndpointError,
			Message: "The callback endpoint could not be verified",
			Data:    mustJSON(map[string]any{"reason": failure.category}),
		}
	}
	var echo struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(answer, &echo)
	if !hmac.Equal([]byte(echo.Challenge), []byte(challenge)) {
		return &jsonrpc.Error{
			Code:    CodeCallbackEndpointError,
			Message: "The callback endpoint did not echo the challenge",
			Data:    mustJSON(map[string]any{"reason": "challenge_failed"}),
		}
	}
	return w.put(ctx, key, verified, w.maxTTL)
}

// randomText returns n random bytes in the encoding encode gives.
func randomText(n int, encode func([]byte) string) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return encode(b)
}

type verificationWindow struct {
	Count int     `json:"count"`
	Until float64 `json:"until"`
}

// countVerification refuses a challenge POST once host has had its share
// this minute. The window is fixed and counted in the store; concurrent
// subscribes can each miss the other's count, so the limit is
// approximate.
func (w *Webhooks) countVerification(ctx context.Context, host string) error {
	if w.maxPerHost <= 0 {
		return nil
	}
	key := "verifying-" + digest(host)[:32]
	at := timestamp(now())
	var window verificationWindow
	ok, err := w.get(ctx, key, &window)
	if err != nil {
		return err
	}
	if !ok || window.Until <= at {
		window = verificationWindow{Until: at + 60}
	}
	if window.Count >= w.maxPerHost {
		return &jsonrpc.Error{
			Code:    CodeResourceExhausted,
			Message: "Too many verification requests to this host; try again later",
			Data:    mustJSON(map[string]any{"limit": "verifications", "max": w.maxPerHost}),
		}
	}
	window.Count++
	return w.put(ctx, key, window, time.Duration((window.Until-at)*float64(time.Second)))
}
